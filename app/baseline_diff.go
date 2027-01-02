package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type baselineSnapshots interface {
	CaptureCheckpoint(context.Context, core.WorkspaceRef) (local.Snapshot, error)
	CheckpointChanges(context.Context, string, string) ([]local.Change, error)
	ReadCheckpoint(context.Context, string, string) ([]byte, error)
}

// Compare working files after replay, independently of later staging or commits.
// Only changes are returned. Snapshot identifiers are never model capabilities.
func (e *Engine) baselineDiff(ctx context.Context, t taskRow) (json.RawMessage, error) {
	r, ok := e.worktrees.(baselineSnapshots)
	if !ok {
		return nil, core.ErrUnsupported
	}
	after, err := r.CaptureCheckpoint(ctx, t.Workspace)
	if err != nil {
		return nil, err
	}
	changes, err := r.CheckpointChanges(ctx, t.InitialSnapshot, after.ID)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	for _, c := range changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fmt.Fprintf(&out, "%s %q (%o -> %o)\n", c.Kind, c.Path, c.BeforeMode, c.AfterMode)
		if out.Len() > core.MaxToolBytes {
			return nil, core.ErrLimit
		}
		if c.Before == c.After || c.Before == "dir" || c.After == "dir" {
			continue
		}
		var before, current []byte
		if c.Before != "" {
			before, err = r.ReadCheckpoint(ctx, t.InitialSnapshot, c.Path)
			if err != nil {
				return nil, err
			}
		}
		if c.After != "" {
			current, err = r.ReadCheckpoint(ctx, after.ID, c.Path)
			if err != nil {
				return nil, err
			}
		}
		if !utf8.Valid(before) || !utf8.Valid(current) || bytes.IndexByte(before, 0) >= 0 || bytes.IndexByte(current, 0) >= 0 {
			out.WriteString("Binary files differ\n")
			continue
		}
		if len(before)+len(current) > core.MaxToolBytes {
			return nil, core.ErrLimit
		}
		writeBaselineHunk(&out, string(before), string(current))
		if out.Len() > core.MaxToolBytes {
			return nil, core.ErrLimit
		}
	}
	return json.Marshal(map[string]string{"comparison": "after_baseline_replay", "diff": out.String()})
}

// One contiguous hunk keeps the comparison linear even for repeated lines.
func writeBaselineHunk(out *strings.Builder, before, after string) {
	a, b := strings.SplitAfter(before, "\n"), strings.SplitAfter(after, "\n")
	if a[len(a)-1] == "" {
		a = a[:len(a)-1]
	}
	if b[len(b)-1] == "" {
		b = b[:len(b)-1]
	}
	line := 1
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		line++
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	fmt.Fprintf(out, "@@ -%d,%d +%d,%d @@\n", line, len(a), line, len(b))
	for i, lines := range [][]string{a, b} {
		for _, s := range lines {
			out.WriteByte("-+"[i])
			out.WriteString(s)
			if !strings.HasSuffix(s, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
}
