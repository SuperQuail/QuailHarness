package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/core/toolset"
)

func TestToolProjectionBudget(t *testing.T) {
	large := raw(map[string]any{
		"state": "Exited", "exit_code": 17, "output_ref": "log-1",
		"output": strings.Repeat("汉🦆\"\\\n0123456789abcdef", 2000),
	})
	for _, tc := range []struct{ window, count, limit int }{
		{128_000, 1, 8_000}, {128_000, 3, 12_800}, {1_000_000, 3, 16_000},
		{0, 3, 12_800}, {128_000, 128, 12_800}, {1_000_000, 128, 16_000},
	} {
		t.Run(fmt.Sprintf("window%d-count%d", tc.window, tc.count), func(t *testing.T) {
			outputs := make([]ToolOutput, tc.count)
			for i := range outputs {
				outputs[i] = ToolOutput{CallID: fmt.Sprint(i), Failed: true, Data: large}
			}
			before := bytes.Clone(large)
			locator := func(i int) string { return fmt.Sprintf("%032x", i) }
			got := PreviewToolOutputs(outputs, tc.window, locator)
			if len(got) != len(outputs) || !bytes.Equal(before, large) {
				t.Fatal("lost or mutated receipts")
			}
			total := 0
			for i, out := range got {
				var v struct {
					Truncated         bool
					Head, Tail, State string
					ID                string `json:"result_id"`
					Exit              int    `json:"exit_code"`
					Output            string `json:"output_ref"`
				}
				if out.CallID != fmt.Sprint(i) || !out.Failed || !utf8.Valid(out.Data) || json.Unmarshal(out.Data, &v) != nil ||
					!v.Truncated || v.ID != locator(i) || v.State != "Exited" || v.Exit != 17 || v.Output != "log-1" {
					t.Fatalf("receipt %d lost status or locator: %.320s", i, out.Data)
				}
				if v.Head == "" || v.Tail == "" || !bytes.HasPrefix(large, []byte(v.Head)) || !bytes.HasSuffix(large, []byte(v.Tail)) {
					t.Fatalf("missing or corrupted edges at %d", i)
				}
				n := textTokens(string(out.Data))
				if n > 8_000 {
					t.Fatal("single body", n)
				}
				total += n
			}
			if total > tc.limit || total < tc.limit*9/10 {
				t.Fatalf("body tokens %d, allowance %d", total, tc.limit)
			}
			t.Logf("%d results, %d/%d body tokens", len(got), total, tc.limit)
		})
	}
}

func TestToolProjectionBoundaries(t *testing.T) {
	// The same byte count has a different cost for normal prose and hex runs.
	plain, hex := raw(strings.Repeat("z", 20_000)), raw(strings.Repeat("a", 20_000))
	got := PreviewToolOutputs([]ToolOutput{{Data: hex}, {Data: plain}}, 128_000, func(i int) string {
		if i != 0 {
			t.Fatal("unclipped result required a lookup")
		}
		return "ref"
	})
	if len(got) != 2 || !bytes.Equal(got[1].Data, plain) || bytes.Equal(got[0].Data, hex) ||
		textTokens(string(got[0].Data))+textTokens(string(got[1].Data)) > 12_800 {
		t.Fatal("incorrect token costing or redistribution")
	}
	got[1].Data[0] = '!'
	if !json.Valid(plain) {
		t.Fatal("projected data aliases the receipt")
	}
	invalid := PreviewToolOutputs([]ToolOutput{{Data: []byte{'"', 0xff, '"'}}, {Data: []byte("invalid")}}, 128_000, nil)
	if len(invalid) != 2 {
		t.Fatal("invalid receipt lost its slot")
	}
	for _, out := range invalid {
		if !out.Failed || !utf8.Valid(out.Data) || !json.Valid(out.Data) {
			t.Fatal("malformed data reached the model")
		}
	}
	minCost := textTokens(`{"truncated":true}`)
	batch := []ToolOutput{{Data: plain}, {Data: hex, Failed: true}}
	if got := PreviewToolOutputs(batch, 20*minCost-1, nil); got != nil {
		t.Fatal("insufficient budget must reject the entire batch")
	}
	if got := PreviewToolOutputs(batch, 20*minCost, nil); len(got) != 2 || !got[1].Failed || string(got[0].Data) != `{"truncated":true}` {
		t.Fatal("minimum receipt should fit exactly")
	}
	page := raw(map[string]any{"offset": 3, "bytes": 7, "text": "🦆"})
	if got := PreviewToolOutputs([]ToolOutput{{Data: page}}, 10*minCost, nil); got != nil {
		t.Fatal("must not report progress if no complete rune fits with its cursor")
	}
}

func TestToolProjectionRefit(t *testing.T) {
	const ref = "0123456789abcdef0123456789abcdef"
	const offset = 13
	text := strings.Repeat("界🦆\\", 700)
	command := raw(map[string]any{"state": "Exited", "exit_code": 12, "output": strings.Repeat("日志", 2000)})
	page := raw(map[string]any{"offset": offset, "bytes": offset + len(text), "text": text})
	preview := PreviewToolOutputs([]ToolOutput{
		{CallID: "cmd", Data: command, Failed: true}, {CallID: "page", Data: page},
	}, 4096, func(i int) string {
		if i == 0 {
			return ref
		}
		return ""
	})
	if len(preview) != 2 {
		t.Fatal("initial projection failed")
	}
	req := Request{Messages: []Message{{Role: "user"}, {Role: "assistant"}}}
	before := 0
	for i, out := range preview {
		def, _ := BuiltinTool([]string{"exec_command", "result_read"}[i])
		p := Part{Kind: "tool_call", Tool: def.Ref, CallID: out.CallID, Text: `{}`}
		req.Messages[1].Parts = append(req.Messages[1].Parts, p)
		p.Kind, p.Text, p.Failed = "tool_result", string(out.Data), out.Failed
		req.Messages = append(req.Messages, Message{Role: "tool", Text: p.Text, Parts: []Part{p}})
		before += textTokens(p.Text)
	}
	// Leave a known amount of space for the complete newest batch so that
	// FitContext must refit both projected receipts before dispatch.
	const room = 220
	padding := 4096 - ContextReserve(nil, 4096) - (EstimateContextTokens(req) - before) - room
	req.Messages[0].Text = strings.Repeat("界", padding)
	budget, err := FitContext(&req, nil, 4096, nil, nil)
	if err != nil || budget.Tokens > budget.Hard || before <= room {
		t.Fatal(err, budget, before)
	}
	cmd, read := req.Messages[2].Parts[0], req.Messages[3].Parts[0]
	var v struct {
		ID         string `json:"result_id"`
		Bytes      int
		Head, Tail string
		Exit       int `json:"exit_code"`
	}
	if json.Unmarshal([]byte(cmd.Text), &v) != nil || !cmd.Failed || v.ID != ref || v.Bytes != len(command) || v.Exit != 12 ||
		v.Head == "" || v.Tail == "" || !strings.HasPrefix(string(command), v.Head) || !strings.HasSuffix(string(command), v.Tail) {
		t.Fatalf("refit lost original identity or excerpts: %.360s", cmd.Text)
	}
	var p struct {
		Offset, Bytes int
		Next          int `json:"next_offset"`
		Text          string
	}
	if json.Unmarshal([]byte(read.Text), &p) != nil || p.Offset != offset || p.Bytes != offset+len(text) || p.Next != offset+len(p.Text) ||
		p.Text == "" || !strings.HasPrefix(text, p.Text) || len(p.Text) >= len(text) || textTokens(cmd.Text)+textTokens(read.Text) > room {
		t.Fatalf("refit misreported the next byte: %.360s", read.Text)
	}
	t.Logf("refit %d -> %d body tokens, cursor %d -> %d", before, textTokens(cmd.Text)+textTokens(read.Text), p.Offset, p.Next)
}

func TestToolProjectionCommandChunks(t *testing.T) {
	const locator = "0123456789abcdef0123456789abcdef"
	refs := make([]string, 8)
	for i := range refs {
		refs[i] = fmt.Sprintf("%032x@v1", len(refs)-i)
	}
	data := raw(map[string]any{
		"output": strings.Repeat("日志🦆", 10_000), "state": "Exited", "exit_code": 23,
		"truncated": true, "output_ref": refs[0], "output_refs": refs,
	})
	original := bytes.Clone(data)
	input := []ToolOutput{{CallID: "cmd", Failed: true, Data: data}}
	check := func(out []ToolOutput, limit int, id string, omitted bool) {
		t.Helper()
		var v struct {
			Truncated bool
			State     string
			Exit      int      `json:"exit_code"`
			ID        string   `json:"result_id"`
			First     string   `json:"output_ref"`
			Refs      []string `json:"output_refs"`
			Omitted   bool     `json:"output_refs_omitted"`
		}
		if len(out) != 1 || out[0].CallID != "cmd" || !out[0].Failed || !utf8.Valid(out[0].Data) || json.Unmarshal(out[0].Data, &v) != nil ||
			!v.Truncated || v.State != "Exited" || v.Exit != 23 || v.ID != id || v.Omitted != omitted || !bytes.Equal(data, original) {
			t.Fatalf("lost command metadata at %d tokens: %+v", limit, v)
		}
		if omitted {
			if v.Refs != nil || v.First != "" && v.First != refs[0] || v.First == "" && v.ID == "" {
				t.Fatalf("misleading or unlocatable chunk list: %+v", v)
			}
		} else if v.First != refs[0] || !slices.Equal(v.Refs, refs) {
			t.Fatalf("incomplete or reordered chunks: %+v", v)
		}
		n := textTokens(string(out[0].Data))
		if n > limit {
			t.Fatalf("body %d exceeds %d", n, limit)
		}
		t.Logf("body %d/%d, chunks %d, omitted=%t, result locator=%t", n, limit, len(v.Refs), v.Omitted, v.ID != "")
	}
	locate := func(int) string { return locator }
	full := PreviewToolOutputs(input, 128_000, locate)
	check(full, 8_000, locator, false)
	refit := projectToolOutputs(full, 5120, nil, true)
	check(refit, 512, locator, false)
	short := projectToolOutputs(refit, 1000, nil, true)
	check(short, 100, locator, true)
	check(projectToolOutputs(short, 700, nil, true), 70, locator, true)
	check(PreviewToolOutputs(input, 1000, nil), 100, "", true)
	if got := projectToolOutputs(short, 300, nil, true); got != nil {
		t.Fatal("must not send a partial archive without a locator and omission marker")
	}
}

func TestToolProjectionArtifactLines(t *testing.T) {
	const ref = "0123456789abcdef0123456789abcdef"
	line := strings.Repeat("汉🦆", 25) + "\n"
	for _, partial := range []bool{false, true} {
		content := strings.Repeat(line, 15)
		if partial {
			content = strings.Repeat("汉🦆", 2000) + "\n" + content
		}
		data := raw(map[string]any{"artifact_id": ref, "version": 1, "ref": ref + "@v1", "start": 3,
			"end": 2 + strings.Count(content, "\n"), "total": 30, "content": content})
		got := PreviewToolOutputs([]ToolOutput{{CallID: "read", Data: data}}, 2048, nil)
		var v struct {
			Content, Ref string
			Start, End   int
			Next         int  `json:"next_start"`
			Partial      bool `json:"partial_line"`
			Truncated    bool
		}
		if len(got) != 1 || json.Unmarshal(got[0].Data, &v) != nil || v.Content == "" || !v.Truncated || !utf8.Valid(got[0].Data) ||
			v.Ref != ref+"@v1" || v.Start != 3 || v.Partial != partial || !strings.HasPrefix(content, v.Content) || textTokens(string(got[0].Data)) > 204 {
			t.Fatal("invalid artifact projection", partial, v)
		}
		if partial && (v.End != v.Start || v.Next != 0) || !partial && (v.Content != strings.Repeat(line, v.End-v.Start+1) || v.Next != v.End+1) {
			t.Fatal("cursor advanced past undisclosed content", v)
		}
	}
}

type projectionRunner struct{ RunnerFunc }

func (projectionRunner) ToolBatchSize(calls []ProposedCall) int { return ToolBatchSize(calls) }
func (projectionRunner) BatchContext(ctx context.Context, _ string) context.Context {
	return ctx
}

func TestToolProjectionParallelAndSerial(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	calls := []ProposedCall{
		{CallID: "first", Tool: ToolRef{Name: "read_file"}, Args: raw(map[string]string{"path": "a"})},
		{CallID: "second", Tool: ToolRef{Name: "read_file"}, Args: raw(map[string]string{"path": "b"})},
		{CallID: "command", Tool: ToolRef{Name: "exec_command"}, Args: json.RawMessage(`{"argv":["tool"]}`)},
		{CallID: "missing", Tool: ToolRef{Name: "read_file"}, Args: raw(map[string]string{"path": "missing"})},
	}
	body := strings.Repeat("界", 14_000)
	original := map[string]json.RawMessage{
		"first":   raw("FIRST" + body),
		"second":  raw("SECOND" + body),
		"command": raw(map[string]any{"state": "Exited", "exit_code": 37, "output": body}),
	}
	second := make(chan struct{})
	runner := projectionRunner{func(ctx context.Context, tc ToolContext) (json.RawMessage, error) {
		switch tc.CallID {
		case "first":
			select {
			case <-second:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case "second":
			close(second)
		case "missing":
			return nil, ErrNotFound
		}
		return original[tc.CallID], nil
	}}
	var seen []Message
	model := ModelFunc(func(_ context.Context, req Request) (Reply, error) {
		if len(req.Messages) == 1 {
			return Reply{Calls: calls}, nil
		}
		seen = req.Messages
		return Reply{Text: "done"}, nil
	})
	a, err := NewAgent(AgentConfig{Model: model, Runner: runner, ContextWindow: 128_000, Mode: FullAccess, Toolset: toolset.Only("read_file", "exec_command")})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.RunTurn(ctx, History{}, Message{Text: "run"})
	if err != nil || len(seen) != len(calls)+2 || len(result.History.Messages) != len(seen)+1 {
		t.Fatal(err, len(seen), len(result.History.Messages))
	}
	view := slices.Clone(result.History.Messages)
	if err := previewHistory(view, 128_000); err != nil {
		t.Fatal(err)
	}
	total := 0
	for i, call := range calls {
		m := seen[i+2]
		if m.Role != "tool" || len(m.Parts) != 1 || m.Parts[0].CallID != call.CallID || m.Parts[0].Failed != (i >= 2) ||
			m.Text != m.Parts[0].Text || view[i+2].Text != m.Text || !json.Valid([]byte(m.Text)) || !utf8.ValidString(m.Text) {
			t.Fatalf("mismatched model receipt %d", i)
		}
		if b := original[call.CallID]; b != nil {
			stored := result.History.Messages[i+2]
			if stored.Text != string(b) || stored.Parts[0].Text != string(b) || stored.Text == m.Text {
				t.Fatal("changed raw history or missed projection", call.CallID)
			}
		}
		total += textTokens(m.Parts[0].Text)
	}
	if total > 12_800 || !strings.Contains(seen[2].Text, "FIRST") || !strings.Contains(seen[3].Text, "SECOND") ||
		!strings.Contains(seen[4].Text, `"exit_code":37`) || !strings.Contains(seen[4].Text, `"state":"Exited"`) || !strings.Contains(seen[5].Text, "not_found") {
		t.Fatal("model lost diagnostic, order or batch bound", total)
	}
	if err := previewHistory(view, 1); !errors.Is(err, ErrLimit) {
		t.Fatalf("unrepresentable history: %v", err)
	}
	t.Logf("parallel reads, serial command and error: %d/12800 body tokens", total)
}

func TestToolProjectionFileHistoryAndCompaction(t *testing.T) {
	const window = 8192
	ref := builtinRefForTest(t, "read_file")
	for _, tc := range []struct {
		name, content string
		clipped       bool
	}{
		{"whole", `{"version":"user content"}`, false},
		{"clipped", strings.Repeat("汉🦆", 3200) + "\r\nlast", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.content)
			call := ToolCall{Tool: ref, Args: json.RawMessage(`{"path":"sample"}`)}
			body, err := RenderFileRead(call, data)
			if err != nil {
				t.Fatal(err)
			}
			messages := []Message{
				{Role: "user", Text: "read"},
				{Role: "assistant", Parts: []Part{{Kind: "tool_call", CallID: "r", Tool: ref, Text: string(call.Args)}}},
				{Role: "tool", Text: string(body), Parts: []Part{{Kind: "tool_result", CallID: "r", Tool: ref, Text: string(body)}}},
			}
			original := raw(messages)
			state := &ProtocolState{Owner: "model", Signed: []signedTurn{{Index: 1, Digest: digest(raw(messages[1])), Signatures: map[int]string{0: "opaque"}}}}
			req := Request{Messages: messages}.WithProtocol(state)
			view, err := req.WithToolPreviews(window)
			if err != nil || !view.validProtocol("model") || !bytes.Equal(raw(view.protocol), raw(state)) || !bytes.Equal(raw(view.Messages[1]), raw(messages[1])) {
				t.Fatal("history projection changed the signed assistant turn", err)
			}
			// Compare with the exact same budgeted page before metadata removal.
			clipped := projectToolOutputs([]ToolOutput{{CallID: "r", Data: body}}, window, nil, true)
			var fields map[string]json.RawMessage
			if len(clipped) != 1 || json.Unmarshal(clipped[0].Data, &fields) != nil || string(fields["version"]) != string(raw(revision(data))) {
				t.Fatal("missing internal version before history projection")
			}
			delete(fields, "version")
			shown := view.Messages[2]
			var page fileReadPage
			if shown.Text != shown.Parts[0].Text || !bytes.Equal([]byte(shown.Text), raw(fields)) || json.Unmarshal([]byte(shown.Text), &page) != nil ||
				page.Truncated != tc.clipped || page.StartByte != 0 || page.EndByte != len(page.Content) || page.Content == "" || !strings.HasPrefix(tc.content, page.Content) {
				t.Fatal("history must hide only the file revision and keep the exact byte range")
			}
			if tc.clipped {
				call.Args = raw(map[string]string{"path": "sample", "cursor": page.Next})
				tail, err := RenderFileRead(call, data)
				var next fileReadPage
				if err != nil || page.Next == "" || json.Unmarshal(tail, &next) != nil || next.StartByte != page.EndByte || next.Content == "" ||
					!strings.HasPrefix(tc.content, page.Content+next.Content) {
					t.Fatal("projected cursor skipped or repeated bytes", err)
				}
			}
			plan, err := (History{Messages: messages}).PlanCompaction("summary", window)
			if err != nil || len(plan.Chunks) != 1 || plan.Mark.Digest != digest(original) || !bytes.Equal(original, raw(messages)) {
				t.Fatal("compaction changed the original receipt or its digest", err)
			}
			input := plan.Request().Messages[0].Text
			if !strings.HasPrefix(input, "<conversation_jsonl>\n") || !strings.HasSuffix(input, "\n</conversation_jsonl>") || strings.Contains(input, revision(data)) ||
				!strings.Contains(input, string(raw(transcriptEntry(shown, 2)))) || !strings.Contains(input, string(raw(transcriptEntry(messages[1], 1)))) {
				t.Fatal("standalone compaction sent a different file page or changed the proposal")
			}
		})
	}
}

func TestToolProjectionLocalPages(t *testing.T) {
	def, _ := BuiltinTool("read_file")
	call := ToolCall{Tool: def.Ref, Args: json.RawMessage(`{"path":"file"}`)}
	for _, content := range []string{strings.Repeat("a\n", 2001), strings.Repeat("界", 20_000)} {
		b, err := RenderFileRead(call, []byte(content))
		var p struct {
			Content string
			End     int
			Next    int  `json:"next_start"`
			Partial bool `json:"partial_line"`
		}
		if err != nil || json.Unmarshal(b, &p) != nil || !utf8.Valid(b) || !strings.HasPrefix(content, p.Content) || len(p.Content) > 50<<10 {
			t.Fatal("invalid file page", err)
		}
		if strings.Contains(content, "\n") {
			if p.End != 2000 || p.Next != 2001 || strings.Count(p.Content, "\n") != 2000 {
				t.Fatal("wrong line boundary")
			}
		} else if !p.Partial || p.End != 1 || len(p.Content) < (50<<10)-utf8.UTFMax+1 {
			t.Fatal("wrong oversized-line boundary")
		}
	}
	root := t.TempDir()
	dir := filepath.Join(root, "node_modules")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("界", 500) + "needle" + strings.Repeat("🦆", 500))
	for i := range 101 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.txt", i)), line, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, args := range map[string]map[string]string{
		"grep":     {"path": "node_modules", "pattern": "needle"},
		"glob":     {"path": "node_modules", "pattern": "*.txt"},
		"list_dir": {"path": "node_modules"},
	} {
		count := 0
		for {
			b, err := localTool(t.Context(), root, ToolCall{Tool: builtinRefForTest(t, name), Args: raw(args)})
			var p struct {
				Items []json.RawMessage
				Next  string
			}
			if err != nil || len(b) > 12_000 || !utf8.Valid(b) || json.Unmarshal(b, &p) != nil || len(p.Items) < 1 || len(p.Items) > 100 {
				t.Fatal(name, err, len(b), len(p.Items))
			}
			for _, item := range p.Items {
				if !bytes.Contains(item, []byte(fmt.Sprintf("node_modules/%03d.txt", count))) {
					t.Fatal(name, "non-contiguous cursor", count)
				}
				if name == "grep" {
					var hit struct{ Content string }
					if json.Unmarshal(item, &hit) != nil || utf8.RuneCountInString(hit.Content) > 400 || !strings.Contains(hit.Content, "needle") {
						t.Fatal("incorrect grep excerpt")
					}
				}
				count++
			}
			if p.Next == "" {
				break
			}
			args["cursor"] = p.Next
		}
		if count != 101 {
			t.Fatal(name, "explicit path lost files", count)
		}
	}
}
