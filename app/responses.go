package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
	"github.com/superquail/quailharness/internal/providerhttp"
)

// responsesModel adapts a gateway's native Responses endpoint.
// Core still validates tool names, versions, arguments and continuation order.
type responsesModel struct {
	cfg          core.ModelConfig
	subscription CredentialProvider
}

func (m *responsesModel) RemoteID() string { return m.cfg.RemoteID }

func (m *responsesModel) ProtocolIdentity() string {
	if m.subscription != nil {
		return digest(raw([]string{ChatGPTSubscription, m.cfg.ProviderID, m.cfg.RemoteID, m.cfg.CredentialRef}))
	}
	return digest(raw([]string{"openai-responses", m.cfg.ProviderID, gatewayBase(m.cfg.Endpoint), m.cfg.RemoteID, m.cfg.APIKey}))
}

func (m *responsesModel) ContextWindow() int { return m.cfg.ContextWindow }

func (m *responsesModel) MaxOutputTokens() int {
	if m == nil {
		return 0
	}
	return m.cfg.MaxOutputTokens
}

func (m *responsesModel) SupportsVision() bool { return m.cfg.Vision }

func (m *responsesModel) SupportsReasoningEffort(level string) bool {
	return m.cfg.SupportsReasoningEffort(level)
}

type responseRequest struct {
	showReasoning   bool
	Reasoning       map[string]string `json:"reasoning,omitempty"`
	Stream          bool              `json:"stream,omitempty"`
	Model           string            `json:"model"`
	MaxOutputTokens int               `json:"max_output_tokens,omitempty"`
	Instructions    string            `json:"instructions,omitempty"`
	Input           []any             `json:"input"`
	Tools           []responseTool    `json:"tools,omitempty"`
	Store           bool              `json:"store"`
}

type responseTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	Tools       []responseTool  `json:"tools,omitempty"`
}

func (m *responsesModel) encode(req core.Request) (responseRequest, error) {
	b := responseRequest{
		showReasoning: req.IncludeReasoningSummary && req.ReasoningEffort != "none",
		Model:         m.cfg.RemoteID, MaxOutputTokens: m.cfg.MaxOutputTokens,
		Instructions: prompt.Result{Instructions: req.Instructions}.Text(),
	}
	if !m.SupportsReasoningEffort(req.ReasoningEffort) {
		return b, fmt.Errorf("%w: reasoning effort", core.ErrUnsupported)
	}
	if len(m.cfg.ReasoningLevels) != 0 || m.cfg.ReasoningSummary {
		b.Reasoning = make(map[string]string)
		if req.ReasoningEffort != "" {
			b.Reasoning["effort"] = req.ReasoningEffort
		}
		if b.showReasoning {
			b.Reasoning["summary"] = "auto"
		}
	}
	for _, tool := range req.Tools {
		b.Tools = append(b.Tools, responseTool{Type: "function", Name: tool.Ref.Name, Description: tool.Description, Parameters: tool.Schema, Strict: new(false)})
	}
	owner := m.ProtocolIdentity()
	for index, msg := range req.Messages {
		switch msg.Role {
		case "tool":
			if len(msg.Parts) != 1 || msg.Parts[0].Kind != "tool_result" || msg.Parts[0].CallID == "" {
				return b, core.ErrInvalid
			}
			part := msg.Parts[0]
			data := part.Text
			if part.Failed {
				data = `{"failed":true,"data":` + data + "}"
			}
			b.Input = append(b.Input, map[string]string{"type": "function_call_output", "call_id": part.CallID, "output": data})
		case "user", "assistant", "developer", "system":
			var parts []map[string]string
			var calls []map[string]string
			textType := "input_text"
			if msg.Role == "assistant" {
				textType = "output_text"
			}
			hasText := false
			for _, part := range msg.Parts {
				switch part.Kind {
				case "text":
					hasText = true
					parts = append(parts, map[string]string{"type": textType, "text": part.Text})
				case "image":
					if !m.cfg.Vision || msg.Role != "user" || !strings.HasPrefix(part.Ref, "data:image/") {
						return b, core.ErrUnsupported
					}
					parts = append(parts, map[string]string{"type": "input_image", "image_url": part.Ref})
				case "tool_call":
					if msg.Role != "assistant" || part.CallID == "" || part.Tool.Name == "" || !json.Valid([]byte(part.Text)) {
						return b, core.ErrInvalid
					}
					calls = append(calls, map[string]string{"type": "function_call", "call_id": part.CallID, "name": part.Tool.Name, "arguments": part.Text})
				default:
					return b, core.ErrUnsupported
				}
			}
			if !hasText && msg.Text != "" {
				parts = append([]map[string]string{{"type": textType, "text": msg.Text}}, parts...)
			}
			if len(parts) > 0 {
				b.Input = append(b.Input, map[string]any{"type": "message", "role": msg.Role, "content": parts})
			}
			opaque := req.ResponseReasoning(owner, index)
			for i := 0; i <= len(calls); i++ {
				for len(opaque) > 0 && opaque[0].BeforeCall == i {
					item := opaque[0]
					opaque = opaque[1:]
					input := map[string]any{"type": "reasoning", "encrypted_content": item.EncryptedContent, "summary": []any{}}
					if item.ID != "" {
						input["id"] = item.ID
					}
					b.Input = append(b.Input, input)
				}
				if i < len(calls) {
					b.Input = append(b.Input, calls[i])
				}
			}
			if len(opaque) != 0 {
				return b, core.ErrInvalid
			}
		default:
			return b, core.ErrInvalid
		}
	}
	return b, nil
}

type responseBody struct {
	streamSummary     string
	ID, Model, Status string
	Error             *struct{}
	Output            []struct {
		Type, Name, Arguments, Status, ID, Namespace string
		EncryptedContent                             string `json:"encrypted_content"`
		CallID                                       string `json:"call_id"`
		Content                                      []struct{ Type, Text string }
		Summary                                      []struct{ Type, Text string }
	}
	Usage struct {
		Input   *int64 `json:"input_tokens"`
		Output  *int64 `json:"output_tokens"`
		Details struct {
			Cached *int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	}
}

func (m *responsesModel) Generate(ctx context.Context, req core.Request) (core.Reply, error) {
	return m.generate(ctx, req, nil)
}

func (m *responsesModel) Stream(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	if emit == nil {
		return core.Reply{}, core.ErrInvalid
	}
	return m.generate(ctx, req, emit)
}

func (m *responsesModel) generate(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	payload, err := m.encode(req)
	if err != nil {
		return core.Reply{}, err
	}
	payload.Stream = emit != nil
	if m.subscription != nil {
		payload.useSubscription()
		if emit == nil {
			emit = func(core.Delta) error { return nil }
		}
	}
	var result responseBody
	err = m.cfg.WithReasoningIdle(ctx, req, payload.Stream, func(ctx context.Context, client *http.Client, progress func()) error {
		return m.send(ctx, client, payload, &result, emit, progress)
	})
	if err != nil {
		return core.Reply{RemoteRequestID: result.ID, ModelID: result.Model}, err
	}
	if result.Error != nil || result.Status != "completed" || len(result.Output) == 0 {
		return core.Reply{}, fmt.Errorf("%w: incomplete gateway response", core.ErrInvalid)
	}
	reply := core.Reply{RemoteRequestID: result.ID, ModelID: result.Model}
	u := result.Usage
	if u.Input != nil && *u.Input < 0 || u.Output != nil && *u.Output < 0 {
		return core.Reply{}, core.ErrInvalid
	}
	if cached := u.Details.Cached; cached != nil {
		if u.Input == nil || *cached < 0 || *cached > *u.Input {
			return core.Reply{}, core.ErrInvalid
		}
		*u.Input -= *cached
		reply.Usage.CacheReadTokens = cached
	}
	reply.Usage.InputTokens = u.Input
	reply.Usage.OutputTokens = u.Output
	var summary strings.Builder
	var opaque []core.ResponseReasoning
	for _, item := range result.Output {
		if item.Status != "" && item.Status != "completed" {
			return core.Reply{}, core.ErrInvalid
		}
		switch item.Type {
		case "message":
			for _, c := range item.Content {
				text := c.Text
				if c.Type == "refusal" {
					return core.Reply{}, core.ErrDenied
				} else if c.Type != "output_text" {
					return core.Reply{}, core.ErrUnsupported
				}
				reply.Parts = append(reply.Parts, core.Part{Kind: "text", Text: text})
				reply.Text += text
			}
		case "function_call":
			if m.subscription != nil && item.Namespace != "" && item.Namespace != subscriptionNamespace {
				return core.Reply{}, core.ErrDenied
			}
			reply.Parts = append(reply.Parts, core.Part{Kind: "tool_call", CallID: item.CallID})
			reply.Calls = append(reply.Calls, core.ProposedCall{CallID: item.CallID, Tool: core.ToolRef{Name: item.Name}, Args: json.RawMessage(item.Arguments)})
		case "reasoning":
			if item.EncryptedContent != "" {
				opaque = append(opaque, core.ResponseReasoning{ID: item.ID, EncryptedContent: item.EncryptedContent, BeforeCall: len(reply.Calls)})
			}
			// Display only public summary text. Opaque continuation fields
			// travel exclusively through the private checkpoint.
			if !payload.showReasoning {
				continue
			}
			for _, part := range item.Summary {
				if part.Type == "summary_text" && part.Text != "" {
					if summary.Len() != 0 {
						summary.WriteString("\n\n")
					}
					summary.WriteString(part.Text)
				}
			}
		default:
			return core.Reply{}, core.ErrUnsupported
		}
	}
	if len(reply.Calls) == 0 && reply.Text == "" {
		return core.Reply{}, core.ErrInvalid
	}
	reply.ReasoningSummary = summary.String()
	if reply.ReasoningSummary == "" {
		reply.ReasoningSummary = result.streamSummary
	}
	return reply.WithResponseReasoning(req, m.ProtocolIdentity(), opaque), nil
}

// responsesErrorLimit bounds how much of a failed response is read for error
// classification. The body is parsed but never attached to an error.
const responsesErrorLimit = 64 << 10

// responsesContextOverflow recognizes an explicit context-window rejection
// from the OpenAI Responses error envelope.
func responsesContextOverflow(status int, body []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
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

// send posts to the gateway's Responses endpoint. It mirrors gatewayJSON but
// inspects non-2xx bodies (bounded) so provider-confirmed context overflow can
// be classified; bodies never appear in errors.
func (m *responsesModel) send(ctx context.Context, client *http.Client, body responseRequest, out *responseBody, emit func(core.Delta) error, progress func()) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return core.ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayBase(m.cfg.Endpoint)+"/responses", bytes.NewReader(payload))
	if err != nil {
		return core.ErrInvalid
	}
	key := m.cfg.APIKey
	if m.subscription != nil {
		key, err = m.subscription.Credential(ctx, m.cfg.CredentialRef)
		if err != nil {
			return err
		}
		if strings.TrimSpace(key) == "" {
			return core.ErrDenied
		}
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	if emit != nil {
		req.Header.Set("Accept", "text/event-stream")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, providerhttp.ErrProxy) {
			return providerhttp.ErrProxy
		}
		var timeout interface{ Timeout() bool }
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
			return context.DeadlineExceeded
		}
		return fmt.Errorf("gateway transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, responsesErrorLimit))
		if responsesContextOverflow(resp.StatusCode, data) {
			return fmt.Errorf("%w: gateway HTTP %d", core.ErrContextOverflow, resp.StatusCode)
		}
		if m.subscription != nil {
			return subscriptionError(resp.StatusCode, data)
		}
		return fmt.Errorf("gateway HTTP %d", resp.StatusCode)
	}
	if emit != nil {
		if progress == nil {
			progress = func() {}
		}
		var summary strings.Builder
		var lastOutput, lastPart, partStart int
		return core.ReadModelStream(resp.Body, func(data []byte) (bool, error) {
			var frame struct {
				Type         string
				Delta        json.RawMessage
				Index        int `json:"output_index"`
				SummaryIndex int `json:"summary_index"`
				Text         string
				Response     responseBody
			}
			if json.Unmarshal(data, &frame) != nil {
				return false, core.ErrInvalid
			}
			switch frame.Type {
			case "response.created":
				out.ID, out.Model = frame.Response.ID, frame.Response.Model
			case "response.reasoning_text.delta", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done":
				if !body.showReasoning || frame.Type == "response.reasoning_text.delta" {
					// Nonempty JSON strings signal activity even when reasoning is hidden.
					// Do not decode private text into the preview or final reply.
					if len(frame.Delta) > 2 && frame.Delta[0] == '"' || frame.Text != "" {
						progress()
					}
					return false, nil
				}
				text := frame.Text
				changed := lastOutput != frame.Index || lastPart != frame.SummaryIndex
				if frame.Type == "response.reasoning_summary_text.delta" {
					if json.Unmarshal(frame.Delta, &text) != nil {
						return false, core.ErrInvalid
					}
				} else if !changed && summary.Len() > 0 {
					// A done event contains the whole part. Fill only any
					// missing suffix and never emit a duplicate preview.
					prev := summary.String()[partStart:]
					if !strings.HasPrefix(text, prev) {
						return false, nil
					}
					text = text[len(prev):]
				}
				if text == "" {
					return false, nil
				}
				progress()
				if summary.Len() != 0 && changed {
					partStart = summary.Len() + 2
					text = "\n\n" + text
				}
				lastOutput, lastPart = frame.Index, frame.SummaryIndex
				summary.WriteString(text)
				return false, emit(core.Delta{Kind: "reasoning_summary", Index: frame.Index, Text: text})
			case "response.output_text.delta", "response.function_call_arguments.delta":
				d := core.Delta{Kind: "text", Index: frame.Index}
				if json.Unmarshal(frame.Delta, &d.Text) != nil {
					return false, core.ErrInvalid
				}
				if frame.Type == "response.function_call_arguments.delta" {
					d.Kind = "tool_args"
				}
				if d.Text != "" {
					progress()
				}
				return false, emit(d)
			case "response.completed":
				if out.ID != "" && out.ID != frame.Response.ID {
					return false, core.ErrInvalid
				}
				*out = frame.Response
				out.streamSummary = summary.String()
				return true, nil
			case "error", "response.failed", "response.incomplete", "response.cancelled":
				if m.subscription != nil {
					return false, subscriptionError(resp.StatusCode, data)
				}
				return false, fmt.Errorf("%w: incomplete gateway stream", core.ErrInvalid)
			}
			return false, nil
		}, func(data []byte) error {
			if m.subscription != nil {
				return subscriptionError(resp.StatusCode, data)
			}
			if json.Unmarshal(data, out) != nil {
				return core.ErrInvalid
			}
			return nil
		})
	}
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return core.ErrLimit
	}
	if json.Unmarshal(data, out) != nil {
		return fmt.Errorf("%w: invalid gateway response", core.ErrInvalid)
	}
	return nil
}
