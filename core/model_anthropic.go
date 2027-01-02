package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core/prompt"
)

// The wire name is stable across turns, including when the current catalog
// no longer contains a historical tool. Only currently offered names may
// be decoded into new calls.
var messagesName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func messagesToolName(name string) string {
	if messagesName.MatchString(name) && !strings.HasPrefix(name, "quail_tool_") {
		return name
	}
	return "quail_tool_" + digest([]byte(name))[:48]
}

type messagesTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Schema      json.RawMessage `json:"input_schema"`
}

type messagesBlock struct {
	Thinking  *string           `json:"thinking,omitempty"`
	Signature string            `json:"signature,omitempty"`
	Data      string            `json:"data,omitempty"`
	Type      string            `json:"type"`
	Text      string            `json:"text,omitempty"`
	Source    map[string]string `json:"source,omitempty"`
	ID        string            `json:"id,omitempty"`
	Name      string            `json:"name,omitempty"`
	Input     json.RawMessage   `json:"input,omitempty"`
	ToolUseID string            `json:"tool_use_id,omitempty"`
	Content   string            `json:"content,omitempty"`
	IsError   bool              `json:"is_error,omitempty"`
}

type thinkingBlock struct {
	Index                       int
	Type, Text, Signature, Data string
}

type messagesTurn struct {
	index   int
	Role    string          `json:"role"`
	Content []messagesBlock `json:"content"`
}

type messagesInput struct {
	CacheControl map[string]string `json:"cache_control,omitempty"`
	OutputConfig map[string]string `json:"output_config,omitempty"`
	Thinking     map[string]any    `json:"thinking,omitempty"`
	Model        string            `json:"model"`
	MaxTokens    int               `json:"max_tokens"`
	System       string            `json:"system,omitempty"`
	Messages     []messagesTurn    `json:"messages"`
	Tools        []messagesTool    `json:"tools,omitempty"`
	Stream       bool              `json:"stream"`
}

func messagesImage(ref string) (map[string]string, error) {
	if u, err := url.Parse(ref); err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil {
		return map[string]string{"type": "url", "url": ref}, nil
	}
	mime, data, ok := strings.Cut(ref, ";base64,")
	if !ok || data == "" || !strings.HasPrefix(mime, "data:") {
		return nil, ErrUnsupported
	}
	mime = strings.TrimPrefix(mime, "data:")
	switch mime {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		return nil, ErrUnsupported
	}
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return nil, ErrInvalid
	}
	return map[string]string{"type": "base64", "media_type": mime, "data": data}, nil
}

// Match only the synthetic, text-only assistant turn made by Compaction.view.
// A normal reply that quotes the handoff label is not a history boundary.
func isMessagesHandoff(msg Message) bool {
	summary, ok := strings.CutPrefix(msg.Text, summaryLabel)
	return ok && strings.TrimSpace(summary) != "" && msg.Role == "assistant" &&
		msg.ID == "" && msg.RunID == "" && msg.Seq == 0 && msg.ForkPoint == (ForkPoint{}) && msg.replay == nil &&
		len(msg.Parts) == 1 && msg.Parts[0] == (Part{Kind: "text", Text: msg.Text})
}

func (m *Model) prepareMessages(req Request, stream bool) (*messagesInput, map[string]string, error) {
	body := messagesInput{Model: m.cfg.RemoteID, MaxTokens: m.cfg.MaxOutputTokens, Stream: stream, System: prompt.Result{Instructions: req.Instructions}.Text()}
	if m.cfg.Protocol == "anthropic" {
		body.CacheControl = map[string]string{"type": "ephemeral"}
		if req.ReasoningEffort == "none" {
			body.Thinking = map[string]any{"type": "disabled"}
		} else if req.ReasoningEffort != "" {
			body.OutputConfig = map[string]string{"effort": req.ReasoningEffort}
		}
		if m.requestReasoning(req) {
			// Older Claude versions require a fixed budget below max_tokens.
			// Other Messages-compatible services may not accept Claude options.
			name := strings.ToLower(m.cfg.RemoteID)
			switch {
			case legacyClaudeThinking.MatchString(name):
				if body.MaxTokens > 1024 {
					body.Thinking = map[string]any{"type": "enabled", "budget_tokens": max(1024, body.MaxTokens/2)}
				}
			case strings.Contains(name, "claude-") || len(m.cfg.ReasoningLevels) > 0:
				body.Thinking = map[string]any{"type": "adaptive", "display": "summarized"}
			}
		}
	}
	names := make(map[string]string, len(req.Tools))
	for _, d := range req.Tools {
		if err := requireObjectSchema(d.Schema); err != nil {
			return nil, nil, err
		}
		name := messagesToolName(d.Ref.Name)
		if names[name] != "" {
			return nil, nil, fmt.Errorf("%w: conflicting tool names", ErrInvalid)
		}
		names[name] = d.Ref.Name
		body.Tools = append(body.Tools, messagesTool{Name: name, Description: d.Description, Schema: d.Schema})
	}
	var pending []string
	for index, msg := range req.Messages {
		// Consecutive tool results become the first blocks of one user turn.
		// Require every declared tool result in order, even for manual requests.
		if msg.Role == "tool" {
			if len(msg.Parts) != 1 || msg.Parts[0].Kind != "tool_result" || len(pending) == 0 || msg.Parts[0].CallID != pending[0] {
				return nil, nil, fmt.Errorf("%w: unmatched tool result", ErrInvalid)
			}
			p := msg.Parts[0]
			pending = pending[1:]
			if body.Messages[len(body.Messages)-1].Role != "user" {
				body.Messages = append(body.Messages, messagesTurn{Role: "user"})
			}
			current := &body.Messages[len(body.Messages)-1]
			current.Content = append(current.Content, messagesBlock{Type: "tool_result", ToolUseID: p.CallID, Content: p.Text, IsError: p.Failed})
			continue
		}
		if len(pending) > 0 {
			return nil, nil, fmt.Errorf("%w: missing tool result", ErrInvalid)
		}
		if msg.Role == "system" && len(body.Messages) == 0 && len(msg.Parts) == 0 {
			if body.System != "" {
				body.System += "\n\n"
			}
			body.System += msg.Text
			continue
		}
		if msg.Role != "user" && msg.Role != "assistant" {
			return nil, nil, fmt.Errorf("%w: unsupported message role", ErrUnsupported)
		}
		if len(body.Messages) == 0 && isMessagesHandoff(msg) && index+1 < len(req.Messages) && req.Messages[index+1].Role == "user" {
			// These protocols start with a user turn. Pad only the wire history
			// so the handoff stays assistant-authored and signed indices stay intact.
			body.Messages = append(body.Messages, messagesTurn{
				Role: "user", index: -1, Content: []messagesBlock{{Type: "text", Text: "[Earlier messages omitted.]"}},
			})
		}
		turn := messagesTurn{Role: msg.Role, index: index}
		hasText := false
		for _, p := range msg.Parts {
			switch p.Kind {
			case "text":
				if p.Text != "" {
					hasText = true
					turn.Content = append(turn.Content, messagesBlock{Type: "text", Text: p.Text})
				}
			case "image":
				if !m.SupportsVision() || msg.Role != "user" {
					return nil, nil, ErrUnsupported
				}
				source, err := messagesImage(p.Ref)
				if err != nil {
					return nil, nil, err
				}
				turn.Content = append(turn.Content, messagesBlock{Type: "image", Source: source})
			case "tool_call":
				args := bytes.TrimSpace([]byte(p.Text))
				if msg.Role != "assistant" || p.CallID == "" || p.Tool.Name == "" || len(args) == 0 || args[0] != '{' || !json.Valid(args) {
					return nil, nil, fmt.Errorf("%w: invalid historical tool call", ErrInvalid)
				}
				pending = append(pending, p.CallID)
				turn.Content = append(turn.Content, messagesBlock{Type: "tool_use", ID: p.CallID, Name: messagesToolName(p.Tool.Name), Input: args})
			default:
				return nil, nil, fmt.Errorf("%w: unsupported message part", ErrUnsupported)
			}
		}
		if !hasText && msg.Text != "" {
			turn.Content = append([]messagesBlock{{Type: "text", Text: msg.Text}}, turn.Content...)
		}
		for _, saved := range req.savedTurn(index).Blocks {
			if saved.Index < 0 || saved.Index > len(turn.Content) {
				return nil, nil, ErrDenied
			}
			b := messagesBlock{Type: saved.Type}
			switch b.Type {
			case "thinking":
				b.Thinking, b.Signature = &saved.Text, saved.Signature
			case "redacted_thinking":
				b.Data = saved.Data
			default:
				return nil, nil, ErrDenied
			}
			turn.Content = slices.Insert(turn.Content, saved.Index, b)
		}
		if len(turn.Content) == 0 {
			return nil, nil, fmt.Errorf("%w: empty message", ErrInvalid)
		}
		body.Messages = append(body.Messages, turn)
	}
	if len(pending) > 0 || len(body.Messages) == 0 || body.Messages[0].Role != "user" {
		return nil, nil, fmt.Errorf("%w: incomplete message history", ErrInvalid)
	}
	return &body, names, nil
}

func (m *Model) messages(ctx context.Context, req Request, emit func(Delta) error) (Reply, error) {
	prepared, names, err := m.prepareMessages(req, emit != nil)
	if err != nil {
		return Reply{}, err
	}
	payload, err := json.Marshal(prepared)
	if err != nil {
		return Reply{}, err
	}
	state := messagesState{names: names, emit: emit, reply: Reply{ModelID: m.cfg.RemoteID, Usage: Usage{Calls: 1, UnknownCount: 1}}}
	state.reasoning.show, state.reasoning.progress = req.showReasoning(), m.progress
	onHeader := func(h http.Header) { state.reply.RemoteRequestID = h.Get("request-id") }
	mode := wireJSON
	receive := func(data []byte) (bool, error) {
		var result messagesResponse
		if json.Unmarshal(data, &result) != nil {
			return false, fmt.Errorf("%w: malformed messages response", ErrInvalid)
		}
		if err := state.start(result); err != nil {
			return false, err
		}
		state.reply.StopReason = result.StopReason
		for i, b := range result.Content {
			if err := state.open(i, b); err != nil {
				return false, err
			}
			state.blocks[i].closed = true
		}
		return true, nil
	}
	whole := receive
	if emit != nil {
		mode = wireSSE
		receive = func(data []byte) (bool, error) { return state.event(string(data)) }
	}
	if err := m.exchange(ctx, m.cfg.Endpoint, payload, mode, onHeader, receive, func(data []byte) error {
		state.emit = nil
		_, err := whole(data)
		return err
	}); err != nil {
		return state.reply, err
	}
	reply, err := state.finish()
	if err == nil && len(reply.Calls) != 0 && len(state.thinking) != 0 {
		m.saveTurn(req, &reply, signedTurn{Blocks: state.thinking})
	}
	return reply, err
}

var legacyClaudeThinking = regexp.MustCompile(`claude-(3[.-]7|(?:opus|sonnet|haiku)-4(?:$|[.-](?:[015]|20[0-9]{6})(?:$|-)))`)

// anthropicContextOverflow matches Anthropic's explicit prompt-length
// rejection. The error type and wording are both part of the provider's
// documented invalid_request_error envelope.
func anthropicContextOverflow(body []byte) bool {
	var envelope struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Error.Type != "invalid_request_error" {
		return false
	}
	return strings.Contains(strings.ToLower(envelope.Error.Message), "prompt is too long")
}

type messagesUsage struct {
	Input  *int64 `json:"input_tokens"`
	Output *int64 `json:"output_tokens"`
	Read   *int64 `json:"cache_read_input_tokens"`
	Write  *int64 `json:"cache_creation_input_tokens"`
}

type messagesResponse struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Model      string          `json:"model"`
	Role       string          `json:"role"`
	StopReason string          `json:"stop_reason"`
	Content    []messagesBlock `json:"content"`
	Usage      messagesUsage   `json:"usage"`
}

type messagesEvent struct {
	Type       string            `json:"type"`
	Message    *messagesResponse `json:"message"`
	Index      *int              `json:"index"`
	Block      *messagesBlock    `json:"content_block"`
	Incomplete bool              `json:"incomplete"`
	Delta      struct {
		Thinking   string `json:"thinking"`
		Signature  string `json:"signature"`
		Type       string `json:"type"`
		Text       string `json:"text"`
		JSON       string `json:"partial_json"`
		StopReason string `json:"stop_reason"`
	} `json:"delta"`
	Usage messagesUsage `json:"usage"`
}

type messagesPart struct {
	block  messagesBlock
	delta  []byte
	closed bool
}

type messagesState struct {
	reasoning reasoningBuffer
	thinking  []thinkingBlock
	reply     Reply
	names     map[string]string
	emit      func(Delta) error
	started   bool
	blocks    []messagesPart
}

// message_delta reports cumulative quantities. Never add the initial prefix
// twice, or erase it when a later event contains only the output count.
func (s *messagesState) usage(next messagesUsage) error {
	u := &s.reply.Usage
	pairs := []struct {
		dst **int64
		src *int64
	}{
		{&u.InputTokens, next.Input}, {&u.OutputTokens, next.Output},
		{&u.CacheReadTokens, next.Read}, {&u.CacheWriteTokens, next.Write},
	}
	for _, p := range pairs {
		if p.src != nil {
			if *p.src < 0 || *p.dst != nil && **p.dst > *p.src {
				return fmt.Errorf("%w: nonmonotonic model usage", ErrInvalid)
			}
			*p.dst = p.src
		}
	}
	return nil
}

func (s *messagesState) start(m messagesResponse) error {
	if m.Type == "error" {
		return errors.New("model provider returned an error")
	}
	if s.started || m.Type != "message" || m.Role != "assistant" || m.ID == "" {
		return fmt.Errorf("%w: invalid message start", ErrInvalid)
	}
	s.started = true
	if s.reply.RemoteRequestID == "" {
		s.reply.RemoteRequestID = m.ID
	}
	if m.Model != "" {
		s.reply.ModelID = m.Model
	}
	return s.usage(m.Usage)
}

func (s *messagesState) open(index int, block messagesBlock) error {
	if index < 0 || index != len(s.blocks) {
		return fmt.Errorf("%w: unexpected content block order", ErrInvalid)
	}
	if index >= 512 {
		return ErrLimit
	}
	switch block.Type {
	case "text":
		if s.emit != nil && block.Text != "" {
			if err := s.emit(Delta{Kind: "text", Text: block.Text, Index: index}); err != nil {
				return err
			}
		}
	case "tool_use":
		if block.ID == "" || block.Name == "" {
			return fmt.Errorf("%w: missing tool call metadata", ErrInvalid)
		}
		name, ok := s.names[block.Name]
		if !ok {
			return fmt.Errorf("%w: unavailable tool", ErrDenied)
		}
		block.Name = name
	case "thinking":
		if block.Thinking != nil {
			if err := s.reasoning.add(s.emit, index, *block.Thinking); err != nil {
				return err
			}
		}
	case "redacted_thinking":
		// Opaque provider continuation only.
	default:
		// Never carry unrecognized provider-only data as user-visible text.
		return fmt.Errorf("%w: unsupported content block", ErrUnsupported)
	}
	s.blocks = append(s.blocks, messagesPart{block: block})
	return nil
}

func (s *messagesState) event(data string) (bool, error) {
	var e messagesEvent
	if json.Unmarshal([]byte(data), &e) != nil {
		return false, fmt.Errorf("%w: malformed streaming event", ErrInvalid)
	}
	switch e.Type {
	case "ping":
		return false, nil
	case "error":
		return false, errors.New("model provider returned a streaming error")
	case "message_start":
		if e.Message == nil || len(e.Message.Content) > 0 || e.Message.StopReason != "" {
			return false, ErrInvalid
		}
		return false, s.start(*e.Message)
	}
	if !s.started {
		return false, ErrInvalid
	}
	if e.Type == "message_stop" {
		return true, nil
	}
	if e.Type == "message_delta" {
		if err := s.usage(e.Usage); err != nil {
			return false, err
		}
		if e.Delta.StopReason != "" {
			if s.reply.StopReason != "" {
				return false, ErrInvalid
			}
			s.reply.StopReason = e.Delta.StopReason
		}
		return false, nil
	}
	if s.reply.StopReason != "" || e.Index == nil || *e.Index < 0 {
		return false, ErrInvalid
	}
	i := *e.Index
	if e.Type == "content_block_start" && e.Block != nil {
		return false, s.open(i, *e.Block)
	}
	if i >= len(s.blocks) || s.blocks[i].closed {
		return false, ErrInvalid
	}
	part := &s.blocks[i]
	if e.Type == "content_block_stop" {
		if e.Incomplete {
			return false, io.ErrUnexpectedEOF
		}
		part.closed = true
		return false, nil
	}
	if e.Type != "content_block_delta" {
		return false, ErrUnsupported
	}
	var d Delta
	switch {
	case part.block.Type == "thinking" && e.Delta.Type == "thinking_delta":
		part.delta = append(part.delta, e.Delta.Thinking...)
		return false, s.reasoning.add(s.emit, i, e.Delta.Thinking)
	case part.block.Type == "thinking" && e.Delta.Type == "signature_delta":
		part.block.Signature += e.Delta.Signature
		return false, nil
	case part.block.Type == "thinking" || part.block.Type == "redacted_thinking":
		return false, nil
	case part.block.Type == "text" && e.Delta.Type == "text_delta":
		d = Delta{Kind: "text", Text: e.Delta.Text, Index: i}
	case part.block.Type == "tool_use" && e.Delta.Type == "input_json_delta":
		d = Delta{Kind: "tool_args", Text: e.Delta.JSON, Index: i, CallID: part.block.ID}
	default:
		return false, fmt.Errorf("%w: mismatched content delta", ErrInvalid)
	}
	if d.Text != "" {
		part.delta = append(part.delta, d.Text...)
		return false, s.emit(d)
	}
	return false, nil
}

func (s *messagesState) finish() (Reply, error) {
	r := s.reply
	switch r.StopReason {
	case "end_turn", "stop_sequence":
		r.StopReason = "stop"
	case "tool_use":
		r.StopReason = "tool_calls"
	case "max_tokens", "model_context_window_exceeded":
		return s.reply, fmt.Errorf("%w: model output truncated", ErrLimit)
	case "refusal":
		return s.reply, fmt.Errorf("%w: provider refusal", ErrDenied)
	case "":
		return s.reply, io.ErrUnexpectedEOF
	default:
		return s.reply, fmt.Errorf("%w: unsupported model stop reason", ErrUnsupported)
	}
	s.reasoning.finish(&r)
	for index, part := range s.blocks {
		if !part.closed {
			return s.reply, io.ErrUnexpectedEOF
		}
		block := part.block
		if block.Type == "thinking" || block.Type == "redacted_thinking" {
			saved := thinkingBlock{Index: index, Type: block.Type, Signature: block.Signature, Data: block.Data}
			if block.Thinking != nil {
				saved.Text = *block.Thinking
			}
			saved.Text += string(part.delta)
			s.thinking = append(s.thinking, saved)
			continue
		}
		if block.Type == "text" {
			r.Parts = append(r.Parts, Part{Kind: "text", Text: block.Text + string(part.delta)})
			continue
		}
		if len(r.Calls) >= 128 {
			return s.reply, ErrLimit
		}
		args := block.Input
		if len(part.delta) > 0 {
			if len(args) > 0 && string(bytes.TrimSpace(args)) != "{}" {
				return s.reply, ErrInvalid
			}
			args = part.delta
		}
		r.Calls = append(r.Calls, ProposedCall{CallID: block.ID, Tool: ToolRef{Name: block.Name}, Args: args})
		r.Parts = append(r.Parts, Part{Kind: "tool_call", CallID: block.ID})
	}
	return r, nil
}
