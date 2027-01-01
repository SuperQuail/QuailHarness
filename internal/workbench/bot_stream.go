package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
)

type botRouteKey struct{}
type botSelection struct{ pin, effort string }

// BotRoute reads only the host's in-memory settings, without taking modelMu
// or resolving credentials. Bind the exact selection to this generation.
func (b *botChat) BotRoute(ctx context.Context) context.Context {
	route := botSelection{pin: b.fallbackID}
	if store := b.store(); store != nil {
		doc := store.Snapshot().Document
		models := b.catalog(doc.Catalog)
		route.pin = models.selected
		route.effort = models.effort(route.pin, doc.Preferences.ReasoningEffort)
	}
	return context.WithValue(ctx, botRouteKey{}, route)
}

// A stopped turn has exactly one user message, with no assistant placeholder.
type botExchange struct{ input, answer string }

func (e botExchange) matches(messages []core.Message) int {
	n := len(messages)
	if e.answer != "" {
		if n < 2 || messages[n-1].Role != "assistant" || messages[n-1].Text != e.answer {
			return 0
		}
		n--
	}
	if n == 0 || messages[n-1].Role != "user" || messages[n-1].Text != e.input {
		return 0
	}
	return len(messages) - n + 1
}

// Both entry points use the same route and the same matching history suffix.
// Only the model adapter is serialized. Controls never wait on its mutex.
func (b *botChat) prepare(ctx context.Context, req core.Request) (core.LanguageModel, core.Request, error) {
	if len(req.Messages) == 0 {
		return nil, core.Request{}, core.ErrInvalid
	}
	route, ok := ctx.Value(botRouteKey{}).(botSelection)
	if !ok {
		ctx = b.BotRoute(ctx)
		route = ctx.Value(botRouteKey{}).(botSelection)
	}
	pin := route.pin
	req.IncludeReasoningSummary = true
	req.ReasoningEffort = route.effort
	model, historyKey, err := b.botDestination(ctx, pin, &req)
	if err != nil {
		return nil, core.Request{}, err
	}
	if b.pin != historyKey {
		b.pin, b.history, b.candidate = historyKey, nil, botExchange{}
	}
	start := len(req.Messages) - 1
	// A stop can beat a completed model response to the Bot writer. Retain
	// only the part of the candidate confirmed by the committed history.
	if last := b.candidate; last.input != "" {
		if start > 0 && req.Messages[start-1].Role == "user" {
			last.answer = ""
		}
		if last.matches(req.Messages[:start]) > 0 {
			b.history = append(b.history, last)
			b.history = b.history[max(0, len(b.history)-12):]
		}
	}
	b.candidate = botExchange{input: req.Messages[start].Text}
	for i := len(b.history) - 1; i >= 0; i-- {
		n := b.history[i].matches(req.Messages[:start])
		if n == 0 {
			break
		}
		start -= n
	}
	req.Messages = req.Messages[start:]
	return model, req, nil
}

func (b *botChat) remember(data json.RawMessage) {
	var chat struct{ Action, Answer string }
	if json.Unmarshal(data, &chat) == nil && chat.Action == "chat" && strings.TrimSpace(chat.Answer) != "" {
		b.candidate.answer = chat.Answer
	}
}

func (b *botChat) Stream(ctx context.Context, req core.Request, emit func(core.Delta) error) (core.Reply, error) {
	if emit == nil {
		return core.Reply{}, core.ErrInvalid
	}
	b.modelMu.Lock()
	defer b.modelMu.Unlock()
	model, req, err := b.prepare(ctx, req)
	if err != nil {
		return core.Reply{}, err
	}
	reply, err := core.Stream(ctx, model, req, emit)
	if err == nil && ctx.Err() == nil && len(reply.Calls) == 0 {
		b.remember(json.RawMessage(reply.Text))
	}
	return reply, err
}

// Preserve error identity for reason and cancellation checks without exposing
// provider diagnostics or a failed decision document to the client.
type botStreamError struct{ cause error }

func (e botStreamError) Error() string { return "Bot 请求失败" }
func (e botStreamError) Unwrap() error { return e.cause }

func (h *host) botStream(ctx context.Context, q request, emit func(object) error) (object, error) {
	if emit == nil {
		return nil, core.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Literal ownership commands must exclude direct workspace mutations.
	if fields := strings.Fields(q.Text); q.WorkspaceID == "" && len(fields) == 2 && (fields[0] == "接手" || fields[0] == "交还") {
		h.ownership.Lock()
		defer h.ownership.Unlock()
	}
	in := bot.Request{Key: q.Key, Text: q.Text, WorkspaceID: q.WorkspaceID, Mode: h.sessionMode()}
	r, err := h.bot.Interact(ctx, in, func(p bot.Preview) error {
		if p.Version == 1 && p.Text == "" && p.ReasoningSummary == "" && q.Text != "" {
			return nil
		}
		return emit(object{"kind": "bot.preview", "turn": p})
	})
	if errors.Is(err, context.Canceled) && ctx.Err() == nil {
		return nil, emit(object{"kind": "bot.cancelled"})
	}
	if err != nil {
		return nil, botStreamError{err}
	}
	done := object{"kind": "bot.done", "text": r.Text, "items": items(r.Items)}
	if r.ReasoningSummary != "" {
		done["reasoningSummary"] = r.ReasoningSummary
		done["reasoningKind"] = r.ReasoningKind
	}
	if len(r.Delete) > 0 {
		done["deleteIDs"] = h.candidates(ctx, r.Delete)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, emit(done)
}

func (h *host) botControl(ctx context.Context, q request) (object, error) {
	turn, err := h.bot.EditTurn(ctx, bot.Control{Key: q.Key, RunID: q.RunID, Version: q.Version, Action: q.Action, Text: q.Text})
	if err != nil {
		return nil, err
	}
	return object{"turn": turn}, nil
}
