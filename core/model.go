package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core/prompt"
)

// LanguageModel may propose tools but never executes them.
type LanguageModel interface {
	Generate(context.Context, Request) (Reply, error)
}

type StreamingModel interface {
	LanguageModel
	Stream(context.Context, Request, func(Delta) error) (Reply, error)
}

type ModelFunc func(context.Context, Request) (Reply, error)

func (fn ModelFunc) Generate(ctx context.Context, req Request) (Reply, error) {
	if fn == nil {
		return Reply{}, ErrInvalid
	}
	return modelTurn(ctx, req, fn)
}

// Model is a stateless client. Keep the same client for all rounds of a conversation.
type Model struct {
	cfg        ModelConfig
	providerID string
	progress   func() // Set only on the request-local copy.
}

func NewModel(cfg ModelConfig) (*Model, error) {
	cfg.ReasoningLevels = slices.Clone(cfg.ReasoningLevels)
	cfg.Protocol = strings.ToLower(strings.TrimSpace(cfg.Protocol))
	cfg.RemoteID = strings.TrimSpace(cfg.RemoteID)
	if cfg.RemoteID == "" {
		return nil, fmt.Errorf("%w: remote model ID required", ErrInvalid)
	}
	if cfg.MaxOutputTokens < 0 || cfg.ContextWindow < 0 {
		return nil, fmt.Errorf("%w: negative output limit", ErrInvalid)
	}
	cfg.MaxOutputTokens = NormalizeMaxOutputTokens(cfg.ContextWindow, cfg.MaxOutputTokens)
	path := "/chat/completions"
	switch cfg.Protocol {
	case "mock":
		return &Model{cfg: cfg, providerID: cfg.ProviderID}, nil
	case "gemini", "google-gemini":
		cfg.Protocol = "gemini"
		cfg.RemoteID = strings.TrimPrefix(cfg.RemoteID, "models/")
		if cfg.RemoteID == "" || cfg.RemoteID == "." || cfg.RemoteID == ".." || strings.ContainsAny(cfg.RemoteID, "/\\?#:") {
			return nil, fmt.Errorf("%w: invalid Gemini model name", ErrInvalid)
		}
		path = ""
		if cfg.Endpoint == "" {
			cfg.Endpoint = "https://generativelanguage.googleapis.com/v1beta"
		}
	case "ollama":
		path = "/chat"
		if cfg.Endpoint == "" {
			cfg.Endpoint = "http://127.0.0.1:11434/api"
		}
	case "anthropic", "anthropic-messages":
		cfg.Protocol = "anthropic"
		path = "/messages"
		if cfg.Endpoint == "" {
			cfg.Endpoint = "https://api.anthropic.com/v1"
		}
		if cfg.MaxOutputTokens == 0 {
			cfg.MaxOutputTokens = 4096
		}
	case "openai", "openai-chat", "openai-compatible", "openai-chat-completions":
		if cfg.Endpoint == "" {
			if cfg.Protocol != "openai" {
				return nil, fmt.Errorf("%w: provider endpoint required", ErrInvalid)
			}
			cfg.Endpoint = "https://api.openai.com/v1"
		}
	default:
		return nil, fmt.Errorf("%w: model protocol", ErrUnsupported)
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Fragment != "" {
		return nil, fmt.Errorf("%w: provider endpoint", ErrInvalid)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path == "" {
		switch cfg.Protocol {
		case "gemini":
			u.Path = "/v1beta"
		case "ollama":
			u.Path = "/api"
		default:
			u.Path = "/v1"
		}
	}
	if cfg.Protocol == "gemini" {
		u.Path = strings.TrimSuffix(u.Path, "/models")
	}
	if !strings.HasSuffix(u.Path, path) {
		u.Path += path
	}
	cfg.Endpoint = u.String()
	if cfg.CredentialRef != "" && cfg.APIKey == "" {
		return nil, fmt.Errorf("%w: unresolved credential", ErrDenied)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 2 * time.Minute}
		cfg.DefaultHTTPTimeout = true
	}
	return &Model{cfg: cfg, providerID: cfg.ProviderID}, nil
}

func (m *Model) do(request *http.Request) (*http.Response, error) {
	if m.cfg.Protocol == "anthropic" {
		request.Header.Set("anthropic-version", "2023-06-01")
		if m.cfg.APIKey != "" {
			request.Header.Set("x-api-key", m.cfg.APIKey)
		}
	} else if m.cfg.Protocol == "gemini" {
		if m.cfg.APIKey != "" {
			request.Header.Set("x-goog-api-key", m.cfg.APIKey)
		}
	} else if m.cfg.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+m.cfg.APIKey)
	}
	client := *m.cfg.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		if request.Context().Err() != nil {
			return nil, request.Context().Err()
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("model transport: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, providerErrorLimit))
		response.Body.Close()
		if classifyProviderError(m.cfg.Protocol, response.StatusCode, body) {
			return nil, fmt.Errorf("%w: model provider HTTP %d", ErrContextOverflow, response.StatusCode)
		}
		return nil, fmt.Errorf("model provider HTTP %d", response.StatusCode)
	}
	return response, nil
}

// providerErrorLimit bounds how much of a failed response is read for error
// classification. The body is parsed but never attached to an error.
const providerErrorLimit = 64 << 10

// classifyProviderError reports whether a non-2xx provider response explicitly
// states that the request exceeded the model's context window. Only HTTP 400
// with a well-known machine-readable code or provider-specific wording counts;
// ordinary errors and model-output truncation do not.
func classifyProviderError(protocol string, status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	switch protocol {
	case "openai", "openai-chat", "openai-compatible", "openai-chat-completions":
		return openAIContextOverflow(body)
	case "anthropic", "anthropic-messages":
		return anthropicContextOverflow(body)
	case "gemini", "google-gemini":
		return geminiContextOverflow(body)
	case "ollama":
		return ollamaContextOverflow(body)
	}
	return false
}

// openAIContextOverflow recognizes the Chat Completions and Responses error
// envelopes. Some compatible providers emit OpenAI's traditional message
// without the machine-readable code, so that exact wording is accepted too.
func openAIContextOverflow(body []byte) bool {
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	if envelope.Error.Code == "context_length_exceeded" {
		return true
	}
	message := strings.ToLower(envelope.Error.Message)
	return strings.Contains(message, "maximum context length") ||
		strings.Contains(message, "exceeds the context window")
}

func (m *Model) Protocol() string { return m.cfg.Protocol }
func (m *Model) RemoteID() string { return m.cfg.RemoteID }

func (m *Model) SupportsVision() bool { return m != nil && m.cfg.Vision }

func (m *Model) Chat(ctx context.Context, text string) (Reply, error) {
	return m.Generate(ctx, Request{Messages: []Message{{Role: "user", Text: text}}})
}

func (m *Model) Generate(ctx context.Context, req Request) (Reply, error) {
	return m.run(ctx, req, nil)
}

// Stream emits previews only. The returned Reply is authoritative after a
// terminal response; an interrupted stream never yields an executable call.
func (m *Model) Stream(ctx context.Context, req Request, emit func(Delta) error) (Reply, error) {
	if emit == nil {
		return Reply{}, fmt.Errorf("%w: missing stream consumer", ErrInvalid)
	}
	return m.run(ctx, req, emit)
}

func (m *Model) run(ctx context.Context, req Request, emit func(Delta) error) (Reply, error) {
	if m == nil {
		return Reply{}, ErrInvalid
	}
	if !m.SupportsReasoningEffort(req.ReasoningEffort) {
		return Reply{}, fmt.Errorf("%w: reasoning effort", ErrUnsupported)
	}
	if req.protocol != nil && !req.validProtocol(m.ProtocolIdentity()) {
		return Reply{}, fmt.Errorf("%w: incompatible signed continuation", ErrDenied)
	}
	return modelTurn(ctx, req, func(ctx context.Context, input Request) (Reply, error) {
		if m.cfg.Protocol == "mock" {
			return m.mock(input, emit)
		}
		var reply Reply
		err := m.cfg.WithReasoningIdle(ctx, input, emit != nil, func(ctx context.Context, client *http.Client, progress func()) error {
			local := *m
			local.cfg.HTTPClient, local.progress = client, progress
			var err error
			reply, err = local.generate(ctx, input, emit)
			return err
		})
		return reply, err
	})
}

func (m *Model) generate(ctx context.Context, input Request, emit func(Delta) error) (Reply, error) {
	if m.progress != nil && emit != nil {
		preview := emit
		emit = func(d Delta) error {
			// The reasoning buffer counts thinking even when previews are hidden.
			if d.Text != "" && d.Kind != "reasoning_summary" {
				m.progress()
			}
			return preview(d)
		}
	}
	switch m.cfg.Protocol {
	case "anthropic":
		return m.messages(ctx, input, emit)
	case "gemini", "ollama":
		return m.native(ctx, input, emit)
	default:
		return m.complete(ctx, input, emit)
	}
}

// Stream performs one validated turn. Only clients without StreamingModel use
// Generate. A stream error may follow a billable request and must not be retried.
func Stream(ctx context.Context, m LanguageModel, req Request, emit func(Delta) error) (Reply, error) {
	if emit == nil {
		return Reply{}, ErrInvalid
	}
	s, ok := m.(StreamingModel)
	if !ok {
		return Generate(ctx, m, req)
	}
	if client, ok := m.(*Model); ok {
		return client.Stream(ctx, req, emit)
	}
	if !req.acceptsAdapter(m) {
		return Reply{}, fmt.Errorf("%w: incompatible signed continuation", ErrDenied)
	}
	return modelTurn(ctx, req, func(ctx context.Context, input Request) (Reply, error) {
		return s.Stream(ctx, input, emit)
	})
}

// Generate also wraps third-party models, so their replies support Continue.
func Generate(ctx context.Context, m LanguageModel, req Request) (Reply, error) {
	if m == nil {
		return Reply{}, fmt.Errorf("%w: missing model", ErrInvalid)
	}
	if !req.acceptsAdapter(m) {
		return Reply{}, fmt.Errorf("%w: incompatible signed continuation", ErrDenied)
	}
	switch m.(type) {
	case *Model, ModelFunc:
		return m.Generate(ctx, req)
	default:
		return modelTurn(ctx, req, m.Generate)
	}
}

// A continuation owns an immutable conversation snapshot. No client pointers,
// credentials or execution permissions are carried to the next turn.
type continuation struct {
	request   Request
	assistant Message
	calls     []ProposedCall
}

func CloneRequest(r Request) Request {
	r.continuation = nil
	r.protocol = cloneProtocol(r.protocol)
	r.Instructions = slices.Clone(r.Instructions)
	r.Messages = cloneMessages(r.Messages)
	r.Tools = slices.Clone(r.Tools)
	for i := range r.Tools {
		r.Tools[i].Schema = slices.Clone(r.Tools[i].Schema)
	}
	return r
}

func modelTurn(ctx context.Context, req Request, invoke ModelFunc) (Reply, error) {
	if err := ctx.Err(); err != nil {
		return Reply{}, err
	}
	if len(req.Messages) == 0 {
		return Reply{}, fmt.Errorf("%w: missing messages", ErrInvalid)
	}
	defs := make(map[string]ToolRef, len(req.Tools))
	for _, d := range req.Tools {
		if _, ok := defs[d.Ref.Name]; ok || d.Ref.Name == "" {
			return Reply{}, fmt.Errorf("%w: missing or duplicate tool name", ErrInvalid)
		}
		defs[d.Ref.Name] = d.Ref
	}
	start := time.Now()
	reply, err := invoke(ctx, CloneRequest(req))
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return Reply{RemoteRequestID: reply.RemoteRequestID, Usage: reply.Usage, ModelID: reply.ModelID, StopReason: reply.StopReason}, err
	}
	if reply.Usage.Calls == 0 {
		reply.Usage.Calls = 1
	}
	if reply.Usage.ElapsedMillis == 0 {
		reply.Usage.ElapsedMillis = time.Since(start).Milliseconds()
	}
	if reply.Usage.CostMicroUSD == nil && reply.Usage.UnknownCount == 0 {
		reply.Usage.UnknownCount = 1
	}
	if reply.StopReason == "" {
		reply.StopReason = "stop"
		if len(reply.Calls) > 0 {
			reply.StopReason = "tool_calls"
		}
	}
	if (reply.StopReason == "tool_calls") != (len(reply.Calls) > 0) {
		return Reply{RemoteRequestID: reply.RemoteRequestID, Usage: reply.Usage}, fmt.Errorf("%w: inconsistent tool finish", ErrInvalid)
	}
	reply.Parts = slices.Clone(reply.Parts)
	if len(reply.Parts) == 0 && reply.Text != "" {
		reply.Parts = []Part{{Kind: "text", Text: reply.Text}}
	}
	if reply.Text == "" {
		var text strings.Builder
		for _, part := range reply.Parts {
			if part.Kind == "text" {
				text.WriteString(part.Text)
			}
		}
		reply.Text = text.String()
	}
	if len(reply.Calls) == 0 {
		if slices.ContainsFunc(reply.Parts, func(p Part) bool { return p.Kind == "tool_call" }) {
			return Reply{RemoteRequestID: reply.RemoteRequestID, Usage: reply.Usage}, fmt.Errorf("%w: tool part without proposed call", ErrInvalid)
		}
		if reply.replay != nil {
			reply.replay.Digest = replayDigest(Message{Role: "assistant", Text: reply.Text, Parts: reply.Parts})
		}
		reply.continuation = nil
		return reply, nil
	}
	state := &continuation{request: CloneRequest(req)}
	reply.Calls = slices.Clone(reply.Calls)
	seen := make(map[string]bool)
	for i, c := range reply.Calls {
		args := bytes.TrimSpace(c.Args)
		if c.CallID == "" || seen[c.CallID] || len(args) == 0 || args[0] != '{' || !json.Valid(args) {
			return Reply{RemoteRequestID: reply.RemoteRequestID, Usage: reply.Usage}, fmt.Errorf("%w: duplicate ID or malformed tool call", ErrInvalid)
		}
		ref, ok := defs[c.Tool.Name]
		if !ok || (c.Tool.Version != "" && c.Tool.Version != ref.Version) {
			return Reply{RemoteRequestID: reply.RemoteRequestID, Usage: reply.Usage}, fmt.Errorf("%w: unavailable tool or version", ErrDenied)
		}
		seen[c.CallID] = true
		c.Tool = ref
		c.Args = slices.Clone(c.Args)
		reply.Calls[i] = c
		state.calls = append(state.calls, ProposedCall{CallID: c.CallID, Tool: ref})
	}
	// A custom model can supply ordered text/call parts. Fill call metadata
	// from the canonical list and append any calls not already represented.
	next := 0
	for i, part := range reply.Parts {
		if part.Kind != "tool_call" {
			continue
		}
		if next >= len(reply.Calls) || part.CallID != reply.Calls[next].CallID {
			return Reply{RemoteRequestID: reply.RemoteRequestID, Usage: reply.Usage}, fmt.Errorf("%w: tool part order", ErrInvalid)
		}
		reply.Parts[i].Tool = reply.Calls[next].Tool
		reply.Parts[i].Text = string(reply.Calls[next].Args)
		next++
	}
	for _, c := range reply.Calls[next:] {
		reply.Parts = append(reply.Parts, Part{Kind: "tool_call", CallID: c.CallID, Tool: c.Tool, Text: string(c.Args)})
	}
	state.assistant = Message{Role: "assistant", Text: reply.Text, Parts: slices.Clone(reply.Parts)}
	if reply.protocol != nil {
		if len(reply.protocol.Signed) == 0 {
			return Reply{}, ErrDenied
		}
		last := &reply.protocol.Signed[len(reply.protocol.Signed)-1]
		// Only bind a newly issued signature once. Wrapping an existing
		// client may validate its response again, but cannot re-sign edits.
		if last.Digest == "" {
			last.Digest = digest(raw(state.assistant))
		} else if last.Index == len(req.Messages) && last.Digest != digest(raw(state.assistant)) {
			return Reply{Usage: reply.Usage, RemoteRequestID: reply.RemoteRequestID}, ErrDenied
		}
	} else {
		reply.protocol = req.protocol
	}
	state.request.protocol = reply.protocol
	reply.continuation = state
	return reply, nil
}

func (reply Reply) Continue(results ...ToolOutput) (Request, error) {
	state := reply.continuation
	if state == nil || len(results) != len(state.calls) {
		return Request{}, fmt.Errorf("%w: expected one result per proposed call", ErrInvalid)
	}
	byID := make(map[string]ToolOutput, len(results))
	for _, out := range results {
		if _, dup := byID[out.CallID]; dup || out.CallID == "" || !json.Valid(out.Data) {
			return Request{}, fmt.Errorf("%w: invalid tool output", ErrInvalid)
		}
		byID[out.CallID] = out
	}
	req := CloneRequest(state.request)
	assistant := state.assistant
	assistant.Parts = slices.Clone(assistant.Parts)
	req.Messages = append(req.Messages, assistant)
	for _, call := range state.calls {
		out, ok := byID[call.CallID]
		if !ok {
			return Request{}, fmt.Errorf("%w: missing tool result", ErrInvalid)
		}
		part := Part{Kind: "tool_result", Tool: call.Tool, CallID: out.CallID, Text: string(out.Data), Failed: out.Failed}
		req.Messages = append(req.Messages, Message{Role: "tool", Text: part.Text, Parts: []Part{part}})
	}
	return req, nil
}

func (m *Model) mock(req Request, emit func(Delta) error) (Reply, error) {
	if len(req.Instructions) == 1 && req.Instructions[0].ID == "core.compaction" {
		return Reply{Text: "Offline mock handoff", ModelID: m.cfg.RemoteID, Usage: Usage{CostMicroUSD: new(int64)}}, nil
	}
	last := req.Messages[len(req.Messages)-1]
	text := last.Text
	if text == "" {
		for _, p := range last.Parts {
			if p.Kind == "text" {
				text += p.Text
			}
		}
	}
	reply := Reply{ModelID: m.cfg.RemoteID, Usage: Usage{CostMicroUSD: new(int64)}}
	if last.Role == "user" {
		for _, d := range req.Tools {
			if d.Ref.Name == "echo" {
				args, _ := json.Marshal(map[string]string{"text": text})
				reply.Calls = []ProposedCall{{CallID: fmt.Sprintf("echo-%d", len(req.Messages)), Tool: d.Ref, Args: args}}
				if emit != nil {
					if err := emit(Delta{Kind: "tool_args", CallID: reply.Calls[0].CallID, Text: string(args)}); err != nil {
						return Reply{}, err
					}
				}
				return reply, nil
			}
		}
	}
	reply.Text = text
	if emit != nil {
		if err := emit(Delta{Kind: "text", Text: text}); err != nil {
			return Reply{}, err
		}
	}
	return reply, nil
}

// Chat Completions wire types are kept private to the adapter.
type chatFunction struct {
	Name        string          `json:"name"`
	Arguments   string          `json:"arguments,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type chatTool struct {
	Index    int          `json:"index,omitempty"`
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type"`
	Function chatFunction `json:"function"`
}

type chatMessage struct {
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
	Role             string     `json:"role"`
	Content          any        `json:"content,omitempty"`
	Calls            []chatTool `json:"tool_calls,omitempty"`
	CallID           string     `json:"tool_call_id,omitempty"`
}

type chatInput struct {
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
	MaxTokens       int             `json:"max_completion_tokens,omitempty"`
	LegacyMaxTokens int             `json:"max_tokens,omitempty"`
	Model           string          `json:"model"`
	Messages        []chatMessage   `json:"messages"`
	Tools           []chatTool      `json:"tools,omitempty"`
	Stream          bool            `json:"stream"`
	StreamOptions   map[string]bool `json:"stream_options,omitempty"`
}

func (m *Model) encodeChat(req Request, stream bool) ([]byte, error) {
	body := chatInput{Model: m.cfg.RemoteID, Stream: stream, MaxTokens: m.cfg.MaxOutputTokens, ReasoningEffort: req.ReasoningEffort}
	if m.cfg.ChatMaxTokens {
		body.LegacyMaxTokens, body.MaxTokens = body.MaxTokens, 0
	}
	if stream {
		body.StreamOptions = map[string]bool{"include_usage": true}
	}
	if len(req.Instructions) > 0 {
		body.Messages = append(body.Messages, chatMessage{Role: "system", Content: prompt.Result{Instructions: req.Instructions}.Text()})
	}
	owner := m.ProtocolIdentity()
	for index, msg := range req.Messages {
		item := chatMessage{Role: msg.Role}
		if msg.Role == "assistant" {
			item.ReasoningContent = req.savedTurn(index).Thinking
			if p := msg.replay; item.ReasoningContent == nil && len(req.Tools) > 0 && p != nil && p.Owner == owner && p.Digest == replayDigest(msg) {
				item.ReasoningContent = &p.ReasoningContent
			}
		}
		switch msg.Role {
		case "tool":
			if len(msg.Parts) != 1 || msg.Parts[0].Kind != "tool_result" || msg.Parts[0].CallID == "" {
				return nil, fmt.Errorf("%w: invalid tool result", ErrInvalid)
			}
			part := msg.Parts[0]
			item.CallID = part.CallID
			item.Content = part.Text
			if part.Failed {
				item.Content = `{"failed":true,"data":` + part.Text + "}"
			}
		case "system", "assistant", "user", "developer":
			var text strings.Builder
			var parts []map[string]any
			hasImage := false
			for _, p := range msg.Parts {
				switch p.Kind {
				case "text":
					text.WriteString(p.Text)
					parts = append(parts, map[string]any{"type": "text", "text": p.Text})
				case "tool_call":
					if msg.Role != "assistant" || p.CallID == "" || p.Tool.Name == "" || !json.Valid([]byte(p.Text)) {
						return nil, fmt.Errorf("%w: invalid historical tool request", ErrInvalid)
					}
					item.Calls = append(item.Calls, chatTool{ID: p.CallID, Type: "function", Function: chatFunction{Name: p.Tool.Name, Arguments: p.Text}})
				case "image":
					if !m.SupportsVision() || msg.Role != "user" || !(strings.HasPrefix(p.Ref, "https://") || strings.HasPrefix(p.Ref, "data:image/")) {
						return nil, fmt.Errorf("%w: unresolved or unsupported image", ErrUnsupported)
					}
					hasImage = true
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": p.Ref}})
				default:
					return nil, fmt.Errorf("%w: unsupported message part", ErrUnsupported)
				}
			}
			if hasImage {
				if text.Len() == 0 && msg.Text != "" {
					parts = append([]map[string]any{{"type": "text", "text": msg.Text}}, parts...)
				}
				item.Content = parts
			} else if text.Len() > 0 {
				item.Content = text.String()
			} else if msg.Text != "" || len(item.Calls) == 0 {
				item.Content = msg.Text
			}
		default:
			return nil, fmt.Errorf("%w: message role", ErrInvalid)
		}
		body.Messages = append(body.Messages, item)
	}
	for _, d := range req.Tools {
		if err := requireObjectSchema(d.Schema); err != nil {
			return nil, err
		}
		body.Tools = append(body.Tools, chatTool{Type: "function", Function: chatFunction{Name: d.Ref.Name, Description: d.Description, Parameters: d.Schema}})
	}
	return json.Marshal(body)
}

func requireObjectSchema(schema json.RawMessage) error {
	var shape struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(schema, &shape) != nil || shape.Type != "object" {
		return fmt.Errorf("%w: tool parameters must be an object schema", ErrInvalid)
	}
	return nil
}

const chatLimit = 16 << 20

type wireMode int

const (
	wireJSON wireMode = iota
	wireSSE
	wireNDJSON
)

// ReadModelStream accepts SSE or a complete JSON response from a gateway
// ignoring stream=true. Detect the wire format before consuming any events.
func ReadModelStream(body io.Reader, event func([]byte) (bool, error), complete func([]byte) error) error {
	r := &io.LimitedReader{R: body, N: chatLimit + 1}
	br := bufio.NewReader(r)
	var err error
	for {
		first, peekErr := br.Peek(1)
		if peekErr != nil {
			err = peekErr
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			break
		}
		if bytes.ContainsAny(first, " \t\r\n") {
			_, _ = br.Discard(1)
			continue
		}
		if first[0] == '{' {
			var data []byte
			data, err = io.ReadAll(br)
			if err == nil && r.N > 0 {
				err = complete(data)
			}
		} else {
			err = readSSE(br, func(s string) (bool, error) { return event([]byte(s)) })
		}
		break
	}
	if r.N == 0 {
		return ErrLimit
	}
	return err
}

func (m *Model) exchange(ctx context.Context, endpoint string, payload []byte, mode wireMode, onHeader func(http.Header), receive func([]byte) (bool, error), complete func([]byte) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	if mode == wireSSE {
		req.Header.Set("Accept", "text/event-stream")
	}
	resp, err := m.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if onHeader != nil {
		onHeader(resp.Header)
	}
	r := &io.LimitedReader{R: resp.Body, N: chatLimit + 1}
	switch mode {
	case wireJSON:
		var data []byte
		data, err = io.ReadAll(r)
		if err == nil && r.N > 0 {
			_, err = receive(data)
		}
	case wireSSE:
		return ReadModelStream(resp.Body, receive, complete)
	case wireNDJSON:
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 4096), chatLimit+1)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			var done bool
			if done, err = receive(line); err != nil || done {
				break
			}
		}
		if err == nil {
			err = scanner.Err()
		}
	}
	if r.N == 0 {
		return fmt.Errorf("%w: model response too large", ErrLimit)
	}
	return err
}

func (m *Model) complete(ctx context.Context, req Request, emit func(Delta) error) (Reply, error) {
	payload, err := m.encodeChat(req, emit != nil)
	if err != nil {
		return Reply{}, err
	}
	state := chatState{reply: Reply{ModelID: m.cfg.RemoteID, Usage: Usage{Calls: 1, UnknownCount: 1}}, emit: emit}
	state.reasoning = reasoningBuffer{show: req.showReasoning(), kind: "thinking", progress: m.progress}
	mode := wireJSON
	if emit != nil {
		mode = wireSSE
	}
	err = m.exchange(ctx, m.cfg.Endpoint, payload, mode, nil, func(data []byte) (bool, error) {
		if emit != nil && string(bytes.TrimSpace(data)) == "[DONE]" {
			return true, nil
		}
		return false, state.consume(data)
	}, func(data []byte) error {
		state.emit = nil
		return state.consume(data)
	})
	if err != nil {
		return state.reply, err
	}
	if state.reply.StopReason == "" {
		return state.reply, io.ErrUnexpectedEOF
	}
	if state.reply.StopReason == "length" {
		return state.reply, fmt.Errorf("%w: model output truncated", ErrLimit)
	}
	if state.reply.StopReason != "stop" && state.reply.StopReason != "tool_calls" {
		return state.reply, fmt.Errorf("%w: incomplete model response", ErrInvalid)
	}
	state.reply.RemoteRequestID = state.id
	state.reply.Text = state.text.String()
	state.reasoning.finish(&state.reply)
	if state.hasReasoningContent && len(req.Tools) > 0 {
		// DeepSeek requires the original field even for a final response
		// which did not call a tool. Never reconstruct it from the UI.
		content := state.reasoningContent.String()
		if len(state.calls) > 0 {
			m.saveTurn(req, &state.reply, signedTurn{Thinking: &content})
		} else {
			state.reply.replay = &ChatReplay{Owner: m.ProtocolIdentity(), ReasoningContent: content}
		}
	}
	for _, call := range state.calls {
		state.reply.Calls = append(state.reply.Calls, ProposedCall{
			CallID: call.id, Tool: ToolRef{Name: string(call.name)}, Args: call.args,
		})
	}
	return state.reply, nil
}

type chatContent struct {
	ReasoningContent *string         `json:"reasoning_content"`
	Reasoning        json.RawMessage `json:"reasoning"`
	ReasoningDetails json.RawMessage `json:"reasoning_details"`
	Content          string          `json:"content"`
	Refusal          string          `json:"refusal"`
	Calls            []chatTool      `json:"tool_calls"`
}

type chatFrame struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index   int          `json:"index"`
		Finish  string       `json:"finish_reason"`
		Message *chatContent `json:"message"`
		Delta   *chatContent `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		Input   *int64 `json:"prompt_tokens"`
		Output  *int64 `json:"completion_tokens"`
		Details struct {
			Cached *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

// SSE can split even a single argument into thousands of small deltas.
// Buffer per call index so interleaved chunks stay linear in their total size.
type partialChatCall struct {
	id         string
	name, args []byte
}

type chatState struct {
	reasoning           reasoningBuffer
	reasoningContent    strings.Builder
	hasReasoningContent bool
	id                  string
	reply               Reply
	text                strings.Builder
	calls               []partialChatCall
	emit                func(Delta) error
}

// JSON and SSE can carry an error after HTTP success. Store only fixed
// diagnostics, never provider text or a retry signal for a billable stream.
func chatProviderError(raw json.RawMessage) error {
	const generic = "model provider returned an error"
	var fields map[string]json.RawMessage
	if len(raw) > providerErrorLimit || json.Unmarshal(raw, &fields) != nil {
		return errors.New(generic)
	}
	// Prefer specific codes over broader error types.
	for _, field := range []string{"code", "type"} {
		var value string
		if json.Unmarshal(fields[field], &value) != nil {
			continue
		}
		switch value {
		case "rate_limit_exceeded", "rate_limit_error":
			return errors.New(generic + ": rate_limit")
		case "insufficient_quota", "billing_hard_limit_reached":
			return errors.New(generic + ": quota")
		case "invalid_api_key", "authentication_error":
			return errors.New(generic + ": authentication")
		case "permission_denied", "permission_error":
			return errors.New(generic + ": permission")
		case "model_not_found":
			return errors.New(generic + ": model_not_found")
		case "invalid_request_error", "invalid_request":
			return errors.New(generic + ": invalid_request")
		case "context_length_exceeded":
			return errors.New(generic + ": context_length")
		case "overloaded_error", "model_overloaded":
			return errors.New(generic + ": overloaded")
		case "server_error", "internal_server_error", "api_error":
			return errors.New(generic + ": server_error")
		case "request_timeout", "timeout_error":
			return errors.New(generic + ": timeout")
		}
	}
	return errors.New(generic)
}

func (s *chatState) consume(data []byte) error {
	var frame chatFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return fmt.Errorf("%w: malformed model response: %w", ErrInvalid, err)
	}
	if len(frame.Error) != 0 && string(frame.Error) != "null" {
		return chatProviderError(frame.Error)
	}
	if frame.ID != "" {
		if s.id != "" && s.id != frame.ID {
			return fmt.Errorf("%w: response ID changed", ErrInvalid)
		}
		s.id = frame.ID
		s.reply.RemoteRequestID = frame.ID
	}
	if frame.Model != "" {
		s.reply.ModelID = frame.Model
	}
	if frame.Usage != nil {
		if (frame.Usage.Input != nil && *frame.Usage.Input < 0) || (frame.Usage.Output != nil && *frame.Usage.Output < 0) {
			return fmt.Errorf("%w: negative model usage", ErrInvalid)
		}
		if cached := frame.Usage.Details.Cached; cached != nil {
			// Chat Completions includes cached tokens in prompt_tokens.
			if frame.Usage.Input == nil || *cached < 0 || *cached > *frame.Usage.Input {
				return fmt.Errorf("%w: invalid cached token count", ErrInvalid)
			}
			*frame.Usage.Input -= *cached
			s.reply.Usage.CacheReadTokens = cached
		}
		if frame.Usage.Input != nil {
			s.reply.Usage.InputTokens = frame.Usage.Input
		}
		if frame.Usage.Output != nil {
			s.reply.Usage.OutputTokens = frame.Usage.Output
		}
		if len(frame.Choices) == 0 {
			return nil
		}
	}
	if len(frame.Choices) == 0 && s.emit != nil {
		return nil
	}
	if len(frame.Choices) != 1 || frame.Choices[0].Index != 0 {
		return fmt.Errorf("%w: unexpected response choice", ErrInvalid)
	}
	choice := frame.Choices[0]
	msg := choice.Message
	if s.emit != nil {
		msg = choice.Delta
	}
	if s.reply.StopReason != "" {
		if s.emit != nil && choice.Finish == "" && (msg == nil || msg.Content == "" && msg.Refusal == "" && len(msg.Calls) == 0) {
			return nil
		}
		return fmt.Errorf("%w: unexpected response choice", ErrInvalid)
	}
	if msg == nil {
		if s.emit != nil && choice.Finish != "" {
			s.reply.StopReason = choice.Finish
			return nil
		}
		return fmt.Errorf("%w: missing model message", ErrInvalid)
	}
	if msg.Refusal != "" {
		return fmt.Errorf("%w: provider refusal", ErrDenied)
	}
	var thought string
	if msg.ReasoningContent != nil {
		thought = *msg.ReasoningContent
		s.hasReasoningContent = true
		s.reasoningContent.WriteString(thought)
	}
	if thought == "" && len(msg.Reasoning) > 0 && msg.Reasoning[0] == '"' {
		// Gateways may use reasoning for text or an opaque object.
		if json.Unmarshal(msg.Reasoning, &thought) != nil {
			return ErrInvalid
		}
	}
	if thought != "" {
		s.reasoning.kind = "thinking"
	}
	// Some gateways mirror a string field in reasoning_details. Only use
	// typed, visible blocks as a fallback, never an encrypted or signed blob.
	if thought == "" && (s.reasoning.show || s.reasoning.progress != nil) && len(msg.ReasoningDetails) > 0 {
		var blocks []struct{ Type, Text, Summary string }
		if json.Unmarshal(msg.ReasoningDetails, &blocks) == nil {
			var visible strings.Builder
			for _, block := range blocks {
				switch block.Type {
				case "reasoning.summary":
					if s.reasoning.text.Len() == 0 && visible.Len() == 0 {
						s.reasoning.kind = ""
					}
					visible.WriteString(block.Summary)
				case "reasoning.text":
					if block.Text != "" {
						s.reasoning.kind = "thinking"
						visible.WriteString(block.Text)
					}
				}
			}
			thought = visible.String()
		}
	}
	if err := s.reasoning.add(s.emit, 0, thought); err != nil {
		return err
	}
	if msg.Content != "" {
		s.text.WriteString(msg.Content)
		if s.emit != nil {
			if err := s.emit(Delta{Kind: "text", Text: msg.Content}); err != nil {
				return err
			}
		}
	}
	for i, delta := range msg.Calls {
		if s.emit != nil {
			i = delta.Index
		}
		if i < 0 || i >= 128 || (delta.Type != "" && delta.Type != "function") {
			return fmt.Errorf("%w: tool call metadata", ErrInvalid)
		}
		for len(s.calls) <= i {
			s.calls = append(s.calls, partialChatCall{})
		}
		call := &s.calls[i]
		if delta.ID != "" {
			if call.id != "" && call.id != delta.ID {
				return fmt.Errorf("%w: call ID changed", ErrInvalid)
			}
			call.id = delta.ID
		}
		call.name = append(call.name, delta.Function.Name...)
		call.args = append(call.args, delta.Function.Arguments...)
		if s.emit != nil && delta.Function.Arguments != "" {
			if err := s.emit(Delta{Kind: "tool_args", Text: delta.Function.Arguments, CallID: call.id, Index: i}); err != nil {
				return err
			}
		}
	}
	s.reply.StopReason = choice.Finish
	return nil
}

func readSSE(reader io.Reader, receive func(string) (bool, error)) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), chatLimit+1)
	var lines []string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			lines = append(lines, strings.TrimPrefix(line[5:], " "))
		} else if line == "" && len(lines) > 0 {
			event := strings.Join(lines, "\n")
			lines = nil
			if done, err := receive(event); done || err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if len(lines) > 0 {
		if done, err := receive(strings.Join(lines, "\n")); err != nil || done {
			return err
		}
	}
	return io.ErrUnexpectedEOF
}
