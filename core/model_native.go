package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"slices"
	"strings"
)

// Private protocol metadata is persisted only in a pending execution frame.
type ProtocolState struct {
	Owner  string
	Signed []signedTurn
}

type signedTurn struct {
	Index      int
	Digest     string
	Signatures map[int]string      `json:",omitempty"`
	Thoughts   []thoughtPart       `json:",omitempty"`
	Thinking   *string             `json:",omitempty"`
	Blocks     []thinkingBlock     `json:",omitempty"`
	Responses  []ResponseReasoning `json:",omitempty"`
}

// Some Gemini streams attach signatures to thought-only or empty parts.
type thoughtPart struct {
	Index           int
	Text, Signature string
	Thought         bool
}

func (m *Model) ProtocolIdentity() string {
	return digest(raw([]string{m.cfg.Protocol, m.providerID, m.cfg.Endpoint, m.cfg.RemoteID, m.cfg.APIKey}))
}

func (m *Model) native(ctx context.Context, req Request, emit func(Delta) error) (Reply, error) {
	in, names, err := m.prepareMessages(req, emit != nil)
	if err != nil {
		return Reply{}, err
	}
	var body map[string]any
	endpoint := m.cfg.Endpoint
	stream := emit != nil
	if m.cfg.Protocol == "gemini" {
		body, err = geminiBody(req, in, m.requestReasoning(req))
		u, _ := url.Parse(endpoint)
		u.Path += "/models/" + m.cfg.RemoteID
		if stream {
			u.Path += ":streamGenerateContent"
			q := u.Query()
			q.Set("alt", "sse")
			u.RawQuery = q.Encode()
		} else {
			u.Path += ":generateContent"
		}
		endpoint = u.String()
	} else {
		body, err = ollamaBody(req, in)
		if err == nil && req.ReasoningEffort != "" {
			if req.ReasoningEffort == "none" {
				body["think"] = false
			} else {
				body["think"] = req.ReasoningEffort
			}
		}
	}
	if err != nil {
		return Reply{}, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Reply{}, err
	}
	state := nativeState{names: names, emit: emit, reply: Reply{ModelID: m.cfg.RemoteID, Usage: Usage{Calls: 1, UnknownCount: 1}}}
	state.reasoning.show, state.reasoning.progress = req.showReasoning(), m.progress
	consume := state.gemini
	mode := wireJSON
	if m.cfg.Protocol == "ollama" {
		state.reasoning.kind = "thinking"
		consume = state.ollama
		if stream {
			mode = wireNDJSON
		}
	} else if stream {
		mode = wireSSE
	}
	err = m.exchange(ctx, endpoint, payload, mode, nil, func(data []byte) (bool, error) {
		err := consume(data)
		return state.done, err
	}, func(data []byte) error {
		state.emit = nil
		return consume(data)
	})
	if err != nil {
		return state.reply, err
	}
	if !state.done {
		return state.reply, io.ErrUnexpectedEOF
	}
	state.reasoning.finish(&state.reply)
	if len(state.reply.Calls) > 0 {
		state.reply.StopReason = "tool_calls"
		if len(state.signatures) > 0 || len(state.thoughts) > 0 {
			m.saveTurn(req, &state.reply, signedTurn{Signatures: state.signatures, Thoughts: state.thoughts})
		} else if m.cfg.Protocol == "ollama" && state.reasoning.text.Len() > 0 {
			thinking := state.reasoning.text.String()
			m.saveTurn(req, &state.reply, signedTurn{Thinking: &thinking})
		}
	} else {
		state.reply.StopReason = "stop"
	}
	return state.reply, nil
}

const localCallPrefix = "quail-generated-"

func geminiBody(req Request, in *messagesInput, includeThoughts bool) (map[string]any, error) {
	body := map[string]any{}
	if in.System != "" {
		body["systemInstruction"] = map[string]any{"parts": []any{map[string]string{"text": in.System}}}
	}
	config := map[string]any{}
	if in.MaxTokens > 0 {
		config["maxOutputTokens"] = in.MaxTokens
	}
	if req.ReasoningEffort != "" || includeThoughts {
		thinking := map[string]any{}
		if req.ReasoningEffort != "" {
			thinking["thinkingLevel"] = strings.ToUpper(req.ReasoningEffort)
		}
		if includeThoughts {
			thinking["includeThoughts"] = true
		}
		config["thinkingConfig"] = thinking
	}
	if len(config) != 0 {
		body["generationConfig"] = config
	}
	var decls []map[string]any
	for _, tool := range in.Tools {
		decls = append(decls, map[string]any{"name": tool.Name, "description": tool.Description, "parametersJsonSchema": tool.Schema})
	}
	if len(decls) > 0 {
		body["tools"] = []any{map[string]any{"functionDeclarations": decls}}
	}
	names := map[string]string{}
	var contents []map[string]any
	for _, msg := range in.Messages {
		role := msg.Role
		if role == "assistant" {
			role = "model"
		}
		var parts []map[string]any
		turn := req.savedTurn(msg.index)
		for i, b := range msg.Content {
			p := map[string]any{}
			switch b.Type {
			case "text":
				p["text"] = b.Text
			case "image":
				if b.Source["type"] != "base64" {
					return nil, ErrUnsupported
				}
				p["inlineData"] = map[string]string{"mimeType": b.Source["media_type"], "data": b.Source["data"]}
			case "tool_use":
				names[b.ID] = b.Name
				call := map[string]any{"name": b.Name, "args": b.Input}
				if !strings.HasPrefix(b.ID, localCallPrefix) {
					call["id"] = b.ID
				}
				p["functionCall"] = call
			case "tool_result":
				key := "output"
				if b.IsError {
					key = "error"
				}
				if !json.Valid([]byte(b.Content)) {
					return nil, ErrInvalid
				}
				out := map[string]any{"name": names[b.ToolUseID], "response": map[string]any{key: json.RawMessage(b.Content)}}
				if !strings.HasPrefix(b.ToolUseID, localCallPrefix) {
					out["id"] = b.ToolUseID
				}
				p["functionResponse"] = out
			}
			if role == "model" && turn.Signatures[i] != "" {
				p["thoughtSignature"] = turn.Signatures[i]
			}
			parts = append(parts, p)
		}
		if role == "model" {
			for _, thought := range turn.Thoughts {
				if thought.Index < 0 || thought.Index > len(parts) {
					return nil, ErrDenied
				}
				p := map[string]any{"thoughtSignature": thought.Signature}
				if thought.Thought {
					p["thought"] = true
				}
				if thought.Text != "" {
					p["text"] = thought.Text
				}
				parts = slices.Insert(parts, thought.Index, p)
			}
		}
		contents = append(contents, map[string]any{"role": role, "parts": parts})
	}
	body["contents"] = contents
	return body, nil
}

func ollamaBody(req Request, in *messagesInput) (map[string]any, error) {
	body := map[string]any{"model": in.Model, "stream": in.Stream}
	if in.MaxTokens > 0 {
		body["options"] = map[string]int{"num_predict": in.MaxTokens}
	}
	var tools []chatTool
	for _, tool := range in.Tools {
		tools = append(tools, chatTool{Type: "function", Function: chatFunction{Name: tool.Name, Description: tool.Description, Parameters: tool.Schema}})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	var messages []map[string]any
	if in.System != "" {
		messages = append(messages, map[string]any{"role": "system", "content": in.System})
	}
	names := map[string]string{}
	for _, msg := range in.Messages {
		var content strings.Builder
		var images []string
		var calls []map[string]any
		for _, b := range msg.Content {
			switch b.Type {
			case "text":
				content.WriteString(b.Text)
			case "image":
				if b.Source["type"] != "base64" {
					return nil, ErrUnsupported
				}
				images = append(images, b.Source["data"])
			case "tool_use":
				names[b.ID] = b.Name
				calls = append(calls, map[string]any{"function": map[string]any{"name": b.Name, "arguments": b.Input}})
			case "tool_result":
				text := b.Content
				if b.IsError {
					text = string(raw(map[string]string{"error": text}))
				}
				messages = append(messages, map[string]any{"role": "tool", "tool_name": names[b.ToolUseID], "content": text})
			}
		}
		if len(msg.Content) > 0 && msg.Content[0].Type == "tool_result" {
			continue
		}
		item := map[string]any{"role": msg.Role, "content": content.String()}
		if thinking := req.savedTurn(msg.index).Thinking; msg.Role == "assistant" && thinking != nil {
			item["thinking"] = *thinking
		}
		if len(images) > 0 {
			item["images"] = images
		}
		if len(calls) > 0 {
			item["tool_calls"] = calls
		}
		messages = append(messages, item)
	}
	body["messages"] = messages
	return body, nil
}

type nativeState struct {
	reasoning  reasoningBuffer
	thoughts   []thoughtPart
	reply      Reply
	names      map[string]string
	signatures map[int]string
	emit       func(Delta) error
	done       bool
}

func (s *nativeState) text(value string) error {
	if value == "" {
		return nil
	}
	index := len(s.reply.Parts)
	s.reply.Parts = append(s.reply.Parts, Part{Kind: "text", Text: value})
	if s.emit != nil {
		return s.emit(Delta{Kind: "text", Text: value, Index: index})
	}
	return nil
}

func (s *nativeState) call(id, name string, args json.RawMessage) error {
	if len(s.reply.Calls) >= 128 {
		return ErrLimit
	}
	if id == "" {
		id = localCallPrefix + uid()
	} else if strings.HasPrefix(id, localCallPrefix) {
		return ErrInvalid
	}
	original, ok := s.names[name]
	if !ok {
		return fmt.Errorf("%w: unavailable tool", ErrDenied)
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	s.reply.Calls = append(s.reply.Calls, ProposedCall{CallID: id, Tool: ToolRef{Name: original}, Args: args})
	s.reply.Parts = append(s.reply.Parts, Part{Kind: "tool_call", CallID: id})
	if s.emit != nil {
		return s.emit(Delta{Kind: "tool_args", Text: string(args), CallID: id, Index: len(s.reply.Calls) - 1})
	}
	return nil
}

type geminiResponse struct {
	Error    json.RawMessage `json:"error"`
	ID       string          `json:"responseId"`
	Model    string          `json:"modelVersion"`
	Feedback struct {
		Reason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Usage *struct {
		Input    *int64 `json:"promptTokenCount"`
		Output   *int64 `json:"candidatesTokenCount"`
		Read     *int64 `json:"cachedContentTokenCount"`
		Thinking *int64 `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Candidates []struct {
		Index   int    `json:"index"`
		Finish  string `json:"finishReason"`
		Content struct {
			Role  string `json:"role"`
			Parts []struct {
				Text      *string `json:"text"`
				Thought   bool    `json:"thought"`
				Signature string  `json:"thoughtSignature"`
				Call      *struct {
					ID   string          `json:"id"`
					Name string          `json:"name"`
					Args json.RawMessage `json:"args"`
				} `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
}

func (s *nativeState) gemini(data []byte) error {
	var v geminiResponse
	if json.Unmarshal(data, &v) != nil {
		return ErrInvalid
	}
	if len(v.Error) > 0 && string(v.Error) != "null" {
		return errors.New("model provider returned an error")
	}
	if v.ID != "" {
		if s.reply.RemoteRequestID != "" && s.reply.RemoteRequestID != v.ID {
			return ErrInvalid
		}
		s.reply.RemoteRequestID = v.ID
	}
	if v.Model != "" {
		s.reply.ModelID = v.Model
	}
	if u := v.Usage; u != nil {
		out := &s.reply.Usage
		if number(u.Output) < 0 || number(u.Thinking) < 0 || number(u.Output) > math.MaxInt64-number(u.Thinking) || number(u.Read) < 0 || number(u.Input) < 0 {
			return ErrInvalid
		}
		if u.Input != nil {
			if number(u.Read) > *u.Input {
				return ErrInvalid
			}
			n := *u.Input - number(u.Read)
			out.InputTokens = &n
			out.CacheReadTokens = u.Read
		}
		if u.Output != nil {
			n := *u.Output + number(u.Thinking)
			out.OutputTokens = &n
		}
	}
	if v.Feedback.Reason != "" {
		return ErrDenied
	}
	if len(v.Candidates) == 0 && v.Usage != nil {
		return nil
	}
	if len(v.Candidates) != 1 || v.Candidates[0].Index != 0 {
		return ErrInvalid
	}
	c := v.Candidates[0]
	if c.Content.Role != "" && c.Content.Role != "model" {
		return ErrInvalid
	}
	for _, p := range c.Content.Parts {
		if p.Thought || p.Call == nil && p.Signature != "" && (p.Text == nil || *p.Text == "") {
			if p.Call != nil {
				return ErrUnsupported
			}
			var text string
			if p.Text != nil {
				text = *p.Text
			}
			if p.Signature != "" {
				s.thoughts = append(s.thoughts, thoughtPart{Index: len(s.reply.Parts) + len(s.thoughts), Text: text, Signature: p.Signature, Thought: p.Thought})
			}
			if err := s.reasoning.add(s.emit, len(s.reply.Parts), text); err != nil {
				return err
			}
			continue
		}
		index := len(s.reply.Parts)
		switch {
		case p.Text != nil && p.Call == nil:
			if err := s.text(*p.Text); err != nil {
				return err
			}
		case p.Text == nil && p.Call != nil:
			if err := s.call(p.Call.ID, p.Call.Name, p.Call.Args); err != nil {
				return err
			}
		default:
			return ErrUnsupported
		}
		if p.Signature != "" {
			if index == len(s.reply.Parts) {
				return ErrUnsupported
			}
			if s.signatures == nil {
				s.signatures = map[int]string{}
			}
			s.signatures[index] = p.Signature
		}
	}
	s.reply.StopReason = c.Finish
	switch c.Finish {
	case "", "FINISH_REASON_UNSPECIFIED":
		return nil
	case "STOP":
		s.done = true
		return nil
	case "MAX_TOKENS":
		return ErrLimit
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
		return ErrDenied
	default:
		return fmt.Errorf("%w: incomplete model response", ErrInvalid)
	}
}

type ollamaResponse struct {
	Error   string `json:"error"`
	Model   string `json:"model"`
	Done    bool   `json:"done"`
	Reason  string `json:"done_reason"`
	Input   *int64 `json:"prompt_eval_count"`
	Output  *int64 `json:"eval_count"`
	Message struct {
		Role     string `json:"role"`
		Thinking string `json:"thinking"`
		Content  string `json:"content"`
		Calls    []struct {
			ID       string `json:"id"`
			Function struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
}

func (s *nativeState) ollama(data []byte) error {
	var v ollamaResponse
	if json.Unmarshal(data, &v) != nil {
		return ErrInvalid
	}
	if v.Error != "" {
		return errors.New("model provider returned an error")
	}
	if v.Model != "" {
		s.reply.ModelID = v.Model
	}
	if v.Message.Role != "" && v.Message.Role != "assistant" {
		return ErrInvalid
	}
	if number(v.Input) < 0 || number(v.Output) < 0 {
		return ErrInvalid
	}
	if v.Input != nil {
		s.reply.Usage.InputTokens = v.Input
	}
	if v.Output != nil {
		s.reply.Usage.OutputTokens = v.Output
	}
	if err := s.reasoning.add(s.emit, 0, v.Message.Thinking); err != nil {
		return err
	}
	if err := s.text(v.Message.Content); err != nil {
		return err
	}
	for _, c := range v.Message.Calls {
		if err := s.call(c.ID, c.Function.Name, c.Function.Args); err != nil {
			return err
		}
	}
	if v.Done {
		s.reply.StopReason = v.Reason
		switch v.Reason {
		case "stop", "":
			s.done = true
		case "length":
			return ErrLimit
		default:
			return fmt.Errorf("%w: incomplete model response", ErrInvalid)
		}
	}
	return nil
}

// geminiContextOverflow matches Gemini's explicit input-token-limit rejection.
func geminiContextOverflow(body []byte) bool {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	return strings.Contains(strings.ToLower(envelope.Error.Message), "exceeds the maximum number of tokens")
}

// ollamaContextOverflow matches Ollama's explicit context-length rejection.
// Both "the input length exceeds the context length" and the shorter
// "context length exceeded" wording occur across versions.
func ollamaContextOverflow(body []byte) bool {
	var envelope struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return false
	}
	message := strings.ToLower(envelope.Error)
	return strings.Contains(message, "context length exceeded") ||
		strings.Contains(message, "exceeds the context length")
}
