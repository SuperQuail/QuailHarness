package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

const fileGrantsBucket = "session_file_reads"

// FileReadGrant describes exactly one file approved by the user for this
// conversation. Replacing a file never transfers the old permission.
type FileReadGrant struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}
type sessionRead struct {
	ID   string
	File local.ReadTarget
}

func sessionReads(tx Reader, id string) ([]sessionRead, error) {
	records, err := get[[]sessionRead](tx, fileGrantsBucket, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil
	}
	return records, err
}

func (e *Engine) FileReadGrants(ctx context.Context, sid string) ([]FileReadGrant, error) {
	result := []FileReadGrant{}
	err := e.store.View(ctx, func(tx Reader) error {
		if _, err := get[sessionRow](tx, "sessions", sid); err != nil {
			return err
		}
		entries, err := sessionReads(tx, sid)
		if err != nil {
			return err
		}
		for _, g := range entries {
			result = append(result, FileReadGrant{ID: g.ID, Path: g.File.Path})
		}
		return nil
	})
	return result, err
}

func (e *Engine) RevokeFileRead(ctx context.Context, sid, id string) error {
	if sid == "" || id == "" || ctx.Value(childIdentity{}) != nil {
		return core.ErrDenied
	}
	return e.update(ctx, func(tx Transaction) error {
		entries, err := sessionReads(tx, sid)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(entries, func(g sessionRead) bool { return g.ID == id })
		if i < 0 {
			return core.ErrNotFound
		}
		return put(tx, fileGrantsBucket, sid, slices.Delete(entries, i, i+1))
	})
}

func (e *Engine) filePermission(ctx context.Context, t taskRow, target local.ReadTarget) (string, error) {
	var grant string
	err := e.store.View(ctx, func(tx Reader) error {
		entries, err := sessionReads(tx, t.SessionID)
		if err != nil {
			return err
		}
		for _, g := range entries {
			if g.File == target {
				grant = g.ID
				break
			}
		}
		return nil
	})
	return grant, err
}

func storeFilePermission(tx Transaction, t taskRow, c callRow) error {
	if !c.RememberFile || c.Result.State != "Succeeded" {
		return nil
	}
	target := c.CommandBinding.File
	if c.Result.ApprovalID == "" || target.Path == "" || target.Trusted || c.CommandBinding.SessionID != t.SessionID {
		return core.ErrDenied
	}
	prior, err := sessionReads(tx, t.SessionID)
	if err != nil {
		return err
	}
	prior = slices.DeleteFunc(prior, func(g sessionRead) bool { return g.File.Path == target.Path })
	return put(tx, fileGrantsBucket, t.SessionID, append(prior, sessionRead{ID: uid(), File: target}))
}

// Only the host holding the approval ledger supplies this capability.
// The underlying file tools still categorically reject escapes from os.Root.
type fileBroker struct {
	core.Runner
	decision core.Decision
}

func (b fileBroker) ExternalReadDecision() core.Decision { return b.decision }

func (e *Engine) fileBroker(ctx context.Context, t taskRow, tc core.ToolContext, binding *commandBinding) (core.Runner, error) {
	runner, ok := e.cfg.Runner.(*local.Runner)
	if !ok || tc.Mode != core.WorkspaceWrite || t.ParentID != "" || t.InstanceID != "" || t.InheritedReview || t.SessionID == "" || t.Workspace != (core.WorkspaceRef{}) {
		return e.cfg.Runner, nil
	}
	target, external, err := runner.PrepareRead(ctx, tc)
	if !external || errors.Is(err, core.ErrDenied) {
		return e.cfg.Runner, nil
	}
	if err != nil {
		return nil, err
	}
	binding.File, binding.SessionID = target, t.SessionID
	if !target.Trusted {
		binding.FileGrant, err = e.filePermission(ctx, t, target)
		if err != nil {
			return nil, err
		}
	}
	d := core.Decision{Verdict: "allow"}
	if !target.Trusted && binding.FileGrant == "" {
		var args struct{ Justification string }
		_ = json.Unmarshal(tc.Call.Args, &args)
		d.Verdict = "ask"
		d.Reason = strings.TrimSpace(args.Justification)
		if d.Reason == "" {
			d.Reason = "读取工作区外的单个文件，内容会发送给当前会话使用的模型。"
		}
	}
	return fileBroker{runner, d}, nil
}

func (e *Engine) readApproved(ctx context.Context, t taskRow, c callRow, tc core.ToolContext) (json.RawMessage, error) {
	runner, ok := e.cfg.Runner.(*local.Runner)
	b := c.CommandBinding
	if !ok || tc.Mode != core.WorkspaceWrite || t.SessionID == "" || t.SessionID != b.SessionID || t.ParentID != "" || t.InstanceID != "" || t.InheritedReview || b.File.Path == "" {
		return nil, core.ErrDenied
	}
	if !b.File.Trusted && c.Result.ApprovalID == "" {
		current, err := e.filePermission(ctx, t, b.File)
		if err != nil || current == "" || current != b.FileGrant {
			return nil, core.ErrDenied
		}
	}
	return runner.ReadApproved(ctx, tc, b.File)
}
