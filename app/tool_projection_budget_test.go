package app

import (
	"bytes"
	"context"
	"crypto/sha256"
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

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Measure the request received by the model, subtracting only the unchanged
// message, tool name, ID and failure framing for each body.
func projectionBatchCost(messages []core.Message, calls []core.ProposedCall, limit int) (int, error) {
	if len(messages) < len(calls)+1 {
		return 0, errors.New("incomplete exchange")
	}
	batch := messages[len(messages)-len(calls):]
	total := 0
	for i, m := range batch {
		if m.Role != "tool" || len(m.Parts) != 1 || m.Parts[0].Kind != "tool_result" || m.Parts[0].CallID != calls[i].CallID ||
			m.Parts[0].Tool.Name != calls[i].Tool.Name || m.Parts[0].Text != m.Text || !utf8.ValidString(m.Text) || !json.Valid([]byte(m.Text)) {
			return 0, fmt.Errorf("invalid receipt at %d, expected %s", i, calls[i].CallID)
		}
		n := core.EstimateContextTokens(core.Request{Messages: []core.Message{m}})
		m.Parts = slices.Clone(m.Parts)
		m.Text, m.Parts[0].Text = "", ""
		n -= core.EstimateContextTokens(core.Request{Messages: []core.Message{m}})
		if n > 8_000 {
			return 0, fmt.Errorf("body %d costs %d", i, n)
		}
		total += n
	}
	if total > limit {
		return 0, fmt.Errorf("batch costs %d, limit %d", total, limit)
	}
	return total, nil
}

func TestToolProjectionAppRoundTrip(t *testing.T) {
	for _, tc := range []struct{ window, limit int }{{128_000, 12_800}, {1_000_000, 16_000}} {
		t.Run(fmt.Sprint(tc.window), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			root := t.TempDir()
			// The JSON page re-escapes the backslashes. Its requested byte
			// count alone cannot establish that it fits in a model batch.
			content := "开头🦆" + strings.Repeat(`\`, 5500) + strings.Repeat("中🦆", 800) + strings.Repeat(`\`, 2000) + "结尾"
			if err := os.WriteFile(filepath.Join(root, "input"), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			runner, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { runner.Close() })
			fileCall := func(id string) core.ProposedCall { return callForTest(id, "read_file", `{"path":"input"}`) }
			page := func(id, ref string, offset int) core.ProposedCall {
				return callForTest(id, "result_read", string(raw(map[string]any{"result_id": ref, "offset": offset, "limit": 8192})))
			}
			initial := []core.ProposedCall{fileCall("b"), fileCall("a"), page("denied", strings.Repeat("0", 32), 0), fileCall("c")}
			if runner.ToolBatchSize(initial) != 2 || runner.ToolBatchSize(initial[2:]) != 1 {
				t.Fatal("fixture must combine parallel and serial groups")
			}
			var pending []core.ProposedCall
			var ref string
			var received strings.Builder
			var pages, firstCost, shortened int
			model := core.ModelFunc(func(_ context.Context, q core.Request) (core.Reply, error) {
				last := q.Messages[len(q.Messages)-1]
				propose := func(calls ...core.ProposedCall) (core.Reply, error) {
					pending = calls
					return core.Reply{Calls: calls}, nil
				}
				if last.Role == "user" {
					if last.Text == "foreign" {
						return propose(page("foreign", ref, 0))
					}
					return propose(initial...)
				}
				total, err := projectionBatchCost(q.Messages, pending, tc.limit)
				if err != nil {
					return core.Reply{}, err
				}
				batch := q.Messages[len(q.Messages)-len(pending):]
				switch pending[0].CallID {
				case "foreign":
					if !last.Parts[0].Failed || last.Text != `{"error":"denied"}` {
						return core.Reply{}, errors.New("foreign session obtained a receipt")
					}
					return core.Reply{Text: "blocked"}, nil
				case "b":
					firstCost = total
					for i, m := range batch {
						if i == 2 {
							if !m.Parts[0].Failed || m.Text != `{"error":"denied"}` {
								return core.Reply{}, errors.New("missing failure or leaked receipt")
							}
							continue
						}
						var v struct {
							Truncated     bool
							Content, Next string
							ID            string `json:"result_id"`
							Start         int    `json:"start_byte"`
							End           int    `json:"end_byte"`
							Total         int    `json:"total_bytes"`
						}
						if m.Parts[0].Failed || json.Unmarshal([]byte(m.Text), &v) != nil || !v.Truncated || len(v.ID) != 32 ||
							v.Content == "" || v.Next == "" || !strings.HasPrefix(content, v.Content) || v.Start != 0 || v.End != len(v.Content) || v.Total != len(content) {
							return core.Reply{}, fmt.Errorf("missing preview %d: %.160s", i, m.Text)
						}
						if i == 0 {
							ref = v.ID
						}
					}
					return propose(page("p0", ref, 0), fileCall("more-1"), fileCall("more-2"))
				}
				var p struct {
					Bytes, Offset int
					Text          string
					Next          *int `json:"next_offset"`
				}
				if batch[0].Parts[0].Failed || json.Unmarshal([]byte(batch[0].Text), &p) != nil || p.Text == "" || !utf8.ValidString(p.Text) || p.Offset != received.Len() {
					return core.Reply{}, fmt.Errorf("page %d is not contiguous at %d", pages, received.Len())
				}
				pages++
				received.WriteString(p.Text)
				if p.Next == nil {
					if received.Len() != p.Bytes {
						return core.Reply{}, errors.New("premature end of result")
					}
					return core.Reply{Text: "done"}, nil
				}
				if *p.Next != received.Len() || *p.Next >= p.Bytes {
					return core.Reply{}, errors.New("cursor skipped or repeated bytes")
				}
				if len(p.Text) < min(8192, p.Bytes-p.Offset)-utf8.UTFMax {
					shortened++
				}
				return propose(page(fmt.Sprintf("p%d", pages), ref, *p.Next))
			})
			e := mustOpen(t, Config{Root: root, Runner: runner, DataDir: t.TempDir(), Mode: core.ReadOnly, ContextWindow: tc.window,
				Model: model, Toolset: toolset.Only("read_file", "result_read")})
			s := mustCreate(t, e, SessionConfig{Scope: "shared"})
			answer, err := s.Chat(ctx, "read")
			if err != nil || answer.State != "Succeeded" || answer.Text != "done" || pages < 2 || shortened == 0 {
				t.Fatal(err, answer.State, answer.Reason, pages, shortened)
			}
			row, err := read[callRow](ctx, e, "tool_calls", ref)
			var fields map[string]json.RawMessage
			if err != nil || row.ModelCallID != "b" || row.Ordinal != 1 || json.Unmarshal(row.Result.Data, &fields) != nil {
				t.Fatal("missing original read_file receipt", err)
			}
			var version, original string
			if json.Unmarshal(fields["version"], &version) != nil || version != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content))) {
				t.Fatal("stored version does not match the entire input file")
			}
			if json.Unmarshal(fields["content"], &original) != nil || original != content {
				t.Fatal("stored read_file content changed")
			}
			// Compare the full model stream independently of the production projector.
			delete(fields, "version")
			if !bytes.Equal(raw(fields), []byte(received.String())) {
				t.Fatal("model pages differ beyond the version field", len(row.Result.Data), received.Len())
			}
			t.Logf("initial batch %d/%d tokens, %d model pages (%d reduced), %d stored bytes, %d model bytes identical after removing version", firstCost, tc.limit, pages, shortened, len(row.Result.Data), received.Len())
			foreign := mustCreate(t, e, SessionConfig{Scope: "shared"})
			denied, err := foreign.Chat(ctx, "foreign")
			if err != nil || denied.Text != "blocked" {
				t.Fatal("cross-session read", denied.State, denied.Reason, err)
			}
		})
	}
}

func TestToolProjectionAppFileCursor(t *testing.T) {
	root := t.TempDir()
	content := strings.Repeat("汉🦆\\\"", 6400) + "\r\n" + strings.Repeat("second line\r\n", 200) + "last"
	if err := os.WriteFile(filepath.Join(root, "input"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	runner, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runner.Close() })
	const window, output, room = 128000, 8000, 1250
	var received strings.Builder
	var pending core.ProposedCall
	var initial, pages int
	model := dispatchBudgetModel{window: window, output: output, costTestModel: costTestModel{
		estimate: func(_ context.Context, q core.Request) (core.Usage, error) {
			// Put only the first tool reply under pressure. Force a second
			// projection through the production FitContext dispatch path.
			if len(q.Messages) == 3 {
				cost, err := projectionBatchCost(q.Messages, []core.ProposedCall{pending}, 8000)
				if err != nil {
					return core.Usage{}, err
				}
				initial = max(initial, cost)
				return costUsage(int64(window-output-room+cost), 10, 0), nil
			}
			return costUsage(100, 10, 0), nil
		},
		ModelFunc: func(_ context.Context, q core.Request) (core.Reply, error) {
			args := map[string]any{"path": "input"}
			if last := q.Messages[len(q.Messages)-1]; last.Role == "tool" {
				pages++
				limit := 8000
				if pages == 1 {
					limit = room
				}
				if _, err := projectionBatchCost(q.Messages, []core.ProposedCall{pending}, limit); err != nil {
					return core.Reply{}, err
				}
				var p struct {
					Content, Next string
					Truncated     bool
					ID            string `json:"result_id"`
					Start         int    `json:"start_byte"`
					End           int    `json:"end_byte"`
					Total         int    `json:"total_bytes"`
				}
				if last.Parts[0].Failed || json.Unmarshal([]byte(last.Text), &p) != nil || p.Content == "" ||
					p.Start != received.Len() || p.End != p.Start+len(p.Content) || p.Total != len(content) ||
					p.End > len(content) || p.Content != content[p.Start:p.End] || pages == 1 && len(p.ID) != 32 ||
					p.Truncated != (p.End < p.Total) || p.Truncated != (p.Next != "") || pages > 32 {
					return core.Reply{}, fmt.Errorf("bad read page %d at %d: %.240s", pages, received.Len(), last.Text)
				}
				received.WriteString(p.Content)
				if p.Next == "" {
					return core.Reply{Text: "done", Usage: costUsage(100, 1, 0)}, nil
				}
				args["cursor"] = p.Next
			}
			pending = callForTest(fmt.Sprintf("r%d", pages), "read_file", string(raw(args)))
			return core.Reply{Calls: []core.ProposedCall{pending}, Usage: costUsage(100, 1, 0)}, nil
		},
	}}
	e := mustOpen(t, Config{Root: root, Runner: runner, DataDir: t.TempDir(), Mode: core.ReadOnly, ContextWindow: window,
		Model: model, Toolset: toolset.Only("read_file", "result_read")})
	// The usage estimator is active only when the session has a token or cost budget.
	answer, err := mustCreate(t, e, SessionConfig{Budget: Budget{Tokens: 200000}}).Chat(integrationContext(t), "read")
	if err != nil || answer.State != "Succeeded" || answer.Text != "done" || initial <= room || pages < 2 || received.String() != content {
		t.Fatalf("app file refit: %v %s pages=%d initial=%d got=%d want=%d", err, answer.Reason, pages, initial, received.Len(), len(content))
	}
	t.Logf("first page %d -> <=%d tokens, %d pages, %d bytes identical", initial, room, pages, received.Len())
}

func TestToolProjectionAppRejectedBatch(t *testing.T) {
	calls := make([]core.ProposedCall, 128)
	for i := range calls {
		calls[i] = callForTest(fmt.Sprint(i), "grep", `{"path":"invalid"}`)
	}
	model := core.ModelFunc(func(_ context.Context, q core.Request) (core.Reply, error) {
		if q.Messages[len(q.Messages)-1].Role == "user" {
			return core.Reply{Calls: calls}, nil
		}
		total, err := projectionBatchCost(q.Messages, calls, 12_800)
		if err != nil {
			return core.Reply{}, err
		}
		for i, m := range q.Messages[len(q.Messages)-len(calls):] {
			if !m.Parts[0].Failed || !strings.Contains(m.Text, `"error":"invalid_arguments"`) || strings.Contains(m.Text, `"result_id"`) {
				return core.Reply{}, fmt.Errorf("unsafe feedback %d: %.180s", i, m.Text)
			}
		}
		t.Logf("%d argument failures, %d/12800 body tokens", len(calls), total)
		return core.Reply{Text: "rejected"}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: 128_000, Root: t.TempDir(), Toolset: toolset.Only("grep", "result_read")})
	s := mustCreate(t, e, SessionConfig{})
	answer, err := s.Chat(integrationContext(t), "search")
	if err != nil || answer.Text != "rejected" {
		t.Fatal(answer.State, answer.Reason, err)
	}
}
