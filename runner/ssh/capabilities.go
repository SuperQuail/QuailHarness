package ssh

import (
	"encoding/json"
	"github.com/superquail/quailharness/core"
	"slices"
)

// Done belongs to this transport only. Reconnect installs a new channel.
func (c *Client) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link != nil {
		return c.link.done
	}
	ch := make(chan struct{})
	close(ch)
	return ch
}
func (c *Client) Capabilities() []string { return slices.Clone(c.meta.Capabilities) }
func (c *Client) NodeID() string         { return c.meta.NodeID }

// BindOperations installs a catalog admission check on every business RPC,
// including requests made from an engine that already holds the client.
func (c *Client) BindOperations(admit func(write bool) (func(error), error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.admit = admit
}

func (q request) writes() bool {
	switch q.Method {
	case "apply", "capture", "recover":
		return true
	case "run", "check":
		return q.TC == nil || q.TC.Call.Tool.Name != "job_stop" && core.WriteTool(q.TC.Call.Tool.Name)
	}
	return false
}

func (q request) permitted(m hello) error {
	has := func(name string) bool { return slices.Contains(m.Capabilities, name) }
	cap := ""
	switch q.Method {
	case "root":
		return nil
	case "file-search", "project-instructions":
		if q.TC == nil || q.TC.Root != m.Root || q.TC.Workspace != q.Ref || q.TC.Mode != core.ReadOnly || q.Escalated {
			return core.ErrDenied
		}
		if len(q.A) > core.MaxFileSearchQueryBytes {
			return core.ErrLimit
		}
		cap = "files"
	case "status", "diff", "branches", "log", "git-root":
		cap = "git-read"
	case "capture", "changes", "read", "between", "plan", "apply", "preview", "recover", "sets":
		cap = "checkpoints"
	case "reconcile":
		cap = "reconcile"
	case "wait":
		cap = "jobs"
	case "run", "check":
		if q.TC == nil || q.TC.Root != m.Root || q.TC.Workspace != q.Ref {
			return core.ErrDenied
		}
		switch q.TC.Call.Tool.Name {
		case "exec_command":
			cap = "exec"
			if q.TC.Mode == core.WorkspaceWrite && !has("sandbox") {
				return core.ErrSandboxUnavailable
			}
			var opts struct {
				TTY, Background bool
				Shell           string
			}
			if len(q.TC.Call.Args) > 0 && json.Unmarshal(q.TC.Call.Args, &opts) != nil {
				return core.ErrInvalid
			}
			if opts.Shell != "" && opts.Shell != "sh" {
				return core.ErrDenied
			}
			if opts.TTY && !has("tty") || (opts.Background || opts.TTY || q.TC.AllowBackground) && !has("jobs") {
				return core.ErrUnsupported
			}
		case "job_output", "job_input", "job_stop":
			cap = "jobs"
		default:
			cap = "files"
		}
	default:
		return core.ErrUnsupported
	}
	if !has(cap) {
		return core.ErrUnsupported
	}
	return nil
}
