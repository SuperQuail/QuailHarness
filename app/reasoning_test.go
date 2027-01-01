package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestDeepSeekCorrectsGrepArguments(t *testing.T) {
	var rounds, executions atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
				Thought string `json:"reasoning_content"`
				CallID  string `json:"tool_call_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) < 1 {
			t.Error("missing conversation", err)
			http.Error(w, "invalid body", 400)
			return
		}
		n := len(body.Messages)
		last := body.Messages[n-1]
		switch rounds.Add(1) {
		case 1:
			io.WriteString(w, `{"choices":[{"message":{"reasoning_content":"check paste","tool_calls":[{"id":"bad","function":{"name":"grep","arguments":"{\"pattern\":\"onPaste\",\"root\":\"src\"}"}}]},"finish_reason":"tool_calls"}]}`)
		case 2:
			if n < 2 || body.Messages[n-2].Thought != "check paste" || last.Role != "tool" || last.CallID != "bad" ||
				!strings.Contains(string(last.Content), "invalid_arguments") || !strings.Contains(string(last.Content), "path") ||
				!strings.Contains(string(last.Content), "root") || executions.Load() != 0 {
				t.Error("missing validation feedback or lost original tool turn", last.CallID, string(last.Content))
			}
			io.WriteString(w, `{"choices":[{"message":{"reasoning_content":"fix directory","tool_calls":[{"id":"fixed","function":{"name":"grep","arguments":"{\"pattern\":\"onPaste\",\"path\":\"src\"}"}}]},"finish_reason":"tool_calls"}]}`)
		case 3:
			if n < 4 || body.Messages[n-4].Thought != "check paste" || body.Messages[n-2].Thought != "fix directory" ||
				last.CallID != "fixed" || !strings.Contains(string(last.Content), "matches") {
				t.Error("missing corrected result or tool continuation", last.CallID, string(last.Content))
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`)
		default:
			http.Error(w, "unexpected retry", 500)
		}
	}))
	defer srv.Close()
	model, err := core.NewModel(core.ModelConfig{Protocol: "openai", RemoteID: "deepseek", Endpoint: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	runner := core.RunnerFunc(func(_ context.Context, tc core.ToolContext) (json.RawMessage, error) {
		executions.Add(1)
		if tc.Call.Tool.Name != "grep" || !strings.Contains(string(tc.Call.Args), `"path":"src"`) {
			t.Error("unexpected call", tc.Call)
		}
		return json.RawMessage(`{"matches":[]}`), nil
	})
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: model, Runner: runner, Toolset: toolset.Only("grep")})
	s := mustCreate(t, e, SessionConfig{})
	res, err := s.Chat(integrationContext(t), "find onPaste")
	if err != nil || res.State != "Succeeded" || res.Text != "done" || rounds.Load() != 3 || executions.Load() != 1 || res.Usage.Calls != 3 {
		t.Fatal(err, res, rounds.Load(), executions.Load())
	}
	activity, err := s.SessionActivity(t.Context(), []string{res.RunID})
	if err != nil {
		t.Fatal(err)
	}
	var steps []Activity
	for _, a := range activity {
		if a.Kind == "tool" {
			steps = append(steps, a)
		}
	}
	if len(steps) != 2 || steps[0].Name != "grep" || steps[0].Error != "invalid_arguments" ||
		steps[0].ErrorReason != "unknown_field" || steps[0].ErrorField != "root" || len(steps[0].Args) != 0 ||
		steps[1].State != "Succeeded" || steps[0].ID == steps[1].ID {
		t.Fatalf("unexpected proposal and execution history: %+v", steps)
	}
}

func TestDeepSeekToolThinkingSurvivesRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var calls atomic.Int32
	long := strings.Repeat("公开", 3000)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"deepseek","effort":{"supported_levels":["low","high","max"]},"max_output_tokens":2048,"tool_call":true}]}`)
			return
		}
		var body struct {
			Tools    []json.RawMessage
			Messages []struct {
				Role    string
				Thought string `json:"reasoning_content"`
			}
			Effort string `json:"reasoning_effort"`
			Limit  int    `json:"max_tokens"`
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil ||
			len(body.Tools) == 0 || body.Effort != "high" || body.Limit != 2048 {
			t.Errorf("wrong endpoint, parameters or missing tools: %s, %q, %d", r.URL.Path, body.Effort, body.Limit)
			http.Error(w, "invalid body", 400)
			return
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"reasoning_content":"checking"}}]}`+"\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-gate:
			case <-ctx.Done():
				return
			}
			fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"reasoning_content":" tool","tool_calls":[{"id":"e","function":{"name":"echo","arguments":"{\"text\":\"test\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
		case 2, 3:
			want := "checking tool"
			if calls.Load() == 3 {
				want = long
			}
			assistant := 0
			for _, msg := range body.Messages {
				if msg.Role == "assistant" {
					assistant++
					if msg.Thought != want {
						t.Error("wrong or incomplete protocol replay", len(msg.Thought))
					}
				}
			}
			if assistant != 1 {
				t.Error("expected one assistant", assistant)
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"content":"done","reasoning_content":%q},"finish_reason":"stop"}]}`, long)
		default:
			t.Error("model called again")
		}
	}))
	defer srv.Close()
	defer release()
	reg := core.NewToolRegistry()
	if err := reg.Register(echoToolForTest(), echoHandlerForTest); err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: t.TempDir(), HTTPClient: srv.Client(), Tools: reg,
		Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
			return core.Decision{Verdict: "ask"}, nil
		})}
	e := mustOpen(t, cfg)
	p, _ := BuiltinProvider("deepseek")
	p.Endpoint = srv.URL + "/v1"
	if _, err := e.Models().SaveProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	models, err := e.Models().Discover(ctx, p.ID)
	if err != nil || len(models) != 1 {
		t.Fatal(err, models)
	}
	model, err := e.Models().Save(ctx, models[0])
	if err != nil {
		t.Fatal(err)
	}
	s := mustCreate(t, e, SessionConfig{ModelID: model.ID, ReasoningEffort: "high"})
	run, err := s.Send(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	var approval string
	var streamed bool
	stop := fmt.Errorf("approval requested")
	err = e.WatchRun(ctx, run.ID, 0, func(ev Event) error {
		switch ev.Kind {
		case "model.reasoning.preview":
			var data reasoningEvent
			if json.Unmarshal(ev.Data, &data) != nil || (data.Text != "checking" && (!streamed || data.Text != "checking tool")) || data.ReasoningKind != "thinking" || ev.Persistent {
				return fmt.Errorf("unexpected preview %s", ev.Data)
			}
			streamed = true
			release()
		case "tool.pending":
			approval = ev.ApprovalID
			return stop
		case "run.finished":
			return fmt.Errorf("no approval requested")
		}
		return nil
	})
	if err != stop || approval == "" || !streamed {
		t.Fatal(err, streamed)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: approval, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	res, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || res.State != "Succeeded" || res.Text != "done" {
		t.Fatal(err, res)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.SessionActivity(ctx, []string{run.ID})
	if err != nil || len(rows) != 3 || rows[0].Summary != "checking tool" || rows[2].Summary != long || rows[2].ReasoningKind != "thinking" {
		t.Fatal("lost summary or tool history", err, len(rows))
	}
	messages, err := s.Messages(ctx, Page{})
	if err != nil || strings.Contains(string(raw(messages)), "公开") || strings.Contains(string(raw(messages)), "checking") {
		t.Fatal("reasoning in transcript", err)
	}
	if res, err := s.Chat(ctx, "again"); err != nil || res.Text != "done" || calls.Load() != 3 {
		t.Fatal(err, res)
	}
}

// Serve the official preset entirely in memory. No DNS or credential access.
type reasoningTransport struct{ http.Handler }

func (rt reasoningTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, req)
	return w.Result(), nil
}

func TestOpenAIReasoningRoute(t *testing.T) {
	for _, tc := range []struct {
		preset, endpoint         string
		reasoning, wantResponses bool
	}{
		{"openai", "https://api.openai.com/v1", true, true},
		{"openai", "https://api.openai.com/v1", false, false},
		{"openai", "https://api.openai.com.example.org/v1", true, false},
		{"", "https://api.openai.com/v1", true, false},
	} {
		cfg := core.ModelConfig{Protocol: "openai", Endpoint: tc.endpoint, RemoteID: "model", ReasoningSummary: tc.reasoning}
		m, err := NewProviderModel(cfg, tc.preset, "")
		if _, ok := m.(*responsesModel); err != nil || ok != tc.wantResponses {
			t.Fatal(tc, m, err)
		}
	}
	e := mustOpen(t, Config{})
	p, err := e.Models().SaveProvider(t.Context(), Provider{Preset: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := e.Models().Save(t.Context(), core.ModelInfo{ProviderID: p.ID, RemoteID: "model", Capabilities: []string{"reasoning"}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := e.resolveModel(t.Context(), saved.ID)
	if _, ok := m.(*responsesModel); err != nil || !ok {
		t.Fatal(m, err)
	}
}

func TestResponsesDoneAndOpaqueToolReplay(t *testing.T) {
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != "https://api.openai.com/v1/responses" {
			t.Error(r.URL)
		}
		if calls.Add(1) == 1 {
			var in responseRequest
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.Store || !in.Stream || in.Reasoning["summary"] != "auto" || len(in.Tools) != 1 || len(in.Input) != 1 {
				t.Error("unexpected Responses input", in)
			}
			for _, frame := range []string{
				`{"type":"response.reasoning_summary_text.delta","delta":"begin"}`,
				`{"type":"response.reasoning_summary_text.done","text":"begin now"}`,
				`{"type":"response.reasoning_summary_text.done","text":"begin now"}`,
				`{"type":"response.reasoning_summary_text.done","summary_index":1,"text":"next"}`,
				`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs","encrypted_content":"opaque"},{"type":"function_call","name":"echo","arguments":"{}","call_id":"abc"}]}}`,
			} {
				fmt.Fprintf(w, "data: %s\n\n", frame)
			}
			return
		}
		var data struct {
			Input []struct {
				Type, ID  string
				Encrypted string `json:"encrypted_content"`
			}
		}
		b, _ := io.ReadAll(r.Body)
		if json.Unmarshal(b, &data) != nil || len(data.Input) != 4 || data.Input[1].Type != "reasoning" || data.Input[1].ID != "rs" || data.Input[1].Encrypted != "opaque" || data.Input[2].Type != "function_call" || strings.Contains(string(b), "begin now") {
			t.Error("incorrect tool replay", string(b))
		}
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}}`)
	})
	client := &http.Client{Transport: reasoningTransport{handler}}
	resolved, err := NewProviderModel(core.ModelConfig{Protocol: "openai", RemoteID: "demo", Endpoint: "https://api.openai.com/v1", HTTPClient: client, ReasoningSummary: true}, "openai", "")
	if err != nil {
		t.Fatal(err)
	}
	m := resolved.(*responsesModel)
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "hello"}}, Tools: []core.ToolDef{echoToolForTest()}, IncludeReasoningSummary: true}
	var live string
	reply, err := core.Stream(t.Context(), m, req, func(d core.Delta) error { live += d.Text; return nil })
	if err != nil || live != "begin now\n\nnext" || reply.ReasoningSummary != live || strings.Contains(string(raw(reply)), "opaque") {
		t.Fatal(err, reply, live)
	}
	next, err := reply.Continue(core.ToolOutput{CallID: "abc", Data: raw(true)})
	if err != nil || strings.Contains(string(raw(next)), "opaque") {
		t.Fatal(err)
	}
	other := *m
	other.cfg.RemoteID = "other"
	if _, err := core.Generate(t.Context(), &other, next); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	result, err := core.Generate(t.Context(), m, next)
	if err != nil || result.Text != "ok" || calls.Load() != 2 || number(result.Usage.InputTokens) != 6 || number(result.Usage.CacheReadTokens) != 4 || number(result.Usage.OutputTokens) != 3 {
		t.Fatal(err, result)
	}
}

func TestResponsesPublicSummaryAndSessionEffort(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Reasoning map[string]string
			Input     json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.Reasoning["effort"] != "high" || body.Reasoning["summary"] != "auto" ||
			strings.Contains(string(body.Input), "public") || strings.Contains(string(body.Input), "private") {
			t.Errorf("unexpected request: %+v %s", body.Reasoning, body.Input)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(event string) { fmt.Fprintf(w, "data: %s\n\n", event) }
		send(`{"type":"response.reasoning_text.delta","delta":"private"}`)
		send(`{"type":"response.reasoning_summary_text.delta","delta":"public"}`)
		w.(http.Flusher).Flush()
		if requests.Add(1) == 1 {
			select {
			case <-gate:
			case <-ctx.Done():
				return
			}
		}
		send(`{"type":"response.reasoning_summary_text.delta","delta":" summary"}`)
		send(`{"type":"response.output_text.delta","delta":"answer"}`)
		send(`{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","content":[{"type":"reasoning_text","text":"private"}],"summary":[{"type":"summary_text","text":"public summary"},{"type":"reasoning_text","text":"private"}]},{"type":"message","content":[{"type":"output_text","text":"answer"}]}]}}`)
	}))
	defer srv.Close()
	defer release()
	m := &responsesModel{cfg: core.ModelConfig{Protocol: "openai-responses", RemoteID: "test", Endpoint: srv.URL, HTTPClient: srv.Client(), ReasoningLevels: []string{"high"}}}
	cfg := Config{DataDir: t.TempDir(), Model: m, ModelID: "model", Mode: core.ReadOnly}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "project", ReasoningEffort: "high"})
	run, err := s.Send(ctx, "question")
	if err != nil {
		t.Fatal(err)
	}
	var preview, durable bool
	err = e.WatchRun(ctx, run.ID, 0, func(ev Event) error {
		if strings.Contains(string(ev.Data), "private") {
			return fmt.Errorf("private data in %s", ev.Kind)
		}
		switch ev.Kind {
		case "model.reasoning.preview":
			if ev.Persistent || ev.TurnID == "" {
				return fmt.Errorf("invalid preview %+v", ev)
			}
			preview = true
			release()
		case "model.reasoning":
			if !ev.Persistent || string(ev.Data) != `{"text":"public summary"}` || durable {
				return fmt.Errorf("invalid summary %s", ev.Data)
			}
			durable = true
		}
		return nil
	})
	if err != nil || !preview || !durable {
		t.Fatal(err, preview, durable)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil || s.ReasoningEffort != "high" {
		t.Fatal(err, s)
	}
	msgs, err := s.Messages(ctx, Page{})
	if err != nil || len(msgs.Items) != 2 || msgs.Items[1].Text != "answer" || strings.Contains(string(raw(msgs.Items)), "public") {
		t.Fatal(err, msgs)
	}
	durable = false
	err = e.WatchRun(ctx, run.ID, 0, func(ev Event) error {
		if !ev.Persistent {
			return fmt.Errorf("replayed preview")
		}
		if ev.Kind == "model.reasoning" {
			durable = string(ev.Data) == `{"text":"public summary"}`
		}
		return nil
	})
	if err != nil || !durable {
		t.Fatal(err, durable)
	}
	if result, err := s.Chat(ctx, "again"); err != nil || result.Text != "answer" || requests.Load() != 2 {
		t.Fatal(err, result)
	}
}
