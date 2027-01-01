package core

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolPreviewPreservesFailureGuidance(t *testing.T) {
	next := strings.Repeat("Review the workspace size and snapshot performance. ", 3)
	v := raw(map[string]any{"error": "checkpoint_timeout", "next": next, "reason": next, "retry": "after_change", "started": false, "output": strings.Repeat("x", 64000)})
	for _, id := range []string{"", "receipt"} {
		preview := outputPreview(v, 750, id, false)
		var got map[string]any
		if json.Unmarshal(preview, &got) != nil || got["next"] != next || got["reason"] != next || got["started"] != false || got["retry"] != "after_change" || outputCost(preview) > 750 {
			t.Fatalf("lost guidance: %.512s", preview)
		}
	}
}

func TestToolPreviewPrioritizesStderr(t *testing.T) {
	noisy := strings.Repeat("normal output\n", 3000)
	for _, detail := range []string{"missing symbol 缺少定义", "start " + strings.Repeat("汉🦆\n\"\\", 5000) + " end"} {
		v := raw(map[string]any{"exit_code": 2, "state": "Exited", "exit_reason": "non_zero_exit", "stdout": noisy, "output": noisy + detail, "stderr": detail, "output_ref": "archive", "sandbox_hint": "check access"})
		out := PreviewToolOutputs([]ToolOutput{{CallID: "one", Data: v, Failed: true}}, 128000, func(int) string { return "receipt" })
		for _, window := range []int{128000, 12000} {
			if window != 128000 {
				out = projectToolOutputs(out, window, nil, true)
			}
			if len(out) != 1 || !out[0].Failed || outputCost(out[0].Data) > min(8000, window/10) {
				t.Fatal("lost receipt or exceeded budget")
			}
			var obj map[string]any
			if json.Unmarshal(out[0].Data, &obj) != nil || obj["exit_code"] != float64(2) || obj["exit_reason"] != "non_zero_exit" || obj["result_id"] != "receipt" || obj["output_ref"] != "archive" || obj["sandbox_hint"] != "check access" {
				t.Fatalf("lost references %.200s", out[0].Data)
			}
			got, _ := obj["stderr"].(string)
			if len(detail) < 100 {
				if got != detail {
					t.Fatalf("missing short error: %q", got)
				}
			} else if !utf8.ValidString(got) || !strings.HasPrefix(got, "start ") || !strings.HasSuffix(got, " end") || obj["stderr_truncated"] != true {
				t.Fatalf("invalid error excerpt: length=%d", len(got))
			}
		}
	}
}
