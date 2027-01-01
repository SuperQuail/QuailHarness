package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestPrepareToolBatchNormalizesExecutionCopy(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"grep", `{"path":"src","pattern":" a ","context":"2","ignore_case":"true","exclude":"a,b","cursor":12}`, `{"path":"src","pattern":" a ","context":2,"ignore_case":true,"exclude":["a,b"],"cursor":"12"}`},
		{"glob", `{"pattern":"**/*.go","exclude":"tmp"}`, `{"pattern":"**/*.go","exclude":["tmp"]}`},
		{"read_file", `{"path":"a","start":"1","end":2.0}`, `{"path":"a","start":1,"end":2}`},
		{"list_dir", `{"depth":"3","cursor":0}`, `{"depth":3,"cursor":"0"}`},
		{"exec_command", `{"argv":["tool","1","   &  "],"timeout_ms":"100","wait_ms":"0","parallel":"false"}`, `{"argv":["tool","1","   &  "],"timeout_ms":100,"wait_ms":0,"parallel":false}`},
		{"job_output", `{"job_id":"x","cursor":"55","wait_ms":"12"}`, `{"job_id":"x","cursor":55,"wait_ms":12}`},
		{"result_read", `{"result_id":"ref","offset":"0","limit":"64"}`, `{"result_id":"ref","offset":0,"limit":64}`},
		{"read_file", ` { "path": "already-valid" } `, ` { "path": "already-valid" } `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, _ := BuiltinTool(tc.name)
			calls := []ProposedCall{{CallID: "a", Tool: def.Ref, Args: json.RawMessage(tc.input)}}
			got, feedback, err := PrepareToolBatch([]ToolDef{def}, calls)
			if err != nil || feedback != nil || len(got) != 1 || got[0].Tool != def.Ref || got[0].CallID != "a" || ValidateToolArgs(def, got[0].Args) != nil {
				t.Fatal(err, got, feedback)
			}
			var want, actual map[string]json.RawMessage
			if json.Unmarshal(got[0].Args, &actual) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !bytes.Equal(raw(actual), raw(want)) {
				t.Fatalf("got %s, want %s", got[0].Args, tc.want)
			}
			if tc.want == tc.input && string(got[0].Args) != tc.input {
				t.Fatal("already-valid JSON was rewritten")
			}
			got[0].Args[0], got[0].CallID = '!', "changed"
			if string(calls[0].Args) != tc.input || calls[0].CallID != "a" {
				t.Fatal("execution copy aliases history")
			}
		})
	}
}

func TestPrepareToolBatchBindsOnlyOfferedShell(t *testing.T) {
	base, _ := BuiltinTool("exec_command")
	def := CommandToolForShell(base, "pwsh")
	const script = `{"command":"Write-Output 'a & b'","wait_ms":"0"}`
	const argv = ` { "argv": ["tool", "a & b"] } `
	calls := []ProposedCall{{CallID: "s", Tool: base.Ref, Args: json.RawMessage(script)}, {CallID: "a", Tool: base.Ref, Args: json.RawMessage(argv)}}
	got, feedback, err := PrepareToolBatch([]ToolDef{def}, calls)
	if err != nil || feedback != nil || len(got) != 2 || string(got[1].Args) != argv || string(calls[0].Args) != script {
		t.Fatal("changed argv or original script", err, feedback)
	}
	var cmd commandArgs
	if json.Unmarshal(got[0].Args, &cmd) != nil || cmd.Command != "Write-Output 'a & b'" || cmd.Shell != "pwsh" || ValidateToolArgs(base, got[0].Args) != nil {
		t.Fatal("script not pinned to the offered interpreter", string(got[0].Args))
	}
	for _, shell := range []string{"", "none", "unknown"} {
		_, feedback, err := PrepareToolBatch([]ToolDef{CommandToolForShell(base, shell)}, calls[:1])
		if err != nil || len(feedback) != 1 || !feedback[0].Failed || feedback[0].CallID != "s" {
			t.Fatal("inferred an unavailable interpreter", shell, feedback, err)
		}
	}
}

func TestPrepareToolBatchPartialReadsOnly(t *testing.T) {
	grep, _ := BuiltinTool("grep")
	read, _ := BuiltinTool("read_file")
	calls := []ProposedCall{
		{CallID: "a", Tool: grep.Ref, Args: json.RawMessage(`{"pattern":"ok","context":"1"}`)},
		{CallID: "b", Tool: grep.Ref, Args: json.RawMessage(`{"pattern":"x","root":"sensitive","context":"1"}`)},
		{CallID: "c", Tool: read.Ref, Args: json.RawMessage(`{"path":"ok"}`)},
	}
	defs := []ToolDef{grep, read}
	got, feedback, err := PrepareToolBatch(defs, calls)
	if err != nil || len(feedback) != 3 || len(got) != 3 || !reflect.DeepEqual(feedback[0], ToolOutput{}) || !reflect.DeepEqual(feedback[2], ToolOutput{}) ||
		feedback[1].CallID != "b" || !feedback[1].Failed || !bytes.Contains(feedback[1].Data, []byte(`"field":"root"`)) || bytes.Contains(feedback[1].Data, []byte("sensitive")) ||
		!bytes.Contains(got[0].Args, []byte(`"context":1`)) || !bytes.Equal(got[1].Args, calls[1].Args) {
		t.Fatal(err, got, feedback)
	}
	for _, tc := range []struct{ name, args string }{
		{"write_file", `{"path":"dst","content":"x","expected_version":"absent"}`},
		{"exec_command", `{"argv":["tool"]}`},
		{"job_list", `{}`},
		{"echo", `{"text":"ok"}`},
	} {
		def, ok := BuiltinTool(tc.name)
		if !ok {
			def = echoToolForTest()
		}
		mixed := append(calls, ProposedCall{CallID: "d", Tool: def.Ref, Args: json.RawMessage(tc.args)})
		_, feedback, err := PrepareToolBatch(append(defs, def), mixed)
		if err != nil || len(feedback) != len(mixed) {
			t.Fatal(tc.name, feedback, err)
		}
		for i, f := range feedback {
			if !f.Failed || f.CallID != mixed[i].CallID || (i != 1) != bytes.Contains(f.Data, []byte("batch_skipped")) {
				t.Fatalf("%s call %d: %s", tc.name, i, f.Data)
			}
		}
	}
}

func TestPrepareToolBatchRejectsAmbiguousArguments(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"grep", `{"context":"2","pattern":"a","pattern":"b"}`},
		{"grep", `{"pattern":` + strings.Repeat("[", 65) + `1` + strings.Repeat("]", 65) + `,"pattern":"ok","context":"2"}`},
		{"grep", `{"pattern":"a","ignore_case":"yes"}`},
		{"grep", `{"pattern":"a","context":"1.5"}`},
		{"grep", `{"pattern":"a","context":"99"}`},
		{"grep", `{"pattern":"a","path":12}`},
		{"grep", `{"pattern":"a","approval_timeout_ms":"1000"}`},
		{"exec_command", `{"argv":"echo hello","wait_ms":"100"}`},
		{"exec_command", `{"command":1,"shell":"bash"}`},
		{"exec_command", `{"argv":["tool"],"sandbox_permissions":true,"justification":"reason"}`},
		{"exec_command", `{"argv":["tool"],"background":"true"}`},
		{"exec_command", `{"argv":["tool"],"wait_ms":"100","unknown":true}`},
		{"move_path", `{"from":"a","to":5,"overwrite":"true"}`},
		{"edit_file", `{"path":"a","edits":[{"old":"a","new":"b","replace_all":"true"}]}`},
		{"write_file", `{"path":1,"content":2,"expected_version":"absent"}`},
	} {
		def, _ := BuiltinTool(tc.name)
		_, fb, err := PrepareToolBatch([]ToolDef{def}, []ProposedCall{{CallID: "x", Tool: def.Ref, Args: json.RawMessage(tc.input)}})
		if err != nil || len(fb) != 1 || !fb[0].Failed || fb[0].CallID != "x" || !bytes.Contains(fb[0].Data, []byte("invalid_arguments")) {
			t.Errorf("%s: %v %v", tc.input, err, fb)
		}
	}
}

func TestPrepareToolBatchInvalidCWDWithBadSibling(t *testing.T) {
	grep, _ := BuiltinTool("grep")
	cmd, _ := BuiltinTool("exec_command")
	calls := []ProposedCall{
		{CallID: "bad", Tool: grep.Ref, Args: json.RawMessage(`{}`)},
		{CallID: "b", Tool: cmd.Ref, Args: json.RawMessage(`{"argv":["tool"],"cwd":"../escape","wait_ms":"10"}`)},
	}
	got, feedback, err := PrepareToolBatch([]ToolDef{grep, cmd}, calls)
	if err != nil || !reflect.DeepEqual(got, calls) || len(feedback) != 2 || !feedback[0].Failed || feedback[0].CallID != "bad" ||
		!bytes.Contains(feedback[0].Data, []byte(`"reason_code":"missing_field"`)) || !bytes.Contains(feedback[0].Data, []byte(`"field":"pattern"`)) {
		t.Fatal(got, feedback, err)
	}
	checkCWDFeedback(t, feedback[1], "b")
}

func TestPrepareToolBatchHardFailures(t *testing.T) {
	grep, _ := BuiltinTool("grep")
	cmd, _ := BuiltinTool("exec_command")
	bad := ProposedCall{CallID: "bad", Tool: grep.Ref, Args: json.RawMessage(`{}`)}
	for _, tc := range []struct {
		call ProposedCall
		want error
	}{
		{bad, ErrInvalid},
		{ProposedCall{Tool: grep.Ref, Args: bad.Args}, ErrInvalid},
		{ProposedCall{CallID: "b", Tool: ToolRef{Name: "grep", Version: "stale"}, Args: bad.Args}, ErrDenied},
		{ProposedCall{CallID: "b", Tool: builtinRefForTest(t, "read_file"), Args: bad.Args}, ErrDenied},
		{ProposedCall{CallID: "b", Tool: grep.Ref, Args: json.RawMessage(`{"context":`)}, ErrInvalid},
		{ProposedCall{CallID: "b", Tool: grep.Ref, Args: make(json.RawMessage, MaxToolBytes+1)}, ErrLimit},
		{ProposedCall{CallID: "b", Tool: ToolRef{Name: cmd.Ref.Name, Version: "stale"}, Args: json.RawMessage(`{"argv":["tool"],"cwd":"../escape","wait_ms":"10"}`)}, ErrDenied},
	} {
		got, feedback, err := PrepareToolBatch([]ToolDef{grep, cmd}, []ProposedCall{bad, tc.call})
		if got != nil || feedback != nil || !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.call.CallID, err, tc.want)
		}
	}
	if got, feedback, err := PrepareToolBatch(nil, make([]ProposedCall, 129)); got != nil || feedback != nil || !errors.Is(err, ErrLimit) {
		t.Fatal("oversized batch", err)
	}
}
