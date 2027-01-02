package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
	"github.com/superquail/quailharness/internal/startuptrace"
)

// Function adapters let applications keep their own configuration types.
type ModelResolverFunc func(context.Context, string) (core.LanguageModel, error)

func (f ModelResolverFunc) ResolveModel(ctx context.Context, id string) (core.LanguageModel, error) {
	return f(ctx, id)
}

type CredentialFunc func(context.Context, string) (string, error)

func (f CredentialFunc) Credential(ctx context.Context, ref string) (string, error) {
	return f(ctx, ref)
}

type InstructionFunc func(context.Context, InstructionInput) ([]prompt.Block, error)

func (f InstructionFunc) Instructions(ctx context.Context, in InstructionInput) ([]prompt.Block, error) {
	return f(ctx, in)
}

// New uses the caller's model, an in-memory store and no tools by default.
// An option can replace one dependency without using an App configuration file.
func New(model core.LanguageModel, opts ...EngineOption) (*Engine, error) {
	if model == nil {
		return nil, core.ErrInvalid
	}
	cfg := Config{Model: model}
	for _, opt := range opts {
		if opt == nil {
			return nil, core.ErrInvalid
		}
		opt(&cfg)
	}
	return Open(context.Background(), cfg)
}

type Engine struct {
	deadlines      sync.Map
	commandEpoch   string
	remote         remoteTarget
	remoteStopping atomic.Bool
	worktrees      WorktreeRunner
	provision      chan struct{}

	cfg      Config
	store    Store
	owned    io.Closer
	owner    *store.Owner
	defs     map[core.ToolRef]core.ToolDef
	handlers map[core.ToolRef]core.Handler
	// Filled before starting workers. An unreadable execution checkpoint
	// never prevents another session from opening in the same store.
	blockedSessions map[string]bool
	displayOnly     sync.Map // session ID -> version of a transcript requiring the display decoder
	workspace       os.FileInfo
	ctx             context.Context
	cancel          context.CancelCauseFunc
	mu              sync.Mutex
	changed         chan struct{}
	previews        map[string]*turnPreview
	workers         map[string]context.CancelFunc
	wg              sync.WaitGroup
	closeOnce       sync.Once
	closeErr        error
}

func Open(ctx context.Context, cfg Config) (*Engine, error) {
	cfg.MCPServers = slices.Clone(cfg.MCPServers)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.Store != nil && cfg.DataDir != "" {
		return nil, fmt.Errorf("%w: use Store or DataDir", core.ErrInvalid)
	}
	if cfg.ContextWindow < 0 || cfg.SQLiteReaders < 0 || (cfg.SQLiteReaders > 0 && cfg.DataDir == "") || cfg.MaxSteps < 0 || cfg.MaxParallel < 0 || cfg.MaxChildren < 0 || cfg.MaxDepth < 0 {
		return nil, core.ErrInvalid
	}
	if cfg.MaxDepth == 0 {
		cfg.MaxDepth = 1
	}
	if cfg.MaxParallel == 0 {
		cfg.MaxParallel = 8
	}
	if cfg.MaxChildren == 0 {
		cfg.MaxChildren = 16
	}
	if cfg.Mode == "" {
		cfg.Mode = core.ReadOnly
	}
	if !core.ValidMode(cfg.Mode) {
		return nil, core.ErrInvalid
	}
	if cfg.ModelID == "" && cfg.Model != nil {
		cfg.ModelID = "host"
	}
	if err := cfg.Toolset.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", core.ErrInvalid, err)
	}
	defs, handlers := cfg.Tools.Snapshot()
	// Check even disabled groups before filtering None or probing a repository.
	for _, def := range defs {
		if reservedTool(def.Ref.Name) {
			return nil, fmt.Errorf("%w: %s is reserved by App", core.ErrConflict, def.Ref.Name)
		}
	}
	if cfg.Toolset.IsSet() && len(cfg.Toolset.Names()) == 0 {
		defs = nil
		handlers = nil
	}
	defer startuptrace.Start("engine_open")()
	e := &Engine{commandEpoch: uid(), cfg: cfg, store: cfg.Store, defs: map[core.ToolRef]core.ToolDef{}, handlers: handlers, changed: make(chan struct{}), workers: make(map[string]context.CancelFunc)}
	e.remote = remoteBinding(cfg)
	if err := e.configureWorktrees(ctx); err != nil {
		return nil, err
	}
	if err := e.configureGit(ctx); err != nil {
		return nil, err
	}
	if cfg.GitTools && (!cfg.Toolset.IsSet() || len(cfg.Toolset.Names()) > 0) {
		defs = append(defs, gitDefinitions()...)
	}
	if cfg.Runner == nil && cfg.Root != "" {
		abs, err := filepath.Abs(cfg.Root)
		if err != nil {
			return nil, err
		}
		root, err := os.OpenRoot(abs)
		if err != nil {
			return nil, err
		}
		e.workspace, err = root.Stat(".")
		root.Close()
		if err != nil {
			return nil, err
		}
		e.cfg.Root = abs
	}
	names := map[string]bool{}
	for _, d := range defs {
		if names[d.Ref.Name] {
			return nil, fmt.Errorf("%w: multiple versions of %s", core.ErrConflict, d.Ref.Name)
		}
		names[d.Ref.Name] = true
		e.defs[d.Ref] = d
	}
	for _, name := range cfg.Toolset.Names() {
		d, ok := BuiltinTool(name)
		if !ok {
			return nil, fmt.Errorf("%w: %s", core.ErrUnsupported, name)
		}
		e.defs[d.Ref] = d
	}
	if e.store == nil {
		if cfg.DataDir == "" {
			e.store = NewMemoryStore()
		} else {
			st, err := openSQLite(ctx, cfg.DataDir, cfg.SQLiteReaders)
			if err != nil {
				return nil, err
			}
			e.store = st
			e.owned, _ = st.(io.Closer)
		}
	}
	e.ctx, e.cancel = context.WithCancelCause(context.Background())
	if st, ok := e.store.(*recordStore); ok && st.db != nil && st.db.Root != nil {
		owner, err := store.NewOwner(st.db.Root)
		if err != nil {
			e.Close()
			return nil, err
		}
		e.owner = owner
	}
	if err := e.registerCatalog(ctx); err != nil {
		e.Close()
		return nil, err
	}
	if err := e.recover(ctx); err != nil {
		e.Close()
		return nil, err
	}
	pending, err := e.Approvals().Pending(ctx, "")
	if err != nil {
		e.Close()
		return nil, err
	}
	for _, a := range pending {
		e.watchApproval(a)
	}
	return e, nil
}

func (e *Engine) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.cancel(context.Canceled)
		e.mu.Unlock()
		e.wg.Wait()
		if e.owner != nil {
			e.closeErr = e.owner.Close()
		}
		if e.owned != nil {
			e.closeErr = errors.Join(e.closeErr, e.owned.Close())
		}
	})
	return e.closeErr
}

func (e *Engine) watch() <-chan struct{} { e.mu.Lock(); defer e.mu.Unlock(); return e.changed }

func (e *Engine) signal() {
	e.mu.Lock()
	close(e.changed)
	e.changed = make(chan struct{})
	e.mu.Unlock()
}

func (e *Engine) update(ctx context.Context, fn func(Transaction) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.store.Update(ctx, fn); err != nil {
		return err
	}
	e.signal()
	return nil
}

func (e *Engine) poll() <-chan time.Time {
	if e.owner != nil {
		return time.After(250 * time.Millisecond)
	}
	return nil
}

func (e *Engine) wait(ctx context.Context, ch <-chan struct{}) error {
	// In-process notifications cannot observe commits by other clients.
	select {
	case <-e.poll():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-e.ctx.Done():
		return context.Cause(e.ctx)
	case <-ch:
		return nil
	}
}

func waitUntil[T any](ctx context.Context, e *Engine, check func() (T, bool, error)) (T, error) {
	for {
		ch := e.watch()
		v, done, err := check()
		if err != nil || done {
			return v, err
		}
		if err = e.wait(ctx, ch); err != nil {
			return v, err
		}
	}
}

func uid() string { var id [16]byte; _, _ = rand.Read(id[:]); return hex.EncodeToString(id[:]) }

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func raw(x any) json.RawMessage { b, _ := json.Marshal(x); return b }

func decode(data []byte, out any) error { return json.Unmarshal(data, out) }

func get[T any](r Reader, b, k string) (T, error) {
	var x T
	if values, handled, err := domainRows[T](r, b, &k); handled {
		if err != nil {
			return x, err
		}
		if len(values) == 0 {
			return x, core.ErrNotFound
		}
		return values[0], nil
	}
	data, err := r.Get(b, k)
	if err == nil {
		err = json.Unmarshal(data, &x)
	}
	return x, err
}

func rows[T any](r Reader, b string) ([]T, error) {
	if values, handled, err := domainRows[T](r, b, nil); handled {
		return values, err
	}
	m, err := r.List(b)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]T, 0, len(keys))
	for _, k := range keys {
		var x T
		if err = json.Unmarshal(m[k], &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

func read[T any](ctx context.Context, e *Engine, b, k string) (x T, err error) {
	err = e.store.View(ctx, func(r Reader) error { var er error; x, er = get[T](r, b, k); return er })
	return
}

func list[T any](ctx context.Context, e *Engine, b string) (x []T, err error) {
	err = e.store.View(ctx, func(r Reader) error { var er error; x, er = rows[T](r, b); return er })
	return
}

func put(tx Transaction, b, k string, v any) error {
	if b == "tasks" {
		if t, ok := v.(taskRow); ok && t.Role != "" {
			if t.Workspace.ID != "" && !terminal(t.State) {
				if err := checkWorkspaceAdmission(tx, t.Workspace); err != nil {
					return err
				}
			}
			if err := recordAttempt(tx, t); err != nil {
				return err
			}
		}
	}
	if s, ok := tx.(sqlTx); ok && structured(b) {
		return s.write(b, k, v)
	}
	d, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return tx.Put(b, k, d)
}

func pageBounds(p Page) (int, int, error) {
	offset := 0
	var err error
	if p.After != "" {
		offset, err = strconv.Atoi(p.After)
	}
	if err != nil || offset < 0 || p.Limit < 0 || p.Limit > 200 {
		return 0, 0, core.ErrInvalid
	}
	if p.Limit == 0 {
		p.Limit = 50
	}
	return offset, p.Limit, nil
}

func pageOf[T any](xs []T, p Page) (PageOf[T], error) {
	var out PageOf[T]
	i, limit, err := pageBounds(p)
	if err != nil || i > len(xs) {
		return out, core.ErrInvalid
	}
	j := i + min(limit, len(xs)-i)
	out.Items = xs[i:j]
	if j < len(xs) {
		out.Next = strconv.Itoa(j)
	}
	return out, nil
}

type plan struct{ Role, Task string }

type Option struct {
	key     string
	version int64
	plans   []plan
	invalid bool
}

func Key(key string) Option { return Option{key: key, invalid: strings.TrimSpace(key) == ""} }

func Expect(version int64) Option { return Option{version: version, invalid: version < 1} }

func DelegateTo(role, task string) Option {
	return Option{plans: []plan{{role, task}}, invalid: strings.TrimSpace(role) == "" || strings.TrimSpace(task) == ""}
}

func options(opts []Option) (Option, error) {
	var o Option
	for _, v := range opts {
		if v.invalid || v.key != "" && o.key != "" || v.version != 0 && o.version != 0 {
			return o, core.ErrInvalid
		}
		if v.key != "" {
			o.key = v.key
		}
		if v.version != 0 {
			o.version = v.version
		}
		o.plans = append(o.plans, v.plans...)
	}
	return o, nil
}

func requireVersion(o Option, n int64) error {
	if o.version == 0 {
		return core.ErrVersionRequired
	}
	if o.version != n {
		return core.ErrConflict
	}
	return nil
}

type operation struct {
	Kind, Hash string
	Value      json.RawMessage
}

// The idempotency receipt is committed in the same transaction as the mutation.
// Unkeyed mutations skip the requests table to avoid unbounded receipt growth.
func mutate[T any](ctx context.Context, e *Engine, kind string, input any, opts []Option, fn func(Transaction, Option) (T, error)) (out T, err error) {
	if e.ctx.Err() != nil {
		return out, context.Canceled
	}
	o, err := options(opts)
	if err != nil {
		return out, err
	}
	if len(o.plans) > 0 && kind != "run.send" {
		return out, core.ErrInvalid
	}
	var hash string
	if o.key != "" {
		data, err := json.Marshal([]any{kind, input, o.version, o.plans})
		if err != nil {
			return out, err
		}
		hash = digest(data)
	}
	err = e.update(ctx, func(tx Transaction) error {
		if o.key != "" {
			prior, er := get[operation](tx, "requests", o.key)
			if er == nil {
				if prior.Kind != kind || prior.Hash != hash {
					return core.ErrConflict
				}
				return json.Unmarshal(prior.Value, &out)
			}
			if !errors.Is(er, core.ErrNotFound) {
				return er
			}
		}
		var er error
		out, er = fn(tx, o)
		if er != nil {
			return er
		}
		if o.key != "" {
			return put(tx, "requests", o.key, operation{kind, hash, raw(out)})
		}
		return nil
	})
	return
}

func receipt(id, state string, v int64) Receipt { return Receipt{ID: id, State: state, Version: v} }

func terminal(state string) bool {
	switch state {
	case "Succeeded", "Partial", "Failed", "Cancelled", "Unknown":
		return true
	}
	return false
}

func now() time.Time { return time.Now().UTC() }

type sessionsService struct{ *Engine }

func (e *Engine) Sessions() SessionsService { return sessionsService{e} }

type runsService struct{ *Engine }

func (e *Engine) Runs() RunsService { return runsService{e} }

type eventsService struct{ *Engine }

func (e *Engine) Events() EventsService { return eventsService{e} }

type modelsService struct{ *Engine }

func (e *Engine) Models() ModelsService { return modelsService{e} }

type contextService struct{ *Engine }

func (e *Engine) Context() ContextService { return contextService{e} }

type usageService struct{ *Engine }

func (e *Engine) Usage() UsageService { return usageService{e} }

type toolsService struct{ *Engine }

func (e *Engine) Tools() ToolsService { return toolsService{e} }

type policyService struct{ *Engine }

func (e *Engine) Policy() PolicyService { return policyService{e} }

type approvalsService struct{ *Engine }

func (e *Engine) Approvals() ApprovalsService { return approvalsService{e} }

type actionsService struct{ *Engine }

func (e *Engine) Actions() ActionsService { return actionsService{e} }

type nodesService struct{ *Engine }

func (e *Engine) Nodes() NodesService { return nodesService{e} }

type tasksService struct{ *Engine }

func (e *Engine) Tasks() TasksService { return tasksService{e} }

type agentsService struct{ *Engine }

func (e *Engine) Agents() AgentsService { return agentsService{e} }

type memoryService struct{ *Engine }

func (e *Engine) Memory() MemoryService { return memoryService{e} }

type extensionsService struct{ *Engine }

func (e *Engine) Extensions() ExtensionsService { return extensionsService{e} }

type artifactsService struct{ *Engine }

func (e *Engine) Artifacts() ArtifactsService { return artifactsService{e} }
