package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestRollbackStrictFiles(t *testing.T) {
	for _, bad := range []string{`{}`, `{"files":[]}`, `{"files":[{"path":"a","content":null}]}`, `{"files":[{"path":"a","delete":true}]}`, `{"files":[{"path":"a","content":"","delete":false}]}`, `{"files":[{"path":"a","content":"x","content":"y"}]}`, `{"files":[{"path":"a","content":"x"},{"path":"a","content":"y"}]}`, `{"files":[{"path":"b","content":"x"}]}`, `{"files":[{"path":"a","content":"x"}]} {}`, `{"files":[{"path":"a","content":"\u0000"}]}`, `{"files":[{"path":"a","content":"` + strings.Repeat("x", rollbackFileLimit+1) + `"}]}`} {
		for _, s := range []string{bad, "```json\n" + bad + "\n```"} {
			if _, err := parseRollbackFiles(s, map[string]bool{"a": false}); err == nil {
				t.Fatalf("accepted malformed output (%d bytes)", len(s))
			}
		}
	}
	const doc = `{"files":[{"path":"a","content":""},{"delete":true,"path":"b"}]}`
	for _, s := range []string{doc, "```json\n" + doc + "\n```"} {
		got, err := parseRollbackFiles(s, map[string]bool{"a": false, "b": true})
		if err != nil || got["a"] == nil || got["b"] != nil {
			t.Fatal(got, err)
		}
	}
}

type rollbackFixture struct {
	root, state, data string
	e                 *Engine
	r                 *local.Runner
}

func newRollbackFixture(t *testing.T) *rollbackFixture {
	f := &rollbackFixture{root: t.TempDir(), state: t.TempDir(), data: t.TempDir()}
	f.open(t)
	t.Cleanup(func() { f.close(t) })
	return f
}
func (f *rollbackFixture) close(t *testing.T) {
	if err := f.e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.r.Close(); err != nil {
		t.Fatal(err)
	}
}
func (f *rollbackFixture) open(t *testing.T) {
	t.Helper()
	f.openWithPolicy(t, local.CheckpointPolicy{})
}
func (f *rollbackFixture) openWithPolicy(t *testing.T, policy local.CheckpointPolicy) {
	t.Helper()
	var err error
	f.r, err = local.New(local.Config{Root: f.root, StateDir: f.state, Checkpoints: policy})
	if err != nil {
		t.Fatal(err)
	}
	m := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "user" {
			var target struct{ Path string }
			if err := json.Unmarshal([]byte(last.Text), &target); err != nil {
				return core.Reply{}, err
			}
			return core.Reply{Calls: []core.ProposedCall{callForTest("read", "read_file", string(raw(map[string]string{"path": target.Path})))}}, nil
		}
		if last.Role != "tool" || len(last.Parts) != 1 || strings.Contains(last.Text, `"version"`) {
			return core.Reply{}, errors.New("unexpected file result: " + last.Text)
		}
		if last.Parts[0].Tool.Name == "read_file" {
			var page struct {
				Content   *string
				Error     string
				Truncated bool
			}
			if json.Unmarshal([]byte(last.Text), &page) != nil || last.Parts[0].Failed && page.Error != "not_found" || !last.Parts[0].Failed && (page.Content == nil || page.Truncated) {
				return core.Reply{}, errors.New("read failed: " + last.Text)
			}
			input := req.Messages[len(req.Messages)-3]
			return core.Reply{Calls: []core.ProposedCall{callForTest("write", "write_file", input.Text)}}, nil
		}
		if last.Parts[0].Tool.Name != "write_file" || last.Parts[0].Failed {
			return core.Reply{}, errors.New("write failed: " + last.Text)
		}
		return core.Reply{Text: "done"}, nil
	})
	f.e, err = Open(t.Context(), Config{Model: m, Mode: core.WorkspaceWrite, Root: f.root, Runner: f.r, DataDir: f.data, Toolset: toolset.Only("read_file", "write_file")})
	if err != nil {
		t.Fatal(err)
	}
}
func (f *rollbackFixture) write(t *testing.T, session, path, text string) Run {
	t.Helper()
	ctx := t.Context()
	s, err := f.e.Sessions().Get(ctx, session)
	if errors.Is(err, core.ErrNotFound) {
		s, err = f.e.Sessions().Create(ctx, SessionConfig{ID: session, Scope: session})
	}
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, string(raw(map[string]string{"path": path, "content": text})))
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Succeeded" {
		t.Fatalf("write %+v, %v", result, err)
	}
	f.check(t, path, text)
	return run
}
func (f *rollbackFixture) check(t *testing.T, name, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, name))
	if err != nil || string(b) != want {
		t.Fatalf("%s: %q want %q (%v)", name, b, want, err)
	}
}
func (f *rollbackFixture) edit(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, name), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackRestart(t *testing.T) {
	ctx := t.Context()
	f := newRollbackFixture(t)
	run := f.write(t, "one", "a", "created")
	q := RollbackRequest{TaskID: run.TaskID}
	snap, err := f.e.CaptureCheckpoint(ctx, q)
	if err != nil || snap.ID == "" {
		t.Fatal(snap, err)
	}
	res, err := f.e.Rollback(ctx, q, nil, nil)
	if err != nil || res.State != "Applied" || res.ID == "" || res.Before != snap.ID {
		t.Fatal(res, err)
	}
	if _, err = os.Stat(filepath.Join(f.root, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	f.close(t)
	f.open(t)
	sets, err := f.e.ChangeSets(ctx, RollbackRequest{RunID: run.ID})
	if err != nil || len(sets) != 1 || sets[0].TaskID != run.TaskID || sets[0].ID != res.ChangeSetIDs[0] {
		t.Fatal(sets, err)
	}
	again, err := f.e.Rollback(ctx, q, nil, nil)
	if err != nil || again.ID != res.ID {
		t.Fatal(again, err)
	}
	q.RollbackID = res.ID
	redo, err := f.e.Redo(ctx, q, nil, nil)
	if err != nil || redo.State != "Applied" {
		t.Fatal(redo, err)
	}
	f.check(t, "a", "created")
	f.edit(t, "a", "later")
	again, err = f.e.Redo(ctx, q, nil, nil)
	if err != nil || again.ID != redo.ID {
		t.Fatal(again, err)
	}
	f.check(t, "a", "later")
}

func TestRollbackPendingUsesOriginalCoverage(t *testing.T) {
	ctx := t.Context()
	policy := local.CheckpointPolicy{IncludeGitIgnored: true, MaxFileBytes: 32}
	f := &rollbackFixture{root: t.TempDir(), state: t.TempDir(), data: t.TempDir()}
	f.openWithPolicy(t, policy)
	t.Cleanup(func() { f.close(t) })
	fixtureGit(t, f.root, "init", "-q")
	f.edit(t, ".gitignore", "*.log\n")
	f.edit(t, "trace.log", "old")
	f.edit(t, "unrelated", "123456789")
	f.write(t, "one", "a", "ok")
	q := RollbackRequest{SessionID: "one"}
	result, err := f.e.Rollback(ctx, q, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the durable state after the workspace commit but before
	// the journal's final Store update.
	binding, err := f.e.bindCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := binding.key(q.Workspace)
	err = f.e.store.Update(ctx, func(tx Transaction) error {
		log, err := loadRollbacks(tx, key)
		if err != nil {
			return err
		}
		if len(log.Records) != 1 || log.Records[0].Policy != policy {
			return errors.New("missing rollback coverage")
		}
		log.Pending = &log.Records[0]
		log.Records = nil
		return put(tx, rollbackBucket, key, log)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.close(t)
	f.openWithPolicy(t, local.CheckpointPolicy{MaxFileBytes: 8})
	q.RollbackID = result.ID
	// A file ignored now was covered before. An edit must block recovery,
	// and the old policy may not import its new contents.
	f.edit(t, "trace.log", "new-private")
	if _, err = f.e.Redo(ctx, q, nil, nil); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("accepted unverified workspace", err)
	}
	if matches, err := filepath.Glob(filepath.Join(f.state, "checkpoints", "*", "blob-"+digest([]byte("new-private")))); err != nil || len(matches) != 0 {
		t.Fatal("recovery persisted ignored content", matches, err)
	}
	f.edit(t, "trace.log", "old")
	redo, err := f.e.Redo(ctx, q, nil, nil)
	if err != nil || redo.State != "Applied" || redo.Before == result.After {
		t.Fatal("new operation did not use current coverage", redo, err)
	}
	f.check(t, "a", "ok")
	f.check(t, "unrelated", "123456789")
	f.check(t, "trace.log", "old")
}

func TestRollbackBatchOwnership(t *testing.T) {
	ctx := t.Context()
	f := newRollbackFixture(t)
	f.edit(t, "a", "A\nB\nC\nD\n")
	first := f.write(t, "one", "a", "AA\nB\nC\nD\n")
	other := f.write(t, "two", "a", "AA\nBB\nC\nD\n")
	f.write(t, "one", "a", "AA\nBB\nCC\nD\n")
	f.edit(t, "a", "AA\nBB\nCC\nDD\n")
	q := RollbackRequest{SessionID: "one"}
	sets, err := f.e.ChangeSets(ctx, q)
	if err != nil || len(sets) != 2 {
		t.Fatal(sets, err)
	}
	for _, bad := range []RollbackRequest{{SessionID: "one", RunID: other.ID}, {SessionID: "one", TaskID: other.TaskID}, {SessionID: "two", ChangeSetID: sets[0].ID}, {TaskID: first.TaskID, Workspace: core.WorkspaceRef{ID: "other"}}, {SessionID: "one", ChangeSetID: "missing"}, {}} {
		if _, err = f.e.Rollback(ctx, bad, nil, nil); err == nil {
			t.Fatal(bad)
		}
	}
	res, err := f.e.Rollback(ctx, q, nil, nil)
	if err != nil || res.State != "Applied" || len(res.ChangeSetIDs) != 2 {
		t.Fatal(res, err)
	}
	f.check(t, "a", "A\nBB\nC\nDD\n")
	if _, err = f.e.Redo(ctx, q, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.check(t, "a", "AA\nBB\nCC\nDD\n")
	q.ChangeSetID = sets[0].ID
	if _, err = f.e.Rollback(ctx, q, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.check(t, "a", "A\nBB\nCC\nDD\n")
	batch := RollbackRequest{SessionID: "one"}
	remaining, err := f.e.Rollback(ctx, batch, nil, nil)
	if err != nil || len(remaining.ChangeSetIDs) != 1 || remaining.ChangeSetIDs[0] != sets[1].ID {
		t.Fatal(remaining, err)
	}
	retried, err := f.e.Rollback(ctx, batch, nil, nil)
	if err != nil || retried.ID != remaining.ID {
		t.Fatal(retried, err)
	}
	batch.RollbackID = remaining.ID
	if _, err = f.e.Redo(ctx, batch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Policy().Set(ctx, "one", core.ReadOnly); err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Redo(ctx, q, nil, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	f.check(t, "a", "A\nBB\nCC\nDD\n")
}
func TestRollbackConflictSafety(t *testing.T) {
	ctx := t.Context()
	f := newRollbackFixture(t)
	f.edit(t, "a", "base")
	f.write(t, "one", "a", "agent")
	f.write(t, "one", "clean", "private")
	f.edit(t, "a", "user")
	q := RollbackRequest{SessionID: "one"}
	clean := filepath.Join(f.root, "clean")
	info, err := os.Stat(clean)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	model := core.ModelFunc(func(_ context.Context, r core.Request) (core.Reply, error) {
		calls++
		if len(r.Tools) != 0 || len(r.Messages) != 1 || len(r.Instructions) != 1 || r.Messages[0].Text != `[{"path":"a","base":"agent","target":"base","current":"user"}]` {
			t.Fatalf("unexpected request %+v", r)
		}
		return core.Reply{Text: `{"files":[{"path":"a","content":"merged"}]}`}, nil
	})
	yes := func(context.Context, []RollbackConflict) (bool, error) { return true, nil }
	for _, decide := range []ConflictDecision{nil, func(context.Context, []RollbackConflict) (bool, error) { return false, nil }} {
		res, err := f.e.Rollback(ctx, q, decide, model)
		if err != nil || res.State != "Cancelled" || calls != 0 {
			t.Fatal(res, err, calls)
		}
	}
	if _, err = f.e.Rollback(ctx, q, yes, nil); err == nil {
		t.Fatal("nil resolver")
	}
	if _, err = f.e.Rollback(ctx, q, yes, core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: `{"files":[{"path":"clean","content":"hijack"}]}`}, nil
	})); err == nil {
		t.Fatal("foreign path")
	}
	if _, err = f.e.Rollback(ctx, q, yes, core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		f.edit(t, "a", "later")
		return core.Reply{Text: `{"files":[{"path":"a","content":"stale"}]}`}, nil
	})); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	f.check(t, "a", "later")
	f.edit(t, "a", "\x00binary")
	if _, err = f.e.Rollback(ctx, q, yes, model); err == nil || calls != 0 {
		t.Fatal(err, calls)
	}
	after, err := os.Stat(clean)
	if err != nil || !os.SameFile(info, after) || !info.ModTime().Equal(after.ModTime()) {
		t.Fatal("clean path rewritten", err)
	}
	f.check(t, "clean", "private")
	f.edit(t, "a", "user")
	result, err := f.e.Rollback(ctx, q, yes, model)
	if err != nil || calls != 1 || result.State != "Applied" {
		t.Fatal(result, err, calls)
	}
	f.check(t, "a", "merged")
	if _, err = f.e.Redo(ctx, q, nil, nil); err != nil {
		t.Fatal(err)
	}
	f.check(t, "a", "user")
	f.check(t, "clean", "private")
}
