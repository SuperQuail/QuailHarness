package core

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestValidateToolBatchFeedback(t *testing.T) {
	grep, _ := BuiltinTool("grep")
	calls := []ProposedCall{
		{CallID: "unknown", Tool: grep.Ref, Args: raw(map[string]any{"pattern": "private", "root": "private"})},
		{CallID: "missing", Tool: grep.Ref, Args: raw(map[string]any{"path": "private"})},
		{CallID: "type", Tool: grep.Ref, Args: raw(map[string]any{"pattern": "x", "context": "private"})},
		{CallID: "duplicate", Tool: grep.Ref, Args: json.RawMessage(`{"pattern":"private","pattern":"private"}`)},
		{CallID: "deep", Tool: grep.Ref, Args: json.RawMessage(`{"pattern":` + strings.Repeat("[", 65) + `"private"` + strings.Repeat("]", 65) + `}`)},
		{CallID: "valid", Tool: grep.Ref, Args: raw(map[string]any{"pattern": "private"})},
	}
	out, err := ValidateToolBatch([]ToolDef{grep}, calls)
	if err != nil || len(out) != len(calls) {
		t.Fatal(out, err)
	}
	for i, want := range []struct{ hint, code, field string }{
		{"root", "unknown_field", "root"},
		{"Missing required fields", "missing_field", "pattern"},
		{"context (integer)", "invalid_value", ""},
		{"unique keys", "duplicate_keys", ""},
		{"64 levels", "invalid_value", ""},
		{"batch_skipped", "", ""},
	} {
		got := out[i]
		text := string(got.Data)
		var data map[string]string
		if !got.Failed || got.CallID != calls[i].CallID || json.Unmarshal(got.Data, &data) != nil ||
			!strings.Contains(text, want.hint) || strings.Contains(text, "private") ||
			data["reason_code"] != want.code || data["field"] != want.field {
			t.Errorf("call %s: %s", calls[i].CallID, text)
		}
	}
}

func TestToolBatchOmitsUnsafeArgumentFields(t *testing.T) {
	grep, _ := BuiltinTool("grep")
	for _, key := range []string{"private\ntext", "private/path", strings.Repeat("x", 33)} {
		call := ProposedCall{CallID: "bad", Tool: grep.Ref, Args: raw(map[string]any{"pattern": "x", key: "private"})}
		out, err := ValidateToolBatch([]ToolDef{grep}, []ProposedCall{call})
		if err != nil || len(out) != 1 {
			t.Fatal(out, err)
		}
		var data map[string]string
		if json.Unmarshal(out[0].Data, &data) != nil || data["reason_code"] != "unknown_field" ||
			data["field"] != "" || strings.Contains(string(out[0].Data), "private") || strings.Contains(data["reason"], key) {
			t.Fatal(data)
		}
	}
}

func TestValidateToolBatchKeepsHardFailures(t *testing.T) {
	grep, _ := BuiltinTool("grep")
	command, _ := BuiltinTool("exec_command")
	broken := echoToolForTest()
	broken.Schema = json.RawMessage(`{"type":"string"}`)
	bad := ProposedCall{CallID: "first", Tool: grep.Ref, Args: json.RawMessage(`{}`)}
	for _, tc := range []struct {
		call ProposedCall
		want error
	}{
		{bad, ErrInvalid},
		{ProposedCall{CallID: "other", Tool: grep.Ref, Args: json.RawMessage(`{`)}, ErrInvalid},
		{ProposedCall{CallID: "other", Tool: broken.Ref, Args: json.RawMessage(`{}`)}, ErrInvalid},
		{ProposedCall{CallID: "other", Tool: ToolRef{Name: "hidden"}, Args: json.RawMessage(`{}`)}, ErrDenied},
		{ProposedCall{CallID: "other", Tool: command.Ref, Args: json.RawMessage(`{"argv":["test"],"cwd":"../outside"}`)}, ErrDenied},
		{ProposedCall{CallID: "other", Tool: grep.Ref, Args: make(json.RawMessage, MaxToolBytes+1)}, ErrLimit},
	} {
		out, err := ValidateToolBatch([]ToolDef{grep, command, broken}, []ProposedCall{bad, tc.call})
		if out != nil || !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, %v, want %v", tc.call.Tool.Name, out, err, tc.want)
		}
	}
}
