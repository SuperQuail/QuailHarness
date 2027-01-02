package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestCommandBatchPlanner(t *testing.T) {
	r, _ := fixture(t)
	command := func(args string) core.ProposedCall {
		return core.ProposedCall{Tool: core.ToolRef{Name: "exec_command"}, Args: json.RawMessage(args)}
	}
	build := command(`{"argv":["go","build","./..."]}`)
	vet := command(`{"argv":["go","vet","./core/...","./app/..."]}`)
	cases := []struct {
		calls []core.ProposedCall
		want  int
	}{
		{[]core.ProposedCall{build, vet, command(`{"argv":["npm","run","typecheck"]}`)}, 3},
		{[]core.ProposedCall{build, build, vet}, 1},
		{[]core.ProposedCall{build, command(`{"argv":["go","vet","./..."],"parallel":false}`)}, 1},
		{[]core.ProposedCall{build, command(`{"argv":["git","reset","--hard"],"parallel":true}`)}, 1},
		{[]core.ProposedCall{build, command(`{"argv":["go","build","-o","same"],"parallel":true}`)}, 1},
		{[]core.ProposedCall{build, command(`{"shell":"pwsh","command":"go vet ./...","parallel":true}`)}, 2},
		{[]core.ProposedCall{build, command(`{"shell":"pwsh","command":"go vet ./...; echo other","parallel":true}`)}, 1},
		{[]core.ProposedCall{build, command(`{"argv":["go","vet","./..."],"background":true}`)}, 1},
	}
	for _, c := range cases {
		if n := r.ToolBatchSize(c.calls); n != c.want {
			t.Fatalf("got %d want %d: %v", n, c.want, c.calls)
		}
	}
}

func TestSchedulerQueueCancelAndGlobalLimit(t *testing.T) {
	var scheduler Scheduler
	prefs := func() Preferences { return Preferences{Parallelism: Parallelism{true, 1, 2}} }
	newRunner := func() *Runner {
		r, err := New(Config{Root: t.TempDir(), Scheduler: &scheduler, Preferences: prefs})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	a, b, c := newRunner(), newRunner(), newRunner()
	acquire := func(r *Runner) func() {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		release, err := r.acquireSlot(ctx, core.ToolContext{})
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	release := acquire(a)
	waitForQueue := func(r *Runner) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		_, err := r.acquireSlot(WithExecution(ctx, Execution{OnQueued: cancel}), core.ToolContext{})
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting job not cancelled: %v", err)
		}
	}
	waitForQueue(a)
	done := acquire(b)
	waitForQueue(c)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := c.acquireSlot(ctx, core.ToolContext{}); !errors.Is(err, core.ErrQueueTimeout) {
		t.Fatal(err)
	}
	release()
	acquire(c)()
	done()
	if scheduler.active != 0 || len(scheduler.waiting) > 0 {
		t.Fatal("leaked permit")
	}
}

func TestSharedCommandChangeSet(t *testing.T) {
	root := t.TempDir()
	r := trackedRunner(t, Config{Root: root, StateDir: t.TempDir(), Scheduler: &Scheduler{}})
	ctx := WithExecution(t.Context(), Execution{GroupID: "verification"})
	tc := core.ToolContext{Scope: "scope", Mode: core.FullAccess, Root: root, RunID: "run", TaskID: "task", AllowBackground: true, ActionID: "one", CallID: "one"}
	// Wait=0 promotes a still-running foreground command. It is a member of
	// the verification group, unlike an explicitly requested long-lived service.
	a := child(t, tc, "sleep", map[string]any{"wait_ms": 0})
	data, err := r.Run(ctx, a)
	v := parse(t, data, err)
	if v.ID == "" {
		t.Fatal("missing tracked command")
	}
	b := tc
	b.ActionID, b.CallID = "two", "two"
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.Run(deadline, tool(b, "exec_command", map[string]any{"argv": shellArgs("echo written > changed")}))
	if err != nil || parse(t, out, err).Code != 0 {
		t.Fatal(err, string(out))
	}
	stop := tc
	stop.ActionID, stop.CallID = "stop", "stop"
	run(t, r, v.control(stop, "job_stop"))
	v.wait(t, r)
	sets, err := r.ChangeSets(ctx, core.WorkspaceRef{})
	if err != nil || len(sets) != 1 || sets[0].ParallelGroup != "verification" || !sets[0].Uncertain || !slices.Equal(sets[0].ActionIDs, []string{"one", "two"}) || len(sets[0].Changes) != 1 || sets[0].Changes[0].Path != "changed" {
		t.Fatal(sets, err)
	}
}

func TestBackgroundServiceDoesNotBlockEditOrStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	root := t.TempDir()
	r := trackedRunner(t, Config{Root: root, StateDir: t.TempDir(), Scheduler: &Scheduler{}})
	tc := core.ToolContext{Root: root, Mode: core.FullAccess, TaskID: "owner", Scope: "s", AllowBackground: true}
	data, err := r.Run(ctx, child(t, tc, "sleep", map[string]any{"background": true}))
	service := parse(t, data, err)
	if !strings.Contains(string(data), "untracked_service") {
		t.Fatal(string(data))
	}
	if _, err := r.CaptureCheckpoint(ctx, tc.Workspace); !errors.Is(err, core.ErrConflict) {
		t.Fatal("unsafe capture during service", err)
	}
	if _, err := r.Run(ctx, treeWrite(tc, "edited")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "edited")); err != nil {
		t.Fatal(err)
	}
	run(t, r, service.control(tc, "job_stop"))
	service.wait(t, r)
	sets, err := r.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 1 || sets[0].Tool != "write_file" {
		t.Fatal(sets, err)
	}
}

func TestParallelFileChangeAttribution(t *testing.T) {
	root := t.TempDir()
	r := trackedRunner(t, Config{Root: root, StateDir: t.TempDir(), Scheduler: &Scheduler{}})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	tc := core.ToolContext{Root: root, Mode: core.FullAccess, TaskID: "edit"}
	entered, release := make(chan struct{}, 2), make(chan struct{})
	result := make(chan error, 2)
	for _, name := range []string{"one", "two"} {
		go func() {
			req := treeWrite(tc, name)
			req.ActionID, req.CallID = name, name
			_, err := r.Run(WithExecution(ctx, Execution{BeforeStart: func() error {
				entered <- struct{}{}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
					return nil
				}
			}}), req)
			result <- err
		}()
	}
	for range 2 {
		select {
		case <-ctx.Done():
			t.Fatal("disjoint edits serialized")
		case <-entered:
		}
	}
	close(release)
	for range 2 {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	sets, err := r.ChangeSets(ctx, tc.Workspace)
	if err != nil || len(sets) != 2 {
		t.Fatal(sets, err)
	}
	for _, s := range sets {
		if len(s.Changes) != 1 || s.ActionID != s.Changes[0].Path {
			t.Fatal(s)
		}
	}
}

func TestQueuedLaunchRechecksTrust(t *testing.T) {
	root, tools := t.TempDir(), t.TempDir()
	grant, err := BindTrustedDirectory(tools, "read")
	if err != nil {
		t.Fatal(err)
	}
	var approved atomic.Bool
	approved.Store(true)
	cfg := Config{Root: root, Scheduler: &Scheduler{}, Preferences: func() Preferences {
		p := Preferences{Parallelism: Parallelism{true, 1, 1}}
		if approved.Load() {
			p.Environment.Trusted = []TrustedDirectory{grant}
		}
		return p
	}}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	tc := core.ToolContext{Root: root, Mode: core.FullAccess}
	// Retain one real job while the other request queues.
	live := tc
	live.AllowBackground = true
	data, err := r.Run(ctx, child(t, live, "sleep", map[string]any{"background": true}))
	v := parse(t, data, err)
	queued := make(chan struct{}, 1)
	done := make(chan error, 1)
	cmd := tool(tc, "exec_command", map[string]any{"argv": shellArgs("echo no > should-not-exist")})
	go func() {
		_, err := r.Run(WithExecution(ctx, Execution{OnQueued: func() { queued <- struct{}{} }}), cmd)
		done <- err
	}()
	select {
	case <-queued:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	approved.Store(false)
	if r.lookup(v.ID, v.Ref) == nil {
		t.Fatal("revoking directory trust stopped an existing job")
	}
	run(t, r, v.control(live, "job_stop"))
	v.wait(t, r)
	if err := <-done; !errors.Is(err, core.ErrDenied) {
		t.Fatal("queued command used stale rights", err)
	}
	if _, err = os.Stat(filepath.Join(root, "should-not-exist")); !os.IsNotExist(err) {
		t.Fatal("queued command ran", err)
	}
}
