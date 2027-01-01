//go:build live

package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Use only the fixed version probes and a disposable workspace. Exercise the
// full approval/receipt path without interacting with a real user's sessions.
func TestLiveToolApproval(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	r, err := local.New(local.Config{Root: root, StateDir: t.TempDir(), Preferences: func() local.Preferences {
		return local.Preferences{Environment: local.EnvironmentConfig{AutoDiscover: true}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	e, task := hostToolTask(t, Config{Root: root, Mode: core.WorkspaceWrite, Runner: r, Toolset: toolset.Only("exec_command")})
	for _, args := range [][]string{{"go", "version"}, {"npm", "--version"}} {
		call := resourceCall("exec_command", map[string]any{"argv": args, "sandbox_permissions": "require_escalated", "justification": "Check the installed tool version in an empty test directory."})
		got, err := e.Tools().Call(ctx, task, call)
		if err != nil || got.State != "Pending" {
			t.Fatal(got, err)
		}
		if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: got.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
			t.Fatal(err)
		}
		result, err := e.Tools().Result(ctx, got.CallID)
		var receipt struct {
			State, Output string
			Code          *int  `json:"exit_code"`
			Sandboxed     *bool `json:"sandboxed"`
		}
		if err != nil || result.State != "Succeeded" || json.Unmarshal(result.Data, &receipt) != nil || receipt.State != "Exited" ||
			receipt.Code == nil || *receipt.Code != 0 || receipt.Sandboxed == nil || *receipt.Sandboxed || !strings.Contains(receipt.Output, ".") {
			t.Fatal(args, result, err)
		}
		t.Log(args, strings.TrimSpace(receipt.Output))
	}
}
