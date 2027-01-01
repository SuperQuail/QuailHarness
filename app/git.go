package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type gitRunner interface {
	GitRoot(context.Context, core.WorkspaceRef) (string, error)
	GitStatus(context.Context, core.WorkspaceRef) (local.GitStatus, error)
	GitDiff(context.Context, core.WorkspaceRef, local.GitDiffOptions) (string, error)
	GitLog(context.Context, core.WorkspaceRef, int) ([]local.GitCommit, error)
	GitBranches(context.Context, core.WorkspaceRef) ([]local.GitBranch, error)
}

func WithGitTools() EngineOption { return func(c *Config) { c.GitTools = true } }

func (e *Engine) configureGit(ctx context.Context) error {
	if opts := e.cfg.InheritBaseline; opts != nil {
		if _, ok := e.worktrees.(baselineRunner); !ok {
			return core.ErrUnsupported
		}
		if _, ok := e.worktrees.(baselineSnapshots); e.cfg.GitTools && !ok {
			return core.ErrUnsupported
		}
		copy := *opts
		copy.Paths = slices.Clone(opts.Paths)
		e.cfg.InheritBaseline = &copy
	}
	fixed, remote := e.cfg.Runner.(fixedRunner)
	if remote {
		if err := validateFixedRoot(ctx, fixed, e.cfg.Root); err != nil {
			return err
		}
	}
	if !e.cfg.GitTools {
		return nil
	}
	r, ok := e.cfg.Runner.(gitRunner)
	if !ok || e.cfg.Policy == nil {
		return core.ErrUnsupported
	}
	// Verify the checkout even for standalone engines. The first full scan
	// belongs to an authorized status request, never engine construction.
	root, err := r.GitRoot(ctx, core.WorkspaceRef{})
	if err != nil {
		return err
	}
	if remote {
		if root != e.cfg.Root {
			return core.ErrConflict
		}
		return nil
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return core.ErrInvalid
	}
	if e.cfg.Root != "" {
		abs, err := filepath.Abs(e.cfg.Root)
		if err != nil {
			return err
		}
		want, err := filepath.EvalSymlinks(abs)
		if err != nil || want != root {
			return core.ErrConflict
		}
	}
	e.cfg.Root = root
	return nil
}

const gitVersion = "app/git/1"

func gitRef(name string) core.ToolRef { return core.ToolRef{Name: name, Version: gitVersion} }
func (e *Engine) gitTool(ref core.ToolRef) bool {
	return e.cfg.GitTools && ref.Version == gitVersion && (ref.Name == "git_status" || ref.Name == "git_diff")
}
func gitDefinitions() []core.ToolDef {
	return []core.ToolDef{
		{Ref: gitRef("git_status"), Description: "Inspect Git status in the current task workspace.", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
		{Ref: gitRef("git_diff"), Description: "Show unstaged or staged changes. For a direct isolated child, show the working files since baseline replay, or tracked changes since checkout if no baseline was inherited. Staged child comparisons use the original commit and include inherited staged edits.", Schema: json.RawMessage(`{"type":"object","properties":{"staged":{"type":"boolean","description":"Compare the index instead of working files."},"child_task_id":{"type":"string","minLength":1,"maxLength":128,"description":"Task ID of your own isolated child returned by agent_spawn."}},"additionalProperties":false}`)},
	}
}

// Host entry points share the same capability, review, approval and audit path
// as model calls. A pending decision is returned with its approval ID.
func (e *Engine) GitStatus(ctx context.Context, taskID string) (core.ToolResult, error) {
	return e.Tools().Call(ctx, taskID, core.ToolCall{Tool: gitRef("git_status")})
}
func (e *Engine) GitDiff(ctx context.Context, taskID string, staged bool) (core.ToolResult, error) {
	return e.Tools().Call(ctx, taskID, core.ToolCall{Tool: gitRef("git_diff"), Args: raw(map[string]bool{"staged": staged})})
}
func (e *Engine) ChildGitDiff(ctx context.Context, parentTaskID, childTaskID string) (core.ToolResult, error) {
	if childTaskID == "" {
		return core.ToolResult{}, core.ErrInvalid
	}
	return e.Tools().Call(ctx, parentTaskID, core.ToolCall{Tool: gitRef("git_diff"), Args: raw(map[string]string{"child_task_id": childTaskID})})
}

func (e *Engine) routeGit(ctx context.Context, t taskRow, call core.ToolCall) (json.RawMessage, error) {
	if err := e.validateAttempt(ctx, t); err != nil {
		return nil, err
	}
	r := e.cfg.Runner.(gitRunner)
	if call.Tool.Name == "git_status" {
		v, err := r.GitStatus(ctx, t.Workspace)
		if err != nil {
			return nil, err
		}
		if v.Root != t.root(e.cfg.Root) {
			return nil, core.ErrConflict
		}
		v.Root = "."
		return json.Marshal(v)
	}
	var in struct {
		Staged bool
		Child  string `json:"child_task_id"`
	}
	if err := decode(call.Args, &in); err != nil {
		return nil, core.ErrInvalid
	}
	opts := local.GitDiffOptions{Staged: in.Staged}
	ref := t.Workspace
	if in.Child != "" {
		child, base, err := e.gitChild(ctx, t, in.Child)
		if err != nil {
			return nil, err
		}
		// Recheck the host policy with the actual checkout. The parent call has
		// already passed the normal approval pipeline. Additional asks fail closed.
		mode, err := e.effectiveMode(ctx, t)
		if err != nil {
			return nil, err
		}
		tc := t.toolContext(e.cfg.Root, mode, call, "")
		tc.Root, tc.Workspace = child.WorkspacePath, child.Workspace
		d, err := e.cfg.Policy.Authorize(ctx, tc)
		if err != nil {
			return nil, err
		}
		if d.Verdict != "allow" {
			return nil, core.ErrDenied
		}
		// Revalidate after I/O as well. A completed child's checkout could
		// have been reassigned while policy or Git was running.
		var result json.RawMessage
		if child.InitialSnapshot != "" && !opts.Staged {
			result, err = e.baselineDiff(ctx, child)
		} else {
			opts.Base = base
			var diff string
			diff, err = r.GitDiff(ctx, child.Workspace, opts)
			result = raw(map[string]string{"diff": diff, "comparison": "base_commit"})
		}
		if err != nil {
			return nil, err
		}
		fresh, _, err := e.gitChild(ctx, t, in.Child)
		if err != nil {
			return nil, err
		}
		if fresh.Workspace != child.Workspace || fresh.Attempt != child.Attempt {
			return nil, core.ErrConflict
		}
		return result, nil
	}
	diff, err := r.GitDiff(ctx, ref, opts)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"diff": diff})
}

func (e *Engine) gitChild(ctx context.Context, t taskRow, id string) (taskRow, string, error) {
	var child taskRow
	var base string
	err := e.store.View(ctx, func(tx Reader) error {
		parent, err := get[taskRow](tx, "tasks", t.ID)
		if err != nil {
			return err
		}
		if parent.Cancel || terminal(parent.State) || parent.Attempt != t.Attempt || !hasRef(parent.Tools, gitRef("git_diff")) {
			return core.ErrDenied
		}
		if err = checkLease(tx, parent); err != nil {
			return err
		}
		child, err = get[taskRow](tx, "tasks", id)
		if err != nil || child.ParentID != t.ID || child.RunID != t.RunID || child.SessionID != t.SessionID || child.Scope != t.Scope || child.Workspace.ID == "" || !slices.Contains(parent.Children, child.InstanceID) {
			return core.ErrDenied
		}
		row, err := get[childRow](tx, "instances", child.InstanceID)
		if err != nil || row.ParentID != t.ID || row.TaskID != child.ID || row.Workspace != child.Workspace || row.RunID != t.RunID || row.Options.Isolation != "isolated" || row.BaseCommit == "" || strings.HasPrefix(row.BaseCommit, "snapshot:") {
			return core.ErrDenied
		}
		// A later host assignment of this checkout ends the original
		// parent's right to inspect its live contents, even after release.
		leases, err := rows[ExecutionLease](tx, "leases")
		if err != nil {
			return err
		}
		for _, l := range leases {
			if l.ResourceRef == child.Workspace.ID && l.ResourceVersion == child.Workspace.Version && !strings.HasPrefix(l.AttemptID, child.ID+"/") {
				return core.ErrDenied
			}
		}
		base = row.BaseCommit
		if !terminal(child.State) {
			return checkLease(tx, child)
		}
		return nil
	})
	if err != nil {
		return taskRow{}, "", err
	}
	path, err := e.resolveWorkspace(ctx, child.Workspace)
	if err != nil {
		return taskRow{}, "", err
	}
	if path == "" || path != child.WorkspacePath {
		return taskRow{}, "", core.ErrConflict
	}
	return child, base, nil
}

// History and branch metadata are host-only. Require a live task with Git
// read access and an explicit allow. Never auto-consume an ask or review.
func (e *Engine) gitMetadata(ctx context.Context, id, name string, args json.RawMessage) (gitRunner, core.WorkspaceRef, error) {
	var zero core.WorkspaceRef
	if !e.cfg.GitTools {
		return nil, zero, core.ErrUnsupported
	}
	t, err := read[taskRow](ctx, e, "tasks", id)
	if err != nil {
		return nil, zero, err
	}
	if t.Cancel || t.State != "Running" || !hasRef(t.Tools, gitRef("git_status")) {
		return nil, zero, core.ErrDenied
	}
	mode, err := e.effectiveMode(ctx, t)
	if err != nil {
		return nil, zero, err
	}
	tc := t.toolContext(e.cfg.Root, mode, core.ToolCall{Tool: gitRef(name), Args: args}, "")
	d, err := core.AuthorizeTool(ctx, tc, e.cfg.Runner, e.cfg.Policy)
	if err != nil {
		return nil, zero, err
	}
	if d.Verdict != "allow" {
		return nil, zero, core.ErrDenied
	}
	if err = e.validateAttempt(ctx, t); err != nil {
		return nil, zero, err
	}
	return e.cfg.Runner.(gitRunner), t.Workspace, nil
}
func (e *Engine) GitLog(ctx context.Context, taskID string, limit int) ([]local.GitCommit, error) {
	r, ref, err := e.gitMetadata(ctx, taskID, "git_log", raw(map[string]int{"limit": limit}))
	if err != nil {
		return nil, err
	}
	return r.GitLog(ctx, ref, limit)
}
func (e *Engine) GitBranches(ctx context.Context, taskID string) ([]local.GitBranch, error) {
	r, ref, err := e.gitMetadata(ctx, taskID, "git_branches", raw(struct{}{}))
	if err != nil {
		return nil, err
	}
	return r.GitBranches(ctx, ref)
}
