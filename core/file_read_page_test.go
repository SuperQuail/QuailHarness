package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// Start with the real tool JSON, then use only the cursor the model actually
// received. In particular the second fit cannot rely on an internal version.
func TestFileReadProjectedRanges(t *testing.T) {
	ref := builtinRefForTest(t, "read_file")
	const locator = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name, prefix, text, suffix string
		refit                      bool
	}{
		{"raw-crlf", "", strings.Repeat("a", maxReadBytes-1) + "\r\n" + strings.Repeat("🦆界", 16000) + "\nend", "", false},
		{"raw-lines", "outside\n", strings.Repeat("行\r\n", 2001), "outside\n", false},
		{"refit-long", "outside\r\n", strings.Repeat("\"汉🦆\\<", 5700) + "\r\nnext\n", "outside", true},
		{"refit-lines", "", strings.Repeat("first 界\r\nsecond 🦆\n", 520) + "last", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.prefix + tc.text + tc.suffix)
			args := map[string]any{"path": "sample"}
			if tc.prefix != "" {
				args["start"], args["end"] = 2, 1+strings.Count(tc.text, "\n")
			}
			var joined strings.Builder
			pages, shortened := 0, 0
			for {
				pages++
				if pages > 500 {
					t.Fatal("cursor loop")
				}
				call := ToolCall{Tool: ref, Args: raw(args)}
				body, err := RenderFileRead(call, data)
				if err != nil {
					t.Fatal(pages, err)
				}
				var original fileReadPage
				if json.Unmarshal(body, &original) != nil || original.Version != revision(data) || len(original.Content) > maxReadBytes {
					t.Fatal("invalid raw page", pages)
				}
				if tc.refit {
					first := PreviewToolOutputs([]ToolOutput{{CallID: "r", Data: body}}, 32768, func(int) string { return locator })
					if len(first) != 1 || outputCost(first[0].Data) > 3276 {
						t.Fatal("initial preview over budget", pages)
					}
					var fields map[string]json.RawMessage
					if json.Unmarshal(first[0].Data, &fields) != nil {
						t.Fatal("invalid preview")
					}
					delete(fields, "version")
					visible := string(raw(fields))
					request := Request{Messages: []Message{
						{Role: "user"},
						{Role: "assistant", Parts: []Part{{Kind: "tool_call", CallID: "r", Tool: ref, Text: string(call.Args)}}},
						{Role: "tool", Text: visible, Parts: []Part{{Kind: "tool_result", CallID: "r", Tool: ref, Text: visible}}},
					}}
					const window, room = 4096, 360
					padding := window - ContextReserve(nil, window) - (EstimateContextTokens(request) - textTokens(visible)) - room
					request.Messages[0].Text = strings.Repeat("界", padding)
					budget, err := FitContext(&request, nil, window, nil, nil)
					if err != nil || budget.Tokens > budget.Hard || textTokens(request.Messages[2].Text) > room {
						t.Fatalf("refit failed: %v, %+v", err, budget)
					}
					if len(request.Messages[2].Text) < len(visible) {
						shortened++
					}
					// Reproject the already clipped history at another dispatch window.
					view, err := request.WithToolPreviews(2900)
					if err != nil {
						t.Fatal(err)
					}
					body = []byte(view.Messages[2].Parts[0].Text)
					if string(body) != view.Messages[2].Text || outputCost(body) > 290 || bytes.Contains(body, []byte(`"version"`)) ||
						fields["result_id"] != nil && !bytes.Contains(body, []byte(locator)) {
						t.Fatalf("lost reference, budget or version masking: %.350s", body)
					}
				}
				var p fileReadPage
				if json.Unmarshal(body, &p) != nil || !utf8.Valid(body) || p.Content == "" || p.StartByte != len(tc.prefix)+joined.Len() ||
					p.EndByte != p.StartByte+len(p.Content) || p.TotalBytes != len(data) || p.EndByte > len(data) || len(p.RangeTag) != 16 ||
					!bytes.Equal([]byte(p.Content), data[p.StartByte:p.EndByte]) || p.EndByte < len(data) && data[p.EndByte-1] == '\r' && data[p.EndByte] == '\n' {
					t.Fatalf("non-contiguous page %d: %.320s", pages, body)
				}
				start := 1 + bytes.Count(data[:p.StartByte], []byte("\n"))
				end := 1 + bytes.Count(data[:p.EndByte-1], []byte("\n"))
				partial := p.StartByte > 0 && data[p.StartByte-1] != '\n' || p.EndByte < len(data) && data[p.EndByte-1] != '\n'
				if p.Start != start || p.End != end || p.Partial != partial || p.NextStart > 0 && (p.NextStart != end+1 || !strings.HasSuffix(p.Content, "\n")) {
					t.Fatalf("wrong lines on page %d: %.320s", pages, body)
				}
				joined.WriteString(p.Content)
				if p.Truncated != (joined.Len() < len(tc.text)) || p.Truncated != (p.Next != "") {
					t.Fatalf("wrong completion status on page %d", pages)
				}
				if p.Next == "" {
					break
				}
				args["cursor"] = p.Next
			}
			if joined.String() != tc.text || pages < 2 || tc.refit && shortened == 0 {
				t.Fatalf("pages=%d refitted=%d delivered=%d expected=%d", pages, shortened, joined.Len(), len(tc.text))
			}
			t.Logf("%d pages, %d budget refits, %d bytes identical", pages, shortened, joined.Len())
		})
	}
}

func TestFileReadTinyBudgetAndStaleCursor(t *testing.T) {
	ref := builtinRefForTest(t, "read_file")
	body := []byte(strings.Repeat("界🦆", 9000))
	call := ToolCall{Tool: ref, Args: json.RawMessage(`{"path":"sample"}`)}
	data, err := RenderFileRead(call, body)
	var p fileReadPage
	if err != nil || json.Unmarshal(data, &p) != nil || p.Next == "" {
		t.Fatal(err)
	}
	for _, id := range []string{"", "0123456789abcdef0123456789abcdef"} {
		for _, window := range []int{1, 100, 350, 500} {
			out := PreviewToolOutputs([]ToolOutput{{Data: data}}, window, func(int) string { return id })
			if len(out) == 0 {
				continue
			}
			var v map[string]any
			if json.Unmarshal(out[0].Data, &v) != nil || outputCost(out[0].Data) > window/10 || v["truncated"] != true ||
				v["next"] != nil || v["next_start"] != nil || v["content"] != nil || v["start_byte"] != nil || v["end_byte"] != nil ||
				id != "" && window >= 350 && v["result_id"] != id {
				t.Fatalf("misleading minimum receipt: %s", out[0].Data)
			}
		}
	}
	for _, tc := range []struct {
		path, cursor string
		want         error
	}{
		{"sample", "bogus", ErrInvalid}, {"other", p.Next, ErrConflict}, {"sample", p.Next, ErrConflict},
	} {
		call.Args = raw(map[string]any{"path": tc.path, "cursor": tc.cursor})
		input := body
		if tc.path == "sample" && tc.cursor == p.Next {
			input = append(bytes.Clone(body), '!')
		}
		if _, err := RenderFileRead(call, input); !errors.Is(err, tc.want) {
			t.Fatal(tc, err)
		}
	}
	call.Args = raw(map[string]any{"path": "sample"})
	data, err = RenderFileRead(call, nil)
	var empty fileReadPage
	if err != nil || json.Unmarshal(data, &empty) != nil || empty.Start != 1 || empty.End != 1 || empty.TotalBytes != 0 || empty.Next != "" || empty.Truncated {
		t.Fatal(err, empty)
	}
}
