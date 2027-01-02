package core

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// ToolPlan is a private, immutable execution copy of a model proposal. It is
// persisted before authorization. Reply.Calls and Reply.Parts remain verbatim.
type ToolPlan struct {
	Calls       []ProposedCall
	Feedback    []ToolOutput      `json:",omitempty"`
	MoveSources map[string]string `json:",omitempty"` // source revision by call ID, never part of model args
}

// HostCall is shared by authorization, dispatch and receipt lookup. Only
// move_path needs a version outside the tool's JSON argument schema.
func (p *ToolPlan) HostCall(c ProposedCall) ToolCall {
	call := ToolCall{Tool: c.Tool, Args: slices.Clone(c.Args)}
	if c.Tool.Name == "move_path" {
		call.Baseline = p.MoveSources[c.CallID]
	}
	return call
}

// Group returns the next contiguous executable prefix, or a rejected slot.
// The runner may subdivide the prefix further but never cross a rejection.
func (p *ToolPlan) Group(i int) ([]ProposedCall, ToolOutput) {
	if p.Feedback == nil {
		return p.Calls[i:], ToolOutput{}
	}
	if p.Feedback[i].CallID != "" {
		return nil, p.Feedback[i]
	}
	end := i + 1
	for end < len(p.Calls) && p.Feedback[end].CallID == "" {
		end++
	}
	return p.Calls[i:end], ToolOutput{}
}

func (p *ToolPlan) Validate(calls []ProposedCall) error {
	if p == nil || len(p.Calls) == 0 || len(p.Calls) != len(calls) || p.Feedback != nil && len(p.Feedback) != len(calls) {
		return ErrInvalid
	}
	for i, c := range p.Calls {
		if c.CallID != calls[i].CallID || c.Tool != calls[i].Tool {
			return ErrInvalid
		}
		if p.Feedback != nil && p.Feedback[i].CallID != "" {
			out := p.Feedback[i]
			if out.CallID != c.CallID || !out.Failed || !json.Valid(out.Data) {
				return ErrInvalid
			}
			continue
		}
		if c.Tool.Name == "move_path" {
			// Never replay an older unprotected move as a host call.
			if base := p.MoveSources[c.CallID]; base == "" || base == "absent" {
				return ErrDenied
			}
			if err := ValidateToolArgs(ModelTool(builtins["move_path"].def), c.Args); err != nil {
				return err
			}
		}
	}
	return nil
}

// PlanTools validates the model interface first. Every write then sees the
// same pre-batch read set. A failed write prerequisite rejects the whole
// proposal before policy, approval, locking or any other side effect.
func (v *FileVersions) PlanTools(defs []ToolDef, proposed []ProposedCall, resolve func(string) (string, error)) (*ToolPlan, error) {
	calls, feedback, err := PrepareToolBatch(defs, proposed)
	if err != nil {
		return nil, err
	}
	if v.localRoot != "" {
		for i, c := range calls {
			if feedback != nil && feedback[i].CallID != "" {
				continue
			}
			// Leave rejected paths intact for the normal denial or external
			// read broker. Never change the proposal kept in model history.
			call, err := NormalizeLocalFileCall(v.localRoot, ToolCall{Tool: c.Tool, Args: c.Args})
			if err == nil {
				calls[i].Args = call.Args
			}
		}
	}
	plan := &ToolPlan{Calls: calls, Feedback: feedback}
	if feedback != nil {
		// Only independent reads can have executable slots in a rejected batch.
		return plan, plan.Validate(proposed)
	}
	seen := map[string]bool{} // canonical path -> a write was proposed
	for i, c := range calls {
		paths, issue, err := v.bindFileCall(plan, &calls[i], resolve)
		if err != nil {
			return nil, err
		}
		write := WriteTool(c.Tool.Name)
		for _, name := range paths {
			key := strings.ToLower(v.fileKey(name))
			if key == "" {
				continue
			}
			if earlierWrite, ok := seen[key]; ok && (write || earlierWrite) && issue.CallID == "" {
				issue = fileIssue(c, "batch_dependency", name, nil)
			}
			seen[key] = write
		}
		if issue.CallID != "" {
			if plan.Feedback == nil {
				plan.Feedback = make([]ToolOutput, len(calls))
			}
			plan.Feedback[i] = issue
		}
	}
	for i, out := range plan.Feedback {
		if out.CallID == "" {
			plan.Feedback[i] = ToolOutput{CallID: calls[i].CallID, Failed: true, Data: raw(map[string]string{
				"error": "batch_skipped", "next": "A file prerequisite failed. Resubmit this call separately if still needed.",
			})}
		}
	}
	return plan, plan.Validate(proposed)
}

func (v *FileVersions) bindFileCall(plan *ToolPlan, c *ProposedCall, resolve func(string) (string, error)) ([]string, ToolOutput, error) {
	name := c.Tool.Name
	switch name {
	case "read_file", "read_image", "move_path", "write_file", "edit_file", "edit_notebook", "delete_path", "apply_patch":
	default:
		return nil, ToolOutput{}, nil
	}
	var in struct {
		Path, From, To, Patch string
		Overwrite             json.RawMessage
		Ref                   string `json:"patch_ref"`
	}
	if err := json.Unmarshal(c.Args, &in); err != nil {
		return nil, ToolOutput{}, ErrInvalid
	}
	paths := []string{in.Path}
	switch name {
	case "read_file", "read_image":
		return paths, ToolOutput{}, nil
	case "move_path":
		from, to := v.fileKey(in.From), v.fileKey(in.To)
		if in.Overwrite != nil || from == "" || to == "" || from == to {
			return nil, fileIssue(*c, "denied", in.To, nil), nil
		}
		base := v.Files[from].Version
		if base == "" || base == "absent" {
			return nil, fileIssue(*c, "read_required", in.From, nil), nil
		}
		if plan.MoveSources == nil {
			plan.MoveSources = make(map[string]string)
		}
		plan.MoveSources[c.CallID] = base
		return []string{in.From, in.To}, ToolOutput{}, nil
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return nil, ToolOutput{}, ErrInvalid
	}
	if name == "apply_patch" {
		// Resolve an authorized artifact once. Freeze its contents as inline
		// patch text, so routing cannot re-resolve it after an approval.
		var err error
		if in.Ref != "" {
			if resolve == nil || in.Patch != "" {
				err = ErrDenied
			} else {
				in.Patch, err = resolve(in.Ref)
			}
			if err == nil && v.localRoot != "" {
				in.Patch, err = localPatchPaths(v.localRoot, in.Patch)
			}
			delete(args, "patch_ref")
			args["patch"] = raw(in.Patch)
		}
		if err == nil {
			paths, err = PatchTargets(in.Patch)
		}
		if err != nil {
			if out, ok := FileToolFeedback(*c, err); ok {
				return nil, out, nil
			}
			return nil, ToolOutput{}, err
		}
		if len(paths) == 0 {
			return nil, fileIssue(*c, "invalid_patch", "", nil), nil
		}
	}
	bases := make(map[string]string, len(paths))
	for _, path := range paths {
		key := v.fileKey(path)
		if key == "" {
			return nil, fileIssue(*c, "denied", path, nil), nil
		}
		state, known := v.Files[key]
		if !known && name == "write_file" {
			// Only the executor's create-if-absent operation can create files.
			bases[path] = "absent"
			continue
		}
		if state.Version == "" || state.Version == "absent" || name == "write_file" && !state.Full {
			return nil, fileIssue(*c, "read_required", path, nil), nil
		}
		bases[path] = state.Version
	}
	switch name {
	case "write_file", "delete_path":
		args["expected_version"] = raw(bases[in.Path])
	case "edit_file", "edit_notebook":
		args["baseline"] = raw(bases[in.Path])
	case "apply_patch":
		args["baselines"] = raw(bases)
	}
	c.Args = raw(args)
	// Validate the expanded host form too, before executing any sibling.
	if err := ValidateToolArgs(builtins[name].def, c.Args); err != nil {
		if errors.Is(err, ErrLimit) {
			return nil, fileIssue(*c, "limit", in.Path, nil), nil
		}
		return nil, ToolOutput{}, err
	}
	return slices.Clone(paths), ToolOutput{}, nil
}
