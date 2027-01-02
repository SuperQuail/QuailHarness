package ssh

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func rpc[T any](ctx context.Context, c *Client, q request) (T, error) {
	var v T
	err := c.call(ctx, q, &v)
	return v, err
}

// CommandShell matches the Linux workspace terminal, independent of the client's OS.
func (*Client) CommandShell(core.AccessMode) string { return "sh" }

// The service constructs the fixed, restricted read. AutomaticRead is a
// host-only flag and would be lost in a general Run RPC.
func (c *Client) ReadProjectInstructions(ctx context.Context, root string) (string, error) {
	return rpc[string](ctx, c, request{Method: "project-instructions", TC: &core.ToolContext{Mode: core.ReadOnly, Root: root}})
}

func (c *Client) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.ActionID == "" {
		tc.ActionID = rand.Text()
	}
	return rpc[json.RawMessage](ctx, c, request{Method: "run", TC: &tc, Escalated: tc.WorkspaceEscalated})
}

// SearchFiles sends one read-only query to the pinned service. Keystrokes
// have no action IDs or durable operation receipts.
func (c *Client) SearchFiles(ctx context.Context, tc core.ToolContext, query string) (core.FileSearchResult, error) {
	if tc.AutomaticRead || tc.WorkspaceEscalated {
		return core.FileSearchResult{}, core.ErrDenied
	}
	return rpc[core.FileSearchResult](ctx, c, request{Method: "file-search", TC: &tc, A: query})
}
func (c *Client) CheckWorkspaceCommand(ctx context.Context, tc core.ToolContext) (core.Decision, error) {
	return rpc[core.Decision](ctx, c, request{Method: "check", TC: &tc, Escalated: tc.WorkspaceEscalated})
}
func (c *Client) Reconcile(ctx context.Context, id string) (core.ToolResult, error) {
	return rpc[core.ToolResult](ctx, c, request{Method: "reconcile", A: id})
}
func (c *Client) WaitJob(ctx context.Context, id, ref string) (json.RawMessage, error) {
	return rpc[json.RawMessage](ctx, c, request{Method: "wait", A: id, B: ref})
}
func (c *Client) WorkspaceRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	return rpc[string](ctx, c, request{Method: "root", Ref: ref})
}
func (c *Client) ValidateWorkspace(ctx context.Context, ref core.WorkspaceRef) error {
	_, err := c.WorkspaceRoot(ctx, ref)
	return err
}

// GitRoot verifies the checkout at the fixed target, never on the client.
func (c *Client) GitRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	if !slices.Contains(c.meta.Capabilities, "git-read") {
		return "", core.ErrUnsupported
	}
	return rpc[string](ctx, c, request{Method: "git-root", Ref: ref})
}
func (c *Client) GitStatus(ctx context.Context, ref core.WorkspaceRef) (local.GitStatus, error) {
	return rpc[local.GitStatus](ctx, c, request{Method: "status", Ref: ref})
}
func (c *Client) GitDiff(ctx context.Context, ref core.WorkspaceRef, opts local.GitDiffOptions) (string, error) {
	return rpc[string](ctx, c, request{Method: "diff", Ref: ref, Options: opts})
}
func (c *Client) GitBranches(ctx context.Context, ref core.WorkspaceRef) ([]local.GitBranch, error) {
	return rpc[[]local.GitBranch](ctx, c, request{Method: "branches", Ref: ref})
}
func (c *Client) GitLog(ctx context.Context, ref core.WorkspaceRef, limit int) ([]local.GitCommit, error) {
	return rpc[[]local.GitCommit](ctx, c, request{Method: "log", Ref: ref, Limit: limit})
}
func (c *Client) CaptureCheckpoint(ctx context.Context, ref core.WorkspaceRef) (local.Snapshot, error) {
	return rpc[local.Snapshot](ctx, c, request{Method: "capture", Ref: ref})
}
func (c *Client) CheckpointChanges(ctx context.Context, before, after string) ([]local.Change, error) {
	return rpc[[]local.Change](ctx, c, request{Method: "changes", A: before, B: after})
}
func (c *Client) ReadCheckpoint(ctx context.Context, id, name string) ([]byte, error) {
	return rpc[[]byte](ctx, c, request{Method: "read", A: id, B: name})
}
func (c *Client) PlanBetween(ctx context.Context, before, after, current string) (local.ChangePlan, error) {
	return rpc[local.ChangePlan](ctx, c, request{Method: "between", A: before, B: after, C: current})
}
func (c *Client) PlanChange(ctx context.Context, ref core.WorkspaceRef, before, after string) (local.ChangePlan, error) {
	return rpc[local.ChangePlan](ctx, c, request{Method: "plan", Ref: ref, A: before, B: after})
}
func (c *Client) PreviewChange(ctx context.Context, p local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	return rpc[local.Snapshot](ctx, c, request{Method: "preview", Plan: &p, Resolutions: resolutions})
}
func (c *Client) ApplyChange(ctx context.Context, ref core.WorkspaceRef, p local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	return c.ApplyChangeWithID(ctx, rand.Text(), ref, p, resolutions)
}
func (c *Client) ApplyChangeWithID(ctx context.Context, id string, ref core.WorkspaceRef, p local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	return rpc[local.Snapshot](ctx, c, request{Method: "apply", A: id, Ref: ref, Plan: &p, Resolutions: resolutions})
}
func (c *Client) RecoverCheckpoints(ctx context.Context, ref core.WorkspaceRef) error {
	return c.call(ctx, request{Method: "recover", Ref: ref, A: rand.Text()}, nil)
}
func (c *Client) ChangeSets(ctx context.Context, ref core.WorkspaceRef) ([]local.ChangeSet, error) {
	return rpc[[]local.ChangeSet](ctx, c, request{Method: "sets", Ref: ref})
}
