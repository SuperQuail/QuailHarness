package workbench

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestWorkbenchProposalDiagnostics(t *testing.T) {
	ctx := t.Context()
	var dispatches, executions atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		last := req.Messages[len(req.Messages)-1]
		switch dispatches.Add(1) {
		case 1:
			return core.Reply{}, core.ErrDenied
		case 2:
			return core.Reply{Calls: []core.ProposedCall{{CallID: "hidden", Tool: core.ToolRef{Name: "PRIVATE_tool"}, Args: json.RawMessage(`{}`)}}}, nil
		case 3:
			return core.Reply{Calls: []core.ProposedCall{{CallID: "bad", Tool: core.ToolRef{Name: "exec_command"}, Args: json.RawMessage(`{"argv":["PRIVATE_command"],"cwd":"../PRIVATE_path"}`)}}}, nil
		case 4:
			if last.Role == "tool" && last.Parts[0].Failed && strings.Contains(last.Text, "invalid_cwd") {
				return core.Reply{Text: "acknowledged"}, nil
			}
		}
		return core.Reply{}, core.ErrInvalid
	})
	runner := core.RunnerFunc(func(context.Context, core.ToolContext) (json.RawMessage, error) {
		executions.Add(1)
		return nil, core.ErrDenied
	})
	e, err := app.Open(ctx, app.Config{DataDir: t.TempDir(), Model: model, Runner: runner, Mode: core.FullAccess, Toolset: toolset.Only("exec_command")})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s, err := e.Sessions().Create(ctx, app.SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ reason, notice string }{
		{"core: denied: model response", "模型响应处理被拒绝"},
		{"core: denied: unavailable tool or version", "模型请求了不可用的工具或版本"},
	} {
		result, err := s.Chat(ctx, "inspect")
		if err != nil || result.State != "Failed" || result.Reason != tc.reason {
			t.Fatal(result, err)
		}
		view, err := messages(ctx, e, s.ID)
		if err != nil || view["failureReason"] != tc.notice {
			t.Fatal(view["failureReason"], err)
		}
	}
	result, err := s.Chat(ctx, "继续")
	if err != nil || result.State != "Succeeded" || dispatches.Load() != 4 || executions.Load() != 0 {
		t.Fatal(result, err, dispatches.Load(), executions.Load())
	}
	view, err := messages(ctx, e, s.ID)
	if err != nil || view["failureReason"] != nil {
		t.Fatal(view["failureReason"], err)
	}
	activity := view["activity"].([]object)
	if len(activity) != 1 || activity[0]["runID"] != result.RunID || activity[0]["name"] != "exec_command" || activity[0]["state"] != "Failed" ||
		activity[0]["error"] != "工作目录 cwd 无效，请使用工作区相对路径或省略" || activity[0]["args"] != nil || activity[0]["result"] != nil {
		t.Fatal(activity)
	}
	if b, err := json.Marshal(view); err != nil || strings.Contains(string(b), "PRIVATE_") {
		t.Fatal("untrusted proposal content reached the workbench", err)
	}
}
