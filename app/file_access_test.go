package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func TestSessionReadApproval(t *testing.T) {
	root, dir, state := t.TempDir(), t.TempDir(), t.TempDir()
	target := filepath.Join(dir, "report.txt")
	other := filepath.Join(dir, "other.txt")
	for _, name := range []string{target, other} {
		if err := os.WriteFile(name, []byte("first-version"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	var e *Engine
	open := func() {
		r, err := local.New(local.Config{Root: root})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		lm := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			msg := req.Messages[len(req.Messages)-1]
			if msg.Role == "tool" {
				var x struct{ Content, Error string }
				if json.Unmarshal([]byte(msg.Text), &x) != nil {
					return core.Reply{}, core.ErrInvalid
				}
				return core.Reply{Text: x.Content + x.Error}, nil
			}
			path := target
			if msg.Text == "other" {
				path = other
			}
			return core.Reply{Calls: []core.ProposedCall{{CallID: uid(), Tool: core.ToolRef{Name: "read_file"}, Args: raw(map[string]any{"path": path, "justification": "Compare this document with the project."})}}}, nil
		})
		e = mustOpen(t, Config{DataDir: state, Model: lm, Mode: core.WorkspaceWrite, Runner: r, Root: root, Toolset: toolset.Only("read_file")})
	}
	open()
	a := mustCreate(t, e, SessionConfig{Scope: "same"})
	b := mustCreate(t, e, SessionConfig{Scope: "same"})
	ask := func(sid, what string, choice core.Choice, want string) {
		t.Helper()
		s, err := e.Sessions().Get(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		res, err := s.Chat(ctx, what)
		if err != nil {
			t.Fatal(err)
		}
		if choice != "" {
			if res.ApprovalID == "" || res.WaitReason != "approval" {
				t.Fatalf("expected approval, got %+v", res)
			}
			ap, err := e.Approvals().Get(ctx, res.ApprovalID)
			if err != nil || !ap.ExternalRead || !ap.ExpiresAt.IsZero() || len(ap.Paths) != 1 {
				t.Fatal(ap, err)
			}
			if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: choice}, Expect(ap.Version)); err != nil {
				t.Fatal(err)
			}
			res, err = e.Runs().Wait(ctx, res.RunID)
		}
		if err != nil || res.State != "Succeeded" || res.Text != want {
			t.Fatalf("want %q got %+v %v", want, res, err)
		}
	}
	ask(a.ID, "read", core.AllowOnce, "first-version")
	ask(a.ID, "read", core.AllowSessionRead, "first-version")
	ask(b.ID, "read", core.Deny, "denied")
	original, err := e.Sessions().Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := original.Messages(ctx, Page{})
	if err != nil || len(messages.Items) == 0 {
		t.Fatal(err)
	}
	branch, err := original.Fork(ctx, messages.Items[len(messages.Items)-1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	ask(branch.ID, "read", core.Deny, "denied")
	ask(a.ID, "other", core.Deny, "denied")
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	open()
	ask(a.ID, "read", "", "first-version")
	if err := os.Rename(target, target+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	ask(a.ID, "read", core.AllowSessionRead, "replacement")
	grants, err := e.FileReadGrants(ctx, a.ID)
	if err != nil || len(grants) != 1 || grants[0].Path != target {
		t.Fatal(grants, err)
	}
	if err = e.RevokeFileRead(ctx, b.ID, grants[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if err = e.RevokeFileRead(ctx, a.ID, grants[0].ID); err != nil {
		t.Fatal(err)
	}
	ask(a.ID, "read", core.AllowSessionRead, "replacement")
	row, err := e.Sessions().Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Sessions().Delete(ctx, a.ID, Expect(row.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err = read[[]sessionRead](ctx, e, fileGrantsBucket, a.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("grant survived session deletion", err)
	}
}

func TestFileIdentityBeforeDecision(t *testing.T) {
	root := t.TempDir()
	dir := t.TempDir()
	p := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(p, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := local.New(local.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	e, task := hostToolTask(t, Config{Runner: r, Root: root, Mode: core.WorkspaceWrite, Toolset: toolset.Only("read_file", "write_file")})
	ctx := t.Context()
	result, err := e.Tools().Call(ctx, task, resourceCall("read_file", map[string]any{"path": p}))
	if err != nil || result.State != "Pending" {
		t.Fatal(result, err)
	}
	if err = os.Rename(p, p+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: result.ApprovalID, Choice: core.AllowSessionRead}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	denied, err := e.Tools().Result(ctx, result.CallID)
	if err != nil || denied.State == "Succeeded" || strings.Contains(string(denied.Data), "replacement") {
		t.Fatal(denied, err)
	}
	write, err := e.Tools().Call(ctx, task, resourceCall("write_file", map[string]any{"path": p, "content": "override", "expected_version": "absent"}))
	if err != nil || write.State != "Denied" {
		t.Fatal(write, err)
	}
}
