package app

import (
	"context"
	"errors"
	"strings"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

// EngineOption adapts existing application dependencies to New. Callers own
// injected objects, including Store, and are responsible for closing them.
type EngineOption func(*Config)

// WithMaxDepth sets the maximum number of delegation edges below the main
// task. One is the default. Disable delegation by omitting agent_spawn.
func WithMaxDepth(n int) EngineOption {
	return func(c *Config) { c.MaxDepth = n }
}

// ModelMap binds stable host keys to clients. It avoids persisting client
// configuration, callbacks and credentials. Do not mutate it while in use.
type ModelMap map[string]core.LanguageModel

func (m ModelMap) ResolveModel(ctx context.Context, id string) (core.LanguageModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	model := m[id]
	if model == nil {
		return nil, core.ErrNotFound
	}
	return model, nil
}

// SessionSource adapts the host's existing session settings on first attach.
// The ID is supplied by Engine.Session. ResolveSession must perform any
// application-specific authorization before returning configuration.
type SessionSource interface {
	ResolveSession(context.Context, string) (SessionConfig, error)
}

type SessionSourceFunc func(context.Context, string) (SessionConfig, error)

func (f SessionSourceFunc) ResolveSession(ctx context.Context, id string) (SessionConfig, error) {
	return f(ctx, id)
}

func WithSessionSource(source SessionSource) EngineOption {
	return func(c *Config) { c.SessionSource = source }
}

func WithHistory(h HistoryStore) EngineOption { return func(c *Config) { c.History = h } }

func WithStore(st Store) EngineOption { return func(c *Config) { c.Store = st } }

func WithModels(r ModelResolver) EngineOption { return func(c *Config) { c.Models = r } }

func WithInstructions(p InstructionProvider) EngineOption {
	return func(c *Config) { c.Instructions = p }
}

func WithRunner(r core.Runner) EngineOption { return func(c *Config) { c.Runner = r } }

func WithPolicy(p core.Authorizer) EngineOption { return func(c *Config) { c.Policy = p } }

func WithToolset(set toolset.Set) EngineOption { return func(c *Config) { c.Toolset = set } }

func WithTools(tools *core.ToolRegistry) EngineOption { return func(c *Config) { c.Tools = tools } }

func WithWorkspace(root string, mode core.AccessMode) EngineOption {
	return func(c *Config) { c.Root = root; c.Mode = mode }
}

// HistoryFuncs adapts a host conversation service without making it implement
// the rest of the database. Save receives the two committed turn messages.
type HistoryFuncs struct {
	Load func(ctx context.Context, sessionID string) ([]core.Message, error)
	Save func(ctx context.Context, sessionID string, messages []core.Message) error
}

func (h HistoryFuncs) Messages(ctx context.Context, id string) ([]core.Message, error) {
	if h.Load == nil || h.Save == nil {
		return nil, core.ErrInvalid
	}
	return h.Load(ctx, id)
}

func (h HistoryFuncs) Append(ctx context.Context, id string, messages ...core.Message) error {
	if h.Save == nil {
		return core.ErrInvalid
	}
	return h.Save(ctx, id, messages)
}

// Session attaches an existing application conversation by its stable ID.
// The first call creates runtime metadata only. No history is copied on attach.
func (e *Engine) Session(ctx context.Context, id string) (*Session, error) {
	if strings.TrimSpace(id) == "" {
		return nil, core.ErrInvalid
	}
	s, err := e.Sessions().Get(ctx, id)
	if !errors.Is(err, core.ErrNotFound) {
		return s, err
	}
	cfg := SessionConfig{ID: id}
	if e.cfg.SessionSource != nil {
		cfg, err = e.cfg.SessionSource.ResolveSession(ctx, id)
		if err != nil {
			return nil, err
		}
		if cfg.ID != "" && cfg.ID != id {
			return nil, core.ErrConflict
		}
		cfg.ID = id
	}
	s, err = e.Sessions().Create(ctx, cfg)
	if errors.Is(err, core.ErrConflict) {
		return e.Sessions().Get(ctx, id)
	}
	return s, err
}

// Conversation is the small interface consumers of a managed session can depend on.
type Conversation interface {
	Chat(context.Context, string, ...Option) (RunResult, error)
	Send(context.Context, string, ...Option) (Run, error)
	Messages(context.Context, Page) (PageOf[core.Message], error)
}

var _ Conversation = (*Session)(nil)
