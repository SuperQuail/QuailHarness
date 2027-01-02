package workbench

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type inspector interface {
	GitStatus(context.Context, core.WorkspaceRef) (local.GitStatus, error)
	GitDiff(context.Context, core.WorkspaceRef, local.GitDiffOptions) (string, error)
}

func (h *host) windowsShell() string {
	if store := h.store(); store != nil {
		return store.Snapshot().Document.Preferences.WindowsShell
	}
	return ""
}

func (h *host) runner(ctx context.Context, q request) (object, error) {
	w, err := h.available(ctx, q.WorkspaceID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch q.Action {
	case "snapshot", "snapshots", "previewRestore", "restore":
		if q.Op == "inspect" {
			return h.inspectSnapshots(ctx, q)
		}
	}
	r, err := h.manager.Runner(ctx, w.ID)
	if err != nil {
		return nil, err
	}
	if q.Op == "inspect" && q.Action == "fileSearch" {
		return inspectFileSearch(ctx, r, w.Root, q.Text)
	}
	tc := core.ToolContext{Root: w.Root, Scope: "terminal/" + w.ID, Mode: core.ReadOnly, ActionID: rand.Text(), CallID: rand.Text()}
	if q.Op == "terminal" {
		if !h.allowsWrite() {
			return nil, core.ErrDenied
		}
		return h.terminal(ctx, q, r, tc, w.Host == "" && runtime.GOOS == "windows")
	}
	view, ok := r.(inspector)
	if !ok {
		return nil, core.ErrUnsupported
	}
	ref := core.WorkspaceRef{}
	switch q.Action {
	case "read", "list":
		return inspectFiles(ctx, q, r, tc)
	case "status":
		v, err := view.GitStatus(ctx, ref)
		if err != nil {
			return nil, err
		}
		data, err := json.MarshalIndent(v, "", "  ")
		return object{"text": string(data)}, err
	case "diff", "staged":
		opts := local.GitDiffOptions{Staged: q.Action == "staged"}
		if q.Path != "" {
			opts.Paths = []string{q.Path}
		}
		text, err := view.GitDiff(ctx, ref, opts)
		return object{"text": text}, err
	}
	return nil, core.ErrInvalid
}

type terminalJob struct {
	mu             sync.Mutex
	workspace, ref string
	cursor         int64
}

func remoteTerminal(ctx context.Context, e *app.Engine, q request) (object, error) {
	out, err := e.RemoteTerminal(ctx, app.RemoteTerminalRequest{WorkspaceID: q.WorkspaceID, Action: q.Action, Key: q.Key, JobID: q.JobID, Text: q.Text})
	if err != nil {
		return nil, err
	}
	return terminalResult(q.Action, "sh", out), nil
}

func (h *host) terminal(ctx context.Context, q request, r core.Runner, tc core.ToolContext, windows bool) (object, error) {
	if _, remote := r.(catalog.Remote); remote {
		if !h.allowsWrite() || h.manager == nil {
			return nil, core.ErrDenied
		}
		e, err := h.manager.Engine(ctx, q.WorkspaceID)
		if err != nil {
			return nil, err
		}
		return remoteTerminal(ctx, e, q)
	}
	if q.Action != "output" {
		if q.Key == "" {
			return nil, core.ErrInvalid
		}
		tc.ActionID = fmt.Sprintf("%x", sha256.Sum256([]byte(tc.Scope+"/"+q.Key)))
		tc.CallID = tc.ActionID
	}
	tc.Mode = core.WorkspaceWrite
	tc.AllowBackground = true
	name := "job_" + q.Action
	var args object
	var job *terminalJob
	if q.Action == "start" {
		shell := "sh"
		if windows {
			var available bool
			preference := h.windowsShell()
			if runner, ok := r.(*local.Runner); ok {
				shell, available = runner.WindowsShell(preference)
			} else {
				shell, available = local.WindowsShell(preference)
			}
			if !available {
				return nil, errMissingShell
			}
			if shell == "wsl" {
				// The terminal never inherits a session's host permissions.
				return nil, errWSLTerminal
			}
			if runner, ok := r.(*local.Runner); ok && !runner.SandboxShell(shell, true) {
				return nil, errTerminalSandbox
			}
		}
		name = "exec_command"
		args = object{"command": q.Text, "shell": shell, "tty": true, "timeout_ms": 300000}
	} else {
		v, ok := h.jobs.Load(q.JobID)
		if !ok {
			return nil, core.ErrDenied
		}
		job = v.(*terminalJob)
		if job.workspace != q.WorkspaceID {
			return nil, core.ErrDenied
		}
		job.mu.Lock()
		defer job.mu.Unlock()
		args = object{"job_id": q.JobID, "process_ref": job.ref}
		switch q.Action {
		case "input":
			args["chars"] = q.Text
		case "output":
			args["cursor"] = job.cursor
			args["wait_ms"] = 250
		case "stop":
			args["reason"] = "User requested stop"
		default:
			return nil, core.ErrInvalid
		}
	}
	def, _ := core.BuiltinTool(name)
	body, _ := json.Marshal(args)
	tc.Call = core.ToolCall{Tool: def.Ref, Args: body}
	if q.Action == "start" || q.Action == "input" {
		checked, ok := r.(core.WorkspaceCommandRunner)
		if !ok {
			return nil, core.ErrDenied
		}
		d, err := checked.CheckWorkspaceCommand(ctx, tc)
		if err != nil || d.Verdict != "allow" {
			return nil, core.ErrDenied
		}
	}
	data, err := r.Run(ctx, tc)
	if err != nil {
		return nil, err
	}
	var out struct {
		ID            string `json:"job_id"`
		Ref           string `json:"process_ref"`
		State, Output string
		Cursor        int64
		SkippedBytes  int64 `json:"skipped_bytes"`
		Truncated     bool
	}
	if err = json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if q.Action == "start" {
		if out.ID == "" || out.Ref == "" {
			return nil, core.ErrOutcomeUnknown
		}
		h.jobs.LoadOrStore(out.ID, &terminalJob{workspace: q.WorkspaceID, ref: out.Ref, cursor: out.Cursor})
	} else if q.Action == "output" {
		job.cursor = out.Cursor
	}
	return terminalResult(q.Action, args["shell"], app.RemoteTerminalResult{JobID: out.ID, State: out.State, Output: out.Output, SkippedBytes: out.SkippedBytes, Truncated: out.Truncated}), nil
}

func terminalResult(action string, shell any, out app.RemoteTerminalResult) object {
	if out.SkippedBytes > 0 {
		out.Output = fmt.Sprintf("[跳过 %d 字节]\n%s", out.SkippedBytes, out.Output)
	} else if out.Truncated {
		out.Output = "[输出有截断]\n" + out.Output
	}
	result := object{"jobID": out.JobID, "state": out.State, "text": out.Output}
	if action == "start" {
		result["shell"] = shell
	}
	return result
}
