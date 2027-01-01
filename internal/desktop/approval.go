// Package desktop connects a trusted desktop host to App approvals.
package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// WaitWithApprovals follows an existing run without sending another message.
// It returns other approval types and input requests to the host.
// assets and open have the same trust requirements as ReviewWorkspaceCommand.
func WaitWithApprovals(ctx context.Context, e *app.Engine, runID string, assets fs.FS, open func(string) error) (app.RunResult, error) {
	if e == nil || runID == "" {
		return app.RunResult{}, core.ErrInvalid
	}
	for {
		// Read the cursor before Result so a concurrent transition cannot be missed.
		run, err := e.Runs().Status(ctx, runID)
		if err != nil {
			return app.RunResult{}, err
		}
		result, err := e.Runs().Result(ctx, runID)
		if err != nil || result.WaitReason == "input" {
			return result, err
		}
		if result.WaitReason == "approval" {
			if result.ApprovalID == "" {
				return result, nil
			}
			a, err := pending(ctx, e, result.ApprovalID)
			if errors.Is(err, core.ErrConflict) {
				current, readErr := e.Runs().Result(ctx, runID)
				if readErr == nil && current.ApprovalID != result.ApprovalID {
					continue
				}
			}
			if err != nil || !reviewable(a) {
				return result, err
			}
			if _, err = review(ctx, e, a, assets, open); err != nil {
				if ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, app.ErrApprovalExpired)) {
					continue
				}
				return result, err
			}
			continue
		}
		sub, err := e.Events().Subscribe(ctx, runID, run.Cursor)
		if err != nil {
			return result, err
		}
		_, err = sub.Next(ctx)
		sub.Close()
		if errors.Is(err, io.EOF) {
			return e.Runs().Result(ctx, runID)
		}
		if err != nil {
			return result, err
		}
	}
}

// ReviewWorkspaceCommand opens one pending escalation. Supply a trusted, immutable
// dist FS (e.g. embedded at build time), never the agent's writable checkout.
// open must launch the page promptly and keep the URL private. A nonzero receipt
// can accompany an execution error. Never resubmit that decision.
func ReviewWorkspaceCommand(ctx context.Context, e *app.Engine, approvalID string, assets fs.FS, open func(string) error) (app.Receipt, error) {
	if e == nil || approvalID == "" {
		return app.Receipt{}, core.ErrInvalid
	}
	a, err := pending(ctx, e, approvalID)
	if err != nil {
		return app.Receipt{}, err
	}
	return review(ctx, e, a, assets, open)
}

// reviewable reports whether this page may present an approval. The reviewer may
// request confirmation for any tool. Direct host requests are limited to
// sandbox exceptions and single-file reads for the current conversation.
func reviewable(a app.Approval) bool {
	return requestedByReview(a) || workspaceCommand(a) || a.ExternalRead && len(a.Paths) == 1 && (a.Purpose == "read_file" || a.Purpose == "read_image")
}

// requestedByReview distinguishes a reviewer request from a sandbox exception.
func requestedByReview(a app.Approval) bool {
	return a.ReviewID != ""
}

func workspaceCommand(a app.Approval) bool {
	return a.WorkspaceEscalation && a.Purpose == "exec_command"
}

func pending(ctx context.Context, e *app.Engine, id string) (app.Approval, error) {
	if err := ctx.Err(); err != nil {
		return app.Approval{}, err
	}
	list, err := e.Approvals().Pending(ctx, "")
	if err != nil {
		return app.Approval{}, err
	}
	var match app.Approval
	for _, a := range list {
		if a.ID != id {
			continue
		}
		if match.ID != "" {
			return app.Approval{}, core.ErrConflict
		}
		match = a
	}
	if match.ID == "" {
		return app.Approval{}, core.ErrConflict
	}
	return match, nil
}

func review(ctx context.Context, e *app.Engine, a app.Approval, assets fs.FS, open func(string) error) (app.Receipt, error) {
	if !reviewable(a) || a.Version < 1 {
		return app.Receipt{}, core.ErrDenied
	}
	if requestedByReview(a) {
		// The human must be able to read the tool name and the untouched
		// arguments of this very call, which are always a JSON object.
		var probe map[string]json.RawMessage
		if a.Purpose == "" || json.Unmarshal([]byte(a.Arguments), &probe) != nil || probe == nil {
			return app.Receipt{}, core.ErrDenied
		}
	} else if a.Root == "" || !a.ExternalRead && a.Command == "" {
		return app.Receipt{}, core.ErrDenied
	}
	if assets == nil || open == nil {
		return app.Receipt{}, core.ErrInvalid
	}
	if a.Expired(time.Now()) {
		return app.Receipt{}, context.DeadlineExceeded
	}
	return serve(ctx, e, a, assets, open)
}
