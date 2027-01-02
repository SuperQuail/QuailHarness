package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

// Preferences is a snapshot of the host's mutable local execution settings.
// The callback must read only in-memory state. Each launch keeps its own view
// until its process and its before/after change tracking are complete.
type Preferences struct {
	Environment EnvironmentConfig
	Checkpoints CheckpointPolicy
	Parallelism Parallelism
}

type revisionKey struct{}
type programKey struct{}

// WithProgramRevision requires dispatch to use the reviewed search result.
func WithProgramRevision(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, programKey{}, revision)
}

// ProgramRevision is a side-effect-free preflight performed outside storage
// transactions. Only resolve bare names and host-selected interpreters here.
// A user-supplied path must not trigger a network lookup before approval.
func (r *Runner) ProgramRevision(ctx context.Context, tc core.ToolContext) (string, error) {
	view, err := r.withPreferences(ctx)
	if err != nil {
		return "", err
	}
	var in command
	if json.Unmarshal(tc.Call.Args, &in) != nil {
		return "", core.ErrInvalid
	}
	target := *view
	target.cfg.Root = tc.Root
	search := target.search()
	var path string
	if !in.explicitPath() {
		if args, err := in.argumentsFor(search, ""); err == nil {
			path, _ = search.resolve(args[0], "")
		}
	}
	return programRevision(path, search.environment(view.cfg.Environment)), nil
}

func (in command) explicitPath() bool {
	return len(in.Argv) > 0 && (filepath.IsAbs(in.Argv[0]) || filepath.Base(in.Argv[0]) != in.Argv[0])
}

func programRevision(path string, env []string) string {
	var id, real string
	var size int64
	var modified time.Time
	if path != "" {
		real, _ = resolvedSearchPath(path)
		id, _ = workspacelock.Identity(path)
		if st, err := os.Stat(path); err == nil {
			size, modified = st.Size(), st.ModTime()
		}
	}
	return stateKey(env, path, real, id, size, modified)
}

// WithCommandRevision binds an approval to the host settings it reviewed.
// The runner rechecks the revision on the same view it actually dispatches.
func WithCommandRevision(ctx context.Context, revision string) context.Context {
	return context.WithValue(ctx, revisionKey{}, revision)
}

func (p Preferences) revision() string {
	b, _ := json.Marshal(p)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CommandRevision is empty for a runner without mutable settings.
func (r *Runner) CommandRevision() string {
	if r.preferences == nil {
		return ""
	}
	return r.preferences().revision()
}

func (r *Runner) withPreferences(ctx context.Context) (*Runner, error) {
	if r.preferences == nil {
		return r, nil
	}
	p := r.preferences()
	if want, ok := ctx.Value(revisionKey{}).(string); ok && p.revision() != want {
		return nil, core.ErrDenied
	}
	if p.Checkpoints.MaxFileBytes < 0 || p.Checkpoints.MaxFileBytes > 64<<20 {
		return nil, core.ErrInvalid
	}
	if err := ValidateEnvironment(p.Environment); err != nil {
		return nil, err
	}
	view := *r
	view.cfg.Environment = p.Environment.clone()
	view.cfg.Checkpoints = p.Checkpoints
	view.revision = p.revision()
	return &view, nil
}
