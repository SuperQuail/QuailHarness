package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestApprovalDeadlineAndContinuation(t *testing.T) {
	for _, kind := range []string{"timeout", "no-timeout", "reopen", "approval-first", "auto-ask"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			var count atomic.Int32
			runner := core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
				count.Add(1)
				return raw(map[string]any{"state": "Exited", "exit_code": 0, "output": "completed"}), nil
			})
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				last := req.Messages[len(req.Messages)-1]
				if last.Role == "tool" {
					if strings.Contains(last.Text, approvalTimeoutCode) {
						return core.Reply{Text: "continued without execution"}, nil
					}
					if strings.Contains(last.Text, "completed") {
						return core.Reply{Text: "executed"}, nil
					}
					return core.Reply{Text: "unexpected receipt: " + last.Text}, nil
				}
				args := map[string]any{"argv": []string{"example"}, "timeout_ms": 5000}
				if kind != "no-timeout" {
					args["approval_timeout_ms"] = 500
				}
				if kind == "approval-first" {
					args["approval_timeout_ms"] = 30000
				}
				return core.Reply{Calls: []core.ProposedCall{{CallID: "probe", Tool: core.ToolRef{Name: "exec_command"}, Args: raw(args)}}}, nil
			})
			cfg := Config{DataDir: t.TempDir(), Model: model, Runner: runner, Mode: core.FullAccess, Toolset: toolset.Only("exec_command"), Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
				return core.Decision{Verdict: "ask"}, nil
			})}
			if kind == "auto-ask" {
				cfg.Mode = core.AutoApprove
				cfg.Policy = nil
				cfg.Models = ModelMap{"review": core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
					return core.Reply{Text: `{"decision":"ask","risk":"medium","reason":"Require a human decision."}`}, nil
				})}
			}
			e := mustOpen(t, cfg)
			if kind == "auto-ask" {
				if _, err := e.Models().Bind(ctx, Binding{Purpose: PurposeApproval, ModelID: "review"}); err != nil {
					t.Fatal(err)
				}
			}
			s := mustCreate(t, e, SessionConfig{Scope: "demo"})
			res, err := s.Chat(ctx, "check")
			if err != nil || res.ApprovalID == "" {
				t.Fatal(res, err)
			}
			ap, err := e.Approvals().Get(ctx, res.ApprovalID)
			if err != nil || ap.ExpiresAt.IsZero() != (kind == "no-timeout") {
				t.Fatal(ap, err)
			}
			if kind == "reopen" {
				if err = e.Close(); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Until(ap.ExpiresAt) + time.Millisecond)
				e = mustOpen(t, cfg)
			}
			if kind == "no-timeout" || kind == "approval-first" {
				if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowSessionRead}, Expect(1)); !errors.Is(err, core.ErrDenied) {
					t.Fatalf("command accepted session grant: %v", err)
				}
				if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(1)); err != nil {
					t.Fatal(err)
				}
			}
			final, err := e.Runs().Wait(ctx, res.RunID)
			if err != nil || final.State != "Succeeded" {
				t.Fatal(final, err)
			}
			if kind == "no-timeout" || kind == "approval-first" {
				if count.Load() != 1 || final.Text != "executed" {
					t.Fatal(count.Load(), final.Text)
				}
			} else {
				if count.Load() != 0 || final.Text != "continued without execution" {
					t.Fatal(count.Load(), final.Text)
				}
				if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: ap.ID, Choice: core.AllowOnce}, Expect(1)); !errors.Is(err, ErrApprovalExpired) {
					t.Fatal("accepted a late decision", err)
				}
				events, err := e.Approvals().Pending(ctx, "")
				if err != nil || len(events) != 0 {
					t.Fatal(events, err)
				}
			}
		})
	}
}
