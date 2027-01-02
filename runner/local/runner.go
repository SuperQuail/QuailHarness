// Package local runs tools in host-selected workspaces. The host
// performs approval review before dispatch and owns durable job authorization.
package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/startuptrace"
	"github.com/superquail/quailharness/runner/local/internal/checkpoint"
)

type Config struct {
	// StateDir enables checkpoint tracking when set. It must be outside Root.
	StateDir    string
	PrivateRoot string
	Root        string
	Sandbox     bool
	Worktrees   bool
	Copies      bool
	Environment EnvironmentConfig
	Scheduler   *Scheduler
	Checkpoints CheckpointPolicy
	Preferences func() Preferences
	// CommandQueueTimeout limits waiting for a process slot and workspace
	// lock together. CommandCheckpointTimeout bounds the pre-launch snapshot.
	// Zero selects 30 seconds and 5 minutes respectively.
	CommandQueueTimeout      time.Duration
	CommandCheckpointTimeout time.Duration
	// TrustedPath prepends only host-approved absolute executable directories.
	TrustedPath []string
	// WindowsShell returns the host preference for the next local script.
	// A nil callback leaves non-desktop callers in control of their shells.
	WindowsShell func() string
}

type Runner struct {
	revision        string
	cfg             Config
	root            *os.Root
	identity        os.FileInfo
	fileSearch      *fileSearchCache
	checkpointCache *checkpoint.Cache
	*registry
}

// All checkouts share action IDs, job capabilities and one shutdown barrier.
type registry struct {
	scheduler    *workspaceScheduler
	lifetime     context.Context
	stop         context.CancelFunc
	writes       mutationBatches
	statusReads  statusReads
	preferences  func() Preferences
	shellProbes  sync.Map
	base         *Runner
	stateInfo    os.FileInfo
	storeInfo    os.FileInfo
	storeDir     string
	checkouts    map[core.WorkspaceRef]*Runner
	worktreeOps  sync.RWMutex
	launches     sync.RWMutex
	mu           sync.Mutex
	closed       bool
	jobs         map[string]*job
	actions      map[string]*receipt
	finished     []string
	recent       []string
	receiptBytes int
	workers      sync.WaitGroup
	closeOnce    sync.Once
	closeErr     error
}

var _ core.WorkspaceCommandRunner = (*Runner)(nil)
var _ core.CommandTimeoutRunner = (*Runner)(nil)

type receipt struct {
	scope, call string
	digest      [32]byte
	ready       chan struct{}
	data        json.RawMessage
	err         error
}

func New(cfg Config) (*Runner, error) {
	defer startuptrace.Start("runner_new")()
	if cfg.Root == "" || cfg.Copies && (cfg.Worktrees || cfg.StateDir == "") ||
		cfg.Checkpoints.MaxFileBytes < 0 || cfg.Checkpoints.MaxFileBytes > 64<<20 ||
		cfg.CommandQueueTimeout < 0 || cfg.CommandCheckpointTimeout < 0 {
		return nil, core.ErrInvalid
	}
	if cfg.CommandQueueTimeout == 0 {
		cfg.CommandQueueTimeout = 30 * time.Second
	}
	if cfg.CommandCheckpointTimeout == 0 {
		cfg.CommandCheckpointTimeout = 5 * time.Minute
	}
	path, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	cfg.Root, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	cfg.TrustedPath = append([]string(nil), cfg.TrustedPath...)
	cfg.Environment = cfg.Environment.clone()
	if err := ValidateEnvironment(cfg.Environment); err != nil {
		return nil, err
	}
	if err := ValidateEnvironment(EnvironmentConfig{ExtraPath: cfg.TrustedPath}); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(cfg.Root)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	lifetime, stop := context.WithCancel(context.Background())
	r := &Runner{cfg: cfg, root: root, identity: info, checkpointCache: &checkpoint.Cache{}, registry: &registry{
		scheduler:   newWorkspaceScheduler(cfg.Scheduler),
		lifetime:    lifetime,
		stop:        stop,
		preferences: cfg.Preferences,
		jobs:        make(map[string]*job), actions: make(map[string]*receipt),
	}}
	r.base = r
	r.fileSearch = &fileSearchCache{gate: make(chan struct{}, 1)}
	if cfg.StateDir != "" {
		if err := r.initState(); err != nil {
			stop()
			root.Close()
			return nil, err
		}
	}
	return r, nil
}

func (r *Runner) Close() error {
	r.closeOnce.Do(func() {
		r.stop()
		// Wait for every admitted launch to register before taking the snapshot.
		r.launches.Lock()
		r.mu.Lock()
		r.closed = true
		active := make([]*job, 0, len(r.jobs))
		for _, j := range r.jobs {
			active = append(active, j)
		}
		r.mu.Unlock()
		r.launches.Unlock()
		for _, j := range active {
			j.stop(false)
		}
		r.workers.Wait()
		for _, j := range active {
			if j.unknown() {
				r.closeErr = core.ErrOutcomeUnknown
			}
		}
		for _, child := range r.checkouts {
			r.closeErr = errors.Join(r.closeErr, child.root.Close())
		}
		r.closeErr = errors.Join(r.closeErr, r.root.Close())
	})
	return r.closeErr
}

func (r *Runner) directory(cwd string) (string, error) {
	if cwd == "" {
		cwd = "."
	}
	if !filepath.IsLocal(cwd) {
		return "", core.ErrDenied
	}
	// Resolve each component under the pinned handle. Reject links entirely,
	// including links followed by .. that lexical cleaning would hide.
	path := r.cfg.Root
	for _, part := range splitPath(cwd) {
		if part == ".." {
			return "", core.ErrDenied
		}
		path = filepath.Join(path, part)
		fi, err := os.Lstat(path)
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return "", core.ErrDenied
		}
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return "", core.ErrDenied
	}
	pinned, err := r.root.Stat(cwd)
	if err != nil {
		return "", core.ErrDenied
	}
	current, err := os.Stat(real)
	if err != nil || !os.SameFile(pinned, current) {
		return "", core.ErrDenied
	}
	return real, nil
}

func (r *Runner) validateContext(ctx context.Context, tc core.ToolContext) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !core.ValidMode(tc.Mode) || tc.Root == "" {
		return core.ErrDenied
	}
	root, err := filepath.Abs(tc.Root)
	if err != nil {
		return core.ErrDenied
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil || root != r.cfg.Root {
		return core.ErrDenied
	}
	current, err := os.Stat(root)
	if err != nil || !os.SameFile(current, r.identity) {
		return core.ErrDenied
	}
	if len(tc.Call.Args) > core.MaxToolBytes {
		return core.ErrLimit
	}
	if tc.Call.Tool.Version != "" {
		def, ok := core.BuiltinTool(tc.Call.Tool.Name)
		if !ok || tc.Call.Tool != def.Ref {
			return core.ErrConflict
		}
	}
	return nil
}

func (r *Runner) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if err := r.begin(ctx); err != nil {
		return nil, err
	}
	defer r.workers.Done()
	r.worktreeOps.RLock()
	defer r.worktreeOps.RUnlock()
	r, err := r.route(ctx, tc)
	if err != nil {
		return nil, err
	}
	r, err = r.withPreferences(ctx)
	if err != nil {
		return nil, err
	}
	tc.Call, err = core.NormalizeLocalFileCall(r.cfg.Root, tc.Call)
	if err != nil {
		return nil, err
	}
	if _, ok := executionFrom(ctx); !ok && r.cfg.Scheduler != nil && core.WriteTool(tc.Call.Tool.Name) {
		var in command
		if tc.Call.Tool.Name == "exec_command" {
			if json.Unmarshal(tc.Call.Args, &in) != nil {
				return nil, core.ErrInvalid
			}
		}
		ctx = WithExecution(ctx, Execution{Service: in.Background || in.TTY})
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, os.ErrClosed
	}
	if tc.ActionID == "" {
		r.mu.Unlock()
		return r.dispatch(ctx, tc)
	}
	// Keep a tombstone even when a caller times out. Never replay a mutation.
	execution, _ := executionFrom(ctx)
	signature, _ := json.Marshal([]any{tc.TaskID, tc.RunID, r.owner(tc), tc.Call.Tool, tc.Call.Baseline, tc.Mode, tc.AllowBackground, tc.WorkspaceEscalated, tc.AutomaticRead, execution.GroupID, execution.Service})
	h := sha256.New()
	h.Write(signature)
	h.Write(tc.Call.Args)
	digest := [32]byte(h.Sum(nil))
	if prev := r.actions[tc.ActionID]; prev != nil {
		r.mu.Unlock()
		if prev.call != tc.CallID || prev.scope != tc.Scope || prev.digest != digest {
			return nil, core.ErrConflict
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-prev.ready:
			return bytes.Clone(prev.data), prev.err
		}
	}
	a := &receipt{call: tc.CallID, scope: tc.Scope, digest: digest, ready: make(chan struct{})}
	r.actions[tc.ActionID] = a
	r.mu.Unlock()
	data, err := r.dispatch(ctx, tc)
	a.data = bytes.Clone(data)
	a.err = err
	close(a.ready)
	r.mu.Lock()
	r.receiptBytes += len(a.data)
	r.recent = append(r.recent, tc.ActionID)
	for len(r.recent) > 512 || r.receiptBytes > 16<<20 {
		id := r.recent[0]
		r.recent = r.recent[1:]
		old := r.actions[id]
		r.receiptBytes -= len(old.data)
		// Replace the immutable entry so concurrent readers can finish safely.
		r.actions[id] = &receipt{scope: old.scope, call: old.call, digest: old.digest, ready: old.ready, err: core.ErrOutcomeUnknown}
	}
	r.mu.Unlock()
	return data, err
}

func (r *Runner) retire(j *job) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.background || j.retired {
		return
	}
	select {
	case <-j.done:
	default:
		return
	}
	j.retired = true
	r.finished = append(r.finished, j.id)
	if len(r.finished) > 16 {
		delete(r.jobs, r.finished[0])
		r.finished = r.finished[1:]
	}
}

func (r *Runner) Reconcile(ctx context.Context, id string) (core.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return core.ToolResult{}, err
	}
	r.mu.Lock()
	a := r.actions[id]
	r.mu.Unlock()
	if a == nil || a.call == "" {
		return core.ToolResult{}, core.ErrOutcomeUnknown
	}
	select {
	case <-a.ready:
	default:
		return core.ToolResult{}, core.ErrOutcomeUnknown
	}
	out := core.ToolResult{ActionID: id, CallID: a.call, State: "Succeeded", Data: bytes.Clone(a.data)}
	if errors.Is(a.err, core.ErrOutcomeUnknown) {
		out.State = "Unknown"
		return out, core.ErrOutcomeUnknown
	}
	if a.err != nil {
		out.State = "Failed"
		if errors.Is(a.err, core.ErrDenied) {
			out.State = "Denied"
		}
		code := r.CommandFailureCode(a.err)
		switch {
		case errors.Is(a.err, core.ErrQueueTimeout):
			code = "queue_timeout"
		case errors.Is(a.err, core.ErrCheckpointTimeout):
			code = "checkpoint_timeout"
		case errors.Is(a.err, core.ErrSandboxUnavailable):
			code = "sandbox_unavailable"
		case code == "":
			code = "local"
		}
		out.Failure = &core.Failure{Code: code, Reason: a.err.Error()}
	}
	return out, nil
}

func (r *Runner) dispatch(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	name := tc.Call.Tool.Name
	if tc.WorkspaceEscalated && (name != "exec_command" || tc.Mode != core.WorkspaceWrite) {
		return nil, core.ErrDenied
	}
	if tc.AutomaticRead {
		if r.WorktreesEnabled() {
			return core.RunAutomaticRead(ctx, r.cfg.Root, r.identity, tc.Call, ".agents/worktrees", ".git")
		}
		return core.RunAutomaticRead(ctx, r.cfg.Root, r.identity, tc.Call)
	}
	if (name == "exec_command" || name == "job_input") && tc.Mode == core.ReadOnly {
		return nil, core.ErrDenied
	}
	if tc.Mode == core.ReadOnly && (core.WriteTool(name) || name == "job_stop") {
		return nil, core.ErrDenied
	}
	if name == "job_input" || (core.WriteTool(name) && name != "job_stop") {
		if err := r.writable(ctx, tc.Workspace); err != nil {
			return nil, err
		}
	}
	switch name {
	case "exec_command":
		return r.launch(ctx, tc)
	case "job_output", "job_stop", "job_input":
		return r.control(ctx, tc)
	case "job_list":
		return nil, core.ErrUnsupported
	default:
		if core.WriteTool(name) {
			defer r.statusReads.writing()()
		}
		var track *trackedAction
		var err error
		if core.WriteTool(name) && r.cfg.StateDir != "" {
			track, err = r.track(ctx, tc)
			if err != nil {
				return nil, err
			}
		}
		if ex, ok := executionFrom(ctx); ok && core.WriteTool(name) {
			if err = r.confirmExecution(ctx, ex); err != nil {
				if track != nil {
					track.abort()
				}
				return nil, err
			}
			if ex.OnStarted != nil {
				ex.OnStarted()
			}
		}
		var data json.RawMessage
		if r.WorktreesEnabled() {
			data, err = core.RunLocalToolExcept(ctx, r.cfg.Root, r.identity, tc.Call, ".agents/worktrees", ".git")
		} else {
			data, err = core.RunLocalTool(ctx, r.cfg.Root, r.identity, tc.Call)
		}
		if track != nil {
			if e := track.finish(data); e != nil {
				return data, errors.Join(err, core.ErrOutcomeUnknown, e)
			}
		}
		return data, err
	}
}
