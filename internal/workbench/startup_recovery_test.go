package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// Only a receipt is simulated. No command, child job or network request runs.
type startupJob struct{}

func (startupJob) Run(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.Call.Tool.Name != "exec_command" || !tc.AllowBackground {
		return nil, core.ErrDenied
	}
	return json.RawMessage(`{"job_id":"probe","state":"Running","process_ref":"synthetic"}`), nil
}

func (startupJob) WaitJob(ctx context.Context, _, _ string) (json.RawMessage, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *startupCase) seedRecovery(b *testing.B, root, dir string) {
	ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
	defer cancel()
	call := core.ProposedCall{CallID: "probe", Tool: core.ToolRef{Name: "exec_command"}, Args: json.RawMessage(`{"argv":["mock"],"background":true}`)}
	cfg := app.Config{DataDir: dir, Root: root, Runner: startupJob{}, Mode: core.FullAccess, Toolset: toolset.Of(toolset.Commands, toolset.Jobs)}
	if s.Recovery == "approvals" {
		cfg.Mode, cfg.Toolset = core.WorkspaceWrite, toolset.Editor()
		cfg.Policy = core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
			return core.Decision{Verdict: "ask"}, nil
		})
		call.Tool.Name = "write_file"
		call.Args = json.RawMessage(`{"path":"pending.txt","content":"forbidden","approval_timeout_ms":60000}`)
	}
	cfg.Model = core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			return core.Reply{Text: "done"}, nil
		}
		return core.Reply{Calls: []core.ProposedCall{call}}, nil
	})
	e, err := app.Open(ctx, cfg)
	startupCheck(b, err)
	defer e.Close()
	session, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: s.WorkspaceID})
	startupCheck(b, err)
	result, err := session.Chat(ctx, "probe")
	startupCheck(b, err)
	startupCheck(b, e.Close()) // Release the previous owner's OS lock.
	s.RecordID = "probe"
	if s.Recovery == "approvals" {
		s.RecordID = result.ApprovalID
		if s.RecordID == "" {
			b.Fatal("expected pending approval", result.State)
		}
	} else if result.State != "Succeeded" {
		b.Fatal("expected a completed launch run", result.State)
	}
	store, err := app.OpenSQLite(ctx, dir)
	startupCheck(b, err)
	defer func() { startupCheck(b, store.(io.Closer).Close()) }()
	startupCheck(b, store.Update(ctx, func(tx app.Transaction) error {
		raw, err := tx.Get(s.Recovery, s.RecordID)
		if err != nil {
			return err
		}
		var row map[string]json.RawMessage
		if err = json.Unmarshal(raw, &row); err != nil {
			return err
		}
		if s.Recovery == "jobs" {
			if string(row["State"]) != `"Running"` || string(row["Managed"]) != "true" {
				return core.ErrConflict
			}
			return nil
		}
		if string(row["State"]) != `"Pending"` {
			return core.ErrConflict
		}
		// Simulate expiry while the app was closed without waiting on a timer.
		row["ExpiresAt"] = json.RawMessage(`"2000-01-01T00:00:00Z"`)
		raw, err = json.Marshal(row)
		if err != nil {
			return err
		}
		return tx.Put(s.Recovery, s.RecordID, raw)
	}))
}

// Observe the committed state after the measured HTTP calls. Opening a Store
// never calls Engine.recover, claims a lease, or schedules an approval timer.
// This is an upper bound on recovery latency, including observer setup.
func (s startupCase) checkRecovery(t *testing.T, data string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	store, err := app.OpenSQLite(ctx, filepath.Join(data, "workspaces", s.WorkspaceID, "engine"))
	startupCheck(t, err)
	defer func() { startupCheck(t, store.(io.Closer).Close()) }()
	want := "Unknown"
	if s.Recovery == "approvals" {
		want = "Expired"
	}
	var row struct{ State string }
	for {
		startupCheck(t, store.View(ctx, func(r app.Reader) error {
			raw, err := r.Get(s.Recovery, s.RecordID)
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, &row)
		}))
		if row.State == want {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s still %s, want %s", s.Recovery, row.State, want)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := os.Lstat(filepath.Join("workspace0", "pending.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected write during recovery", err)
	}
}
