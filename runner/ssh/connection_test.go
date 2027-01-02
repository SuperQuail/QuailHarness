package ssh

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestBusyWriterCancelIsolated(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	l := &link{conn: a, done: make(chan struct{}), send: make(chan []byte), pending: make(map[string]chan response)}
	defer l.close()
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	first, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 2)
	go func() { result <- l.call(first, request{Method: "root"}, nil) }()
	select {
	case <-l.send:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// No receiver while the writer is busy with an unrelated frame.
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, core.ErrOutcomeUnknown) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-l.done:
		t.Fatal("single cancellation closed shared link")
	default:
	}
	go l.write()
	go l.read()
	go func() { result <- l.call(ctx, request{Method: "root"}, nil) }()
	_ = b.SetDeadline(time.Now().Add(time.Second))
	seen := map[string]int{}
	for range 2 {
		var q request
		if err := readFrame(b, &q); err != nil {
			t.Fatal(err)
		}
		seen[q.Method]++
		if q.Method == "root" {
			data, _ := frame(reply(q.ID, "/workspace", nil))
			if _, err := b.Write(data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := <-result; err != nil || seen["cancel"] != 1 || seen["root"] != 1 {
		t.Fatal(err, seen)
	}
}
func TestRemoteSelectionBounds(t *testing.T) {
	for _, cfg := range []Config{{Host: strings.Repeat("x", 253), Root: "/x"}, {Host: "dev", Root: "/work\\repo"}, {Host: "dev", Root: "/work/\t"}, {Host: "dev", Root: "/work/.git/config"}, {Host: "dev", Root: "/work/.agents/worktrees/clone"}, {Host: "dev", Root: "/work", NodeID: strings.Repeat("x", 257)}} {
		if valid(cfg) {
			t.Errorf("accepted invalid host length %d, root %q", len(cfg.Host), cfg.Root)
		}
	}
	if !valid(Config{Host: strings.Repeat("x", 252), Root: "/src/中文 项目", NodeID: strings.Repeat("x", 256)}) {
		t.Fatal("valid target rejected")
	}
}
func TestMissedHeartbeatClosesLink(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	l := &link{conn: a, done: make(chan struct{}), send: make(chan []byte), pending: make(map[string]chan response)}
	defer l.close()
	go l.write()
	go l.read()
	go l.heartbeatLoop(time.Millisecond, 100*time.Millisecond)
	_ = b.SetDeadline(time.Now().Add(2 * time.Second))
	var q request
	if err := readFrame(b, &q); err != nil || q.Method != "ping" {
		t.Fatal(err, q.Method)
	}
	select {
	case <-l.done:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat was not fenced")
	}
}

func TestTransportEpoch(t *testing.T) {
	f := setup(t)
	c := f.c
	old := c.Done()
	if err := c.Reconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old:
	default:
		t.Fatal("old link not closed")
	}
	select {
	case <-c.Done():
		t.Fatal("new link closed")
	default:
	}
	for _, p := range []*string{&c.meta.Generation, &c.meta.NodeID, &c.meta.Identity, &c.meta.Root, &c.meta.Repository} {
		v := *p
		*p = "other"
		if _, err := c.WorkspaceRoot(t.Context(), core.WorkspaceRef{}); !errors.Is(err, core.ErrConflict) {
			t.Fatal("stale binding", err)
		}
		*p = v
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("missing close signal")
	}
}
func TestCapabilitiesBeforeRPC(t *testing.T) {
	c := &Client{meta: hello{Capabilities: []string{"files"}}}
	ctx := t.Context()
	if _, err := c.GitStatus(ctx, core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("git without capability: %v", err)
	}
	if _, err := c.WaitJob(ctx, "id", "ref"); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("jobs without capability: %v", err)
	}
	if _, err := c.CaptureCheckpoint(ctx, core.WorkspaceRef{}); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("checkpoint without capability: %v", err)
	}
	c.meta.Capabilities = []string{"exec", "jobs"}
	tc := core.ToolContext{Mode: core.WorkspaceWrite, Call: core.ToolCall{Tool: core.ToolRef{Name: "exec_command"}}}
	if _, err := c.Run(ctx, tc); !errors.Is(err, core.ErrSandboxUnavailable) {
		t.Errorf("command without sandbox: %v", err)
	}
}
