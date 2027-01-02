package local

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/proc"
)

func splitPath(s string) []string { return strings.Split(filepath.ToSlash(s), "/") }

type command struct {
	Parallel            *bool
	Argv                []string
	Command, Shell, Cwd string
	Timeout             int `json:"timeout_ms"`
	Wait                int `json:"wait_ms"`
	Background, TTY     bool
	Permissions         string `json:"sandbox_permissions"`
	Justification       string
}

// ManagesCommandTimeout tells Core that this runner enforces timeout_ms
// against the live process, independently of admission and preparation.
func (*Runner) ManagesCommandTimeout() bool { return true }

// CommandFailureCode classifies only confirmed pre-launch failures. The
// underlying error can contain private filenames, PATH entries or arguments.
func (*Runner) CommandFailureCode(err error) string {
	switch {
	case errors.Is(err, core.ErrOutcomeUnknown), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return ""
	case errors.Is(err, ErrShellNotFound):
		return "shell_not_found"
	case errors.Is(err, ErrExecutableNotFound):
		return "executable_not_found"
	case errors.Is(err, ErrSandboxAccessDenied):
		return "sandbox_access_denied"
	case errors.Is(err, ErrProcessStart):
		return "process_start_failed"
	case errors.Is(err, ErrCheckpointFailed):
		return "checkpoint_failed"
	}
	return ""
}

func (r *Runner) launch(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if r.cfg.Copies && (tc.Workspace == (core.WorkspaceRef{}) || tc.WorkspaceEscalated || !r.cfg.Sandbox) {
		return nil, core.ErrDenied
	}
	in, dir, d, err := r.commandPolicy(tc)
	if err != nil {
		return nil, err
	}
	if d.Verdict == "deny" || (d.Verdict == "ask") != tc.WorkspaceEscalated || tc.WorkspaceEscalated && (strings.TrimSpace(tc.CallID) == "" || strings.TrimSpace(tc.ActionID) == "") {
		return nil, core.ErrDenied
	}
	if (in.Background || in.TTY) && !tc.AllowBackground {
		return nil, core.ErrUnsupported
	}
	if runtime.GOOS == "windows" && !validDirectoryName(os.Getenv("SystemRoot")) {
		return nil, core.ErrDenied
	}
	search := r.search()
	explicit := in.explicitPath()
	literal := in
	in.Argv, err = in.argumentsFor(search, dir)
	if err != nil {
		return nil, err
	}
	path, err := search.resolve(in.Argv[0], dir)
	if err != nil {
		if in.Shell != "" && in.Shell != "none" && errors.Is(err, ErrExecutableNotFound) {
			return nil, ErrShellNotFound
		}
		return nil, err
	}
	env := search.environment(r.cfg.Environment)
	if want, ok := ctx.Value(programKey{}).(string); ok {
		checked := path
		if explicit {
			checked = ""
		}
		if want != programRevision(checked, env) {
			return nil, core.ErrDenied
		}
	}
	query, hasQuery := ctx.Value(queryKey{}).(QueryBinding)
	if hasQuery {
		argv, filtered, rev := r.queryCommand(literal, query.Kind, search)
		if rev == "" || rev != query.Revision || tc.Mode != core.AutoApprove {
			return nil, core.ErrDenied
		}
		in.Argv, env, path = argv, filtered, argv[0]
	}
	in.Argv[0] = path
	workspaceSandbox := tc.Mode == core.WorkspaceWrite && !tc.WorkspaceEscalated
	j := &job{
		id: rand.Text(), ref: rand.Text(), scope: tc.Scope, owner: r.owner(tc), tty: in.TTY, mode: tc.Mode,
		sandbox:   r.cfg.Sandbox || workspaceSandbox,
		retryHint: workspaceSandbox && !r.cfg.Sandbox,
		done:      make(chan struct{}), state: "Running",
	}
	// Legacy Windows PowerShell needs a console. Restricted non-TTY
	// processes run detached and may silently exit 0 without executing.
	console := runtime.GOOS == "windows" && j.sandbox && !j.tty && strings.EqualFold(filepath.Base(path), "powershell.exe")
	if console && (in.Shell != "powershell" || r.cfg.WindowsShell == nil) {
		return nil, fmt.Errorf("%w: Windows PowerShell requires a console under the restricted token. Use argv with cmd.exe /d /c or pwsh", core.ErrUnsupported)
	}
	j.log.archive.save = tc.PublishOutput
	j.log.archive.id = j.id
	// A private console supplies Windows PowerShell's required handles. The
	// public job remains non-interactive and keeps normal foreground semantics.
	spec := proc.Spec{Existing: true, Argv: in.Argv, Dir: dir, Root: r.cfg.Root, Env: env, Stdout: stream{&j.log, false}, Stderr: stream{&j.log, true}, TTY: j.tty || console, Sandbox: j.sandbox}
	if j.sandbox {
		spec.Trusted = r.sandboxDirectories()
	}
	if err := prepareBatch(&spec); err != nil {
		return nil, err
	}
	ex, scheduled := executionFrom(ctx)
	if scheduled {
		j.service = ex.Service && (in.Background || in.TTY)
		if ex.Service && !j.service {
			return nil, core.ErrInvalid
		}
		if !j.service {
			j.group = ex.GroupID
		}
		ex.queueDeadline = time.Now().Add(r.cfg.CommandQueueTimeout)
		ctx = WithExecution(ctx, ex)
		queue, cancel := context.WithDeadline(ctx, ex.queueDeadline)
		j.releaseSlot, err = r.acquireSlot(queue, tc)
		cancel()
		if err != nil {
			return nil, err
		}
	}
	started := false
	defer func() {
		if !started {
			if j.track != nil {
				j.track.abort()
			}
			if j.releaseSlot != nil {
				j.releaseSlot()
			}
		}
	}()
	if r.cfg.StateDir != "" {
		j.track, err = r.track(ctx, tc)
		if err != nil {
			return nil, err
		}
	}
	if err = r.confirmExecution(ctx, ex); err != nil {
		return nil, err
	}
	spec.CheckStart = func() error {
		if err := r.confirmExecution(ctx, ex); err != nil {
			return err
		}
		if err := r.checkReviewedFiles(ctx, ex.ReviewedFiles); err != nil {
			return err
		}
		if hasQuery {
			if query.ListPath != "" && (query.ReadVersion == "" || r.ListingRevision(ctx, query.ListPath) != query.ReadVersion) {
				return core.ErrDenied
			}
			if query.ReadPath != "" {
				if err := r.checkReviewedFiles(ctx, map[string]string{query.ReadPath: query.ReadVersion}); err != nil {
					return err
				}
			}
			if _, _, rev := r.queryCommand(literal, query.Kind, r.search()); rev != query.Revision {
				return core.ErrDenied
			}
		}
		if r.revision != "" && r.CommandRevision() != r.revision {
			return core.ErrDenied
		}
		return nil
	}
	if err := r.start(ctx, j, spec, in.Cwd, in.Timeout); err != nil {
		return nil, err
	}
	started = true
	if ex.OnStarted != nil {
		ex.OnStarted()
	}
	var promote <-chan time.Time
	if !tc.WorkspaceEscalated && tc.AllowBackground && in.Wait < in.Timeout {
		t := time.NewTimer(time.Until(j.start.Add(time.Duration(in.Wait) * time.Millisecond)))
		defer t.Stop()
		promote = t.C
	}
	background := in.Background || in.TTY
	if !background {
		select {
		case <-ctx.Done():
		case <-j.done:
		case <-promote:
			background = true
		}
	}
	if ctx.Err() != nil {
		background = false
		j.stop(ctx.Err() == context.DeadlineExceeded)
	}
	if background {
		j.mu.Lock()
		j.background = true
		j.mu.Unlock()
		// A fast exit can race promotion. Either side may register the
		// terminal job, but the retention queue must contain it only once.
		r.retire(j)
		return j.reply(false, 0)
	}
	<-j.done
	r.mu.Lock()
	delete(r.jobs, j.id)
	r.mu.Unlock()
	return j.reply(true, 0)
}

// Sandbox probes can take seconds. Only publication needs the registry lock.
func (r *Runner) start(ctx context.Context, j *job, spec proc.Spec, cwd string, timeout int) error {
	r.launches.RLock()
	defer r.launches.RUnlock()
	if r.closed {
		return os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := r.directory(cwd); err != nil {
		return err
	}
	cleanup, err := r.prepareJob(&spec, j.id)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProcessStart, err)
	}
	// Background processes may keep writing after launch returns.
	finishWrite := r.statusReads.writing()
	j.p, err = proc.Start(spec)
	if err != nil {
		finishWrite()
		cleanup()
		if errors.Is(err, core.ErrDenied) || errors.Is(err, core.ErrQueueTimeout) || errors.Is(err, core.ErrConflict) {
			return err
		}
		if errors.Is(err, proc.ErrSandboxUnavailable) {
			err = fmt.Errorf("%w: %w", core.ErrSandboxUnavailable, err)
		} else if j.sandbox && errors.Is(err, os.ErrPermission) {
			err = fmt.Errorf("%w: %w", ErrSandboxAccessDenied, err)
		}
		err = fmt.Errorf("%w: %w", ErrProcessStart, err)
		if j.retryHint {
			return fmt.Errorf("sandbox launch failed: %w. %s", err, sandboxHint)
		}
		return err
	}
	j.start = time.Now()
	if j.track != nil {
		j.track.started()
	}
	r.mu.Lock()
	r.jobs[j.id] = j
	deadline := j.start.Add(time.Duration(timeout) * time.Millisecond)
	timer := time.AfterFunc(time.Until(deadline), func() { j.stop(true) })
	r.workers.Go(func() {
		j.reap(timer, cleanup)
		finishWrite()
		r.retire(j)
	})
	r.mu.Unlock()
	return nil
}

// The command may have waited for a scheduler slot or checkpoint after
// review. Use the pinned root, without re-entering Runner.Run under its locks.
func (r *Runner) checkReviewedFiles(ctx context.Context, versions map[string]string) error {
	if len(versions) == 0 {
		return nil
	}
	def, _ := core.BuiltinTool("read_file")
	for path, want := range versions {
		args, err := json.Marshal(map[string]string{"path": path})
		if err != nil {
			return core.ErrDenied
		}
		call := core.ToolCall{Tool: def.Ref, Args: args}
		data, err := core.RunAutomaticRead(ctx, r.cfg.Root, r.identity, call)
		var page struct{ Version string }
		if err != nil || json.Unmarshal(data, &page) != nil || want == "" || page.Version != want {
			return core.ErrDenied
		}
	}
	return nil
}
