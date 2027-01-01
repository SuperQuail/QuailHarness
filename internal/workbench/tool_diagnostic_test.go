package workbench

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/superquail/quailharness/app"
)

func TestWorkbenchToolDiagnostics(t *testing.T) {
	for _, tc := range []struct{ name, code, detail, want string }{
		{"agent_spawn", "denied", "parallel_workspace", "独立工作区"},
		{"agent_spawn", "limit", "child_concurrency", "并发"},
		{"agent_spawn", "limit", "child_capacity", "总数"},
		{"agent_send", "step_limit", "", "步数"},
		{"agent_send", "budget_exceeded", "", "预算"},
		{"exec_command", "denied", "review_escalation", "自动审批"},
		{"exec_command", "process_start_failed", "access_denied", "拒绝访问"},
		{"exec_command", "checkpoint_timeout", "", "命令未启动"},
		{"exec_command", "command_timeout", "", "命令执行超时"},
		{"exec_command", "operation_failed", "PRIVATE_HOST_ERROR", "命令执行失败"},
		{"list_dir", "denied", "outside_workspace", "授权范围"},
	} {
		got := toolFailureReason(app.Activity{Name: tc.name, Error: tc.code, ErrorReason: tc.detail})
		if !strings.Contains(got, tc.want) || strings.Contains(got, "PRIVATE") {
			t.Errorf("%s/%s: %s", tc.code, tc.detail, got)
		}
	}
}

func TestCommandExcerptPreservesStderr(t *testing.T) {
	noisy := strings.Repeat("large<>&中文", 10000)
	for _, stderr := range []string{"关键错误", "first\n" + noisy + "\nlast"} {
		src := map[string]any{"stderr": stderr, "stdout": noisy, "output": noisy + stderr, "process_ref": "PRIVATE", "exit_code": 42, "state": "Exited", "timed_out": false}
		out := commandExcerpt(src, 1024)
		b, err := json.Marshal(out)
		got, _ := out["stderr"].(string)
		if err != nil || len(b) > 1024 || out["exit_code"] != 42 || out["truncated"] != true || strings.Contains(string(b), "PRIVATE") || !utf8.ValidString(got) {
			t.Fatalf("invalid excerpt: %.160s", b)
		}
		if got != stderr && !(strings.HasPrefix(got, "first") && strings.HasSuffix(got, "last")) {
			t.Fatalf("lost stderr: %.160s", got)
		}
	}
}
