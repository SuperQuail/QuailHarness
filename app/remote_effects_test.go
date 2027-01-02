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

// An SSH-shaped fixed runner. Only the fixture knows the temporary directory.
// Drop the reply AFTER applying a real change and keep the original receipt.
type receiptTarget struct {
	*targetRunner
	engine                  *Engine
	generation              string
	legacy, applies, writes int
	lost, wrong             bool
	queries                 []string
	receipt                 core.ToolResult
	observed                bool
}

func (r *receiptTarget) Generation() string   { return r.generation }
func (r *receiptTarget) RepositoryID() string { return "repo" }
func (r *receiptTarget) ApplyChange(ctx context.Context, ref core.WorkspaceRef, p local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	r.legacy++
	return r.ApplyChangeWithID(ctx, "ephemeral", ref, p, resolutions)
}
func (r *receiptTarget) ApplyChangeWithID(ctx context.Context, id string, ref core.WorkspaceRef, p local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	r.applies++
	r.probe(ctx, id)
	v, err := r.Runner.ApplyChange(ctx, ref, p, resolutions)
	if err != nil {
		return v, err
	}
	r.receipt = core.ToolResult{ActionID: id, State: "Succeeded", Data: raw(v)}
	if r.lost {
		return local.Snapshot{}, core.ErrOutcomeUnknown
	}
	return v, nil
}
func (r *receiptTarget) probe(ctx context.Context, id string) {
	// A nested writer can enter only if dispatch already committed and no
	// storage transaction is waiting on the runner.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r.observed = r.engine.store.Update(ctx, func(tx Transaction) error {
		b, err := tx.Get("remote_actions", id)
		if err != nil {
			return err
		}
		for _, piece := range []string{id, r.root, r.identity, r.generation, "repo", "Dispatched", "Digest"} {
			if !strings.Contains(string(b), piece) {
				return core.ErrConflict
			}
		}
		return nil
	}) == nil
}
func (r *receiptTarget) Reconcile(ctx context.Context, id string) (core.ToolResult, error) {
	r.queries = append(r.queries, id)
	v := r.receipt
	if r.wrong {
		v.ActionID = "foreign"
	}
	if id != r.receipt.ActionID {
		return core.ToolResult{}, core.ErrOutcomeUnknown
	}
	return v, nil
}
func (r *receiptTarget) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	v, err := r.targetRunner.Run(ctx, tc)
	if tc.Call.Tool.Name == "write_file" && err == nil {
		r.writes++
		if r.lost {
			r.probe(ctx, tc.ActionID)
			r.receipt = core.ToolResult{ActionID: tc.ActionID, CallID: tc.CallID, State: "Succeeded", Data: v}
			return nil, core.ErrOutcomeUnknown
		}
	}
	return v, err
}
func (r *receiptTarget) open(t *testing.T, dir string, model core.LanguageModel) *Engine {
	t.Helper()
	e := mustOpen(t, Config{Root: r.root, Runner: r, Mode: core.WorkspaceWrite, Policy: core.AuthorizeFunc(permitForTest), Model: model, Toolset: toolset.Only("write_file"), DataDir: dir})
	r.engine = e
	return e
}

type remoteRecovery interface {
	RemotePending(context.Context) (bool, error)
	ReconcileRemote(context.Context) error
	StopRemote(context.Context) error
}

func TestRemoteChangeReceiptRestart(t *testing.T) {
	for _, kind := range []string{"restore", "rollback", "redo", "write_file"} {
		t.Run(kind, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			r := &receiptTarget{targetRunner: newTargetRunner(t), generation: "runner-1"}
			calls := make(agentTestModel)
			e := r.open(t, dir, core.ModelFunc(calls.generate))
			run, turn := startAgentRun(t, ctx, e, calls)
			r.lost = kind == "write_file"
			v, callErr := e.Tools().Call(ctx, run.TaskID, resourceCall("write_file", map[string]any{"path": "a", "content": "saved", "expected_version": "absent"}), Key("once"))
			if callErr != nil || r.lost && v.State != "Unknown" || !r.lost && v.State != "Succeeded" {
				t.Fatal(v, callErr)
			}
			turn.answer <- core.Reply{Text: "done"}
			if _, err := e.Runs().Wait(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			q := RollbackRequest{TaskID: run.TaskID}
			file := filepath.Join(r.backing, "a")
			var err error
			var cp FileCheckpoint
			before := 0
			switch kind {
			case "restore":
				cp, err = e.SaveFileCheckpoint(ctx, q, "saved")
				if err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(file, []byte("later"), 0600); err != nil {
					t.Fatal(err)
				}
				plan, er := e.PreviewFileRestore(ctx, q, cp.ID)
				if er != nil {
					t.Fatal(er)
				}
				r.lost = true
				_, err = e.RestoreFileCheckpoint(ctx, q, cp.ID, plan.Current)
			case "rollback":
				r.lost = true
				_, err = e.Rollback(ctx, q, nil, nil)
			case "redo":
				first, er := e.Rollback(ctx, q, nil, nil)
				if er != nil {
					t.Fatal(er)
				}
				before = 1
				q.RollbackID = first.ID
				r.lost = true
				_, err = e.Redo(ctx, q, nil, nil)
			}
			if kind != "write_file" && !errors.Is(err, core.ErrOutcomeUnknown) {
				t.Fatal("lost receipt", err)
			}
			if r.legacy != 0 || !r.observed || r.receipt.ActionID == "" {
				t.Fatalf("pre-dispatch intention missing: legacy=%d applied=%d observed=%v writes=%d", r.legacy, r.applies, r.observed, r.writes)
			}
			if err = e.Close(); err != nil {
				t.Fatal(err)
			}
			r.generation = "runner-2"
			e = r.open(t, dir, core.ModelFunc(calls.generate))
			if len(r.queries) != 0 {
				t.Fatal("recovery dialled before explicit reconcile")
			}
			api := any(e).(remoteRecovery)
			if pending, er := api.RemotePending(ctx); !pending || er != nil {
				t.Fatal(pending, er)
			}
			r.wrong = true
			if er := api.ReconcileRemote(ctx); !errors.Is(er, core.ErrOutcomeUnknown) {
				t.Fatal("foreign receipt accepted", er)
			}
			if _, er := e.Rollback(ctx, RollbackRequest{TaskID: run.TaskID}, nil, nil); !errors.Is(er, core.ErrOutcomeUnknown) {
				t.Fatal("unresolved write not blocked", er)
			}
			r.wrong = false
			if er := api.ReconcileRemote(ctx); er != nil {
				t.Fatal(er)
			}
			if er := api.ReconcileRemote(ctx); er != nil {
				t.Fatal(er)
			}
			if pending, er := api.RemotePending(ctx); pending || er != nil {
				t.Fatal(pending, er)
			}
			if kind == "rollback" {
				if got, er := e.Rollback(ctx, q, nil, nil); er != nil || got.ID != r.receipt.ActionID {
					t.Fatal(got, er)
				}
			}
			if kind == "redo" {
				if got, er := e.Redo(ctx, q, nil, nil); er != nil || got.ID != r.receipt.ActionID {
					t.Fatal(got, er)
				}
			}
			if kind == "restore" {
				list, er := e.FileCheckpoints(ctx, q)
				if er != nil || len(list) != 2 || list[0].Source != "before_restore" {
					t.Fatal(list, er)
				}
			}
			if kind == "write_file" {
				got, er := e.Tools().Result(ctx, r.receipt.CallID)
				if er != nil || got.State != "Succeeded" {
					t.Fatal(got, er)
				}
			} else {
				before++
			}
			if len(r.queries) != 2 || r.queries[0] != r.receipt.ActionID || r.queries[1] != r.receipt.ActionID || r.writes != 1 || r.applies != before {
				t.Fatalf("queries=%v writes=%d applies=%d", r.queries, r.writes, r.applies)
			}
			b, er := os.ReadFile(file)
			if kind == "rollback" {
				if !errors.Is(er, os.ErrNotExist) {
					t.Fatal(er)
				}
			} else if er != nil || string(b) != "saved" {
				t.Fatal(string(b), er)
			}
			t.Logf("writes=%d applies=%d original-ID queries=%d", r.writes, r.applies, len(r.queries))
		})
	}
}
