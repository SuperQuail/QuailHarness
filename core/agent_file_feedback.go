package core

import (
	"context"
	"encoding/json"
	"errors"
)

// Error text, suggested actions and paths supplied by a runner are untrusted.
// Only fixed hints and bounded numeric diagnostics may leave the host.
var fileHints = map[string]struct{ reason, next string }{
	"destination_exists":     {"The destination already exists.", "Choose a new destination."},
	"read_required":          {"The current file contents or revision have not been verified.", "Read the file first. To replace it, read every page or use a targeted edit."},
	"file_changed":           {"The file has changed since it was read.", "Read the file again and revise the change."},
	"not_found":              {"The file or directory was not found.", "Check the file path and read the target again."},
	"invalid_text":           {"The text is not valid UTF-8 or contains a NUL byte.", "Choose UTF-8 text without NUL bytes."},
	"invalid_edit":           {"The edit is empty or contains invalid text.", "Supply nonempty old text and valid UTF-8 without NUL bytes."},
	"invalid_pattern":        {"The search pattern is invalid.", "Check the pattern syntax and escaping."},
	"not_directory":          {"The target is not a directory.", "Set path to a directory."},
	"invalid_cursor":         {"The cursor does not match the requested path or range.", "Pass next as cursor with the same path and range."},
	"text_not_found":         {"The requested text does not match the current file.", "Read the affected lines and use their exact text and indentation."},
	"patch_context_mismatch": {"The hunk context differs from the current file.", "Read the affected lines and update the hunk context."},
	"ambiguous_edit":         {"More than one range matches the requested edit.", "Include enough surrounding lines to match exactly once."},
	"invalid_patch":          {"The patch format or target is invalid.", "Check the patch headers, target paths and hunk prefixes."},
	"denied":                 {"Access to this file operation was denied.", "Stay within the permitted workspace."},
	"invalid":                {"The file operation is invalid.", "Check the path, requested range and file format."},
	"limit":                  {"The file operation exceeds a tool limit.", "Request a smaller range or split the change."},
	"unsupported":            {"This file operation is unsupported.", "Use a supported file operation."},
	"batch_dependency":       {"Another change in this batch affects the same target.", "Submit dependent changes separately after checking the previous result."},
}

func fileIssue(c ProposedCall, code, path string, detail *FileToolError) ToolOutput {
	hint := fileHints[code]
	body := map[string]any{"error": code, "reason": hint.reason, "next": hint.next, "phase": "execution", "retry": "after_correction"}
	switch code {
	case "denied":
		body["phase"], body["retry"] = "authorization", "after_permission_change"
	case "read_required", "file_changed", "batch_dependency", "ambiguous_edit", "text_not_found", "patch_context_mismatch":
		body["retry"] = "after_verification"
	case "invalid_text", "invalid_edit", "invalid_pattern", "invalid_patch", "invalid_cursor", "invalid":
		body["phase"] = "validation"
	}
	if c.Tool.Name == "move_path" && code == "read_required" {
		body["next"] = "Read the source first."
	}
	if path != "" && len(path) <= 1024 {
		body["path"] = path
	}
	if detail != nil {
		if detail.Index > 0 {
			body["index"] = detail.Index
		}
		if detail.Matches > 0 {
			body["matches"] = detail.Matches
		}
		var lines []int
		for _, line := range detail.Lines[:min(len(detail.Lines), 8)] {
			if line > 0 {
				lines = append(lines, line)
			}
		}
		if len(lines) > 0 {
			body["lines"] = lines
		}
	}
	return ToolOutput{CallID: c.CallID, Failed: true, Data: raw(body)}
}

// FileToolFeedback maps only known file failures to recoverable model output.
// Cancellation, unknown outcomes and arbitrary infrastructure errors stay fatal.
func FileToolFeedback(c ProposedCall, err error) (ToolOutput, bool) {
	switch c.Tool.Name {
	case "read_file", "read_image", "write_file", "edit_file", "edit_notebook", "delete_path", "apply_patch", "move_path", "list_dir", "grep", "glob":
	default:
		return ToolOutput{}, false
	}
	if err == nil || errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ToolOutput{}, false
	}
	var issue *FileToolError
	var in struct {
		Path, From, To string
		Baselines      map[string]string
		Expected       string `json:"expected_version"`
	}
	_ = json.Unmarshal(c.Args, &in)
	code, path := "", in.Path
	if errors.As(err, &issue) && issue != nil {
		if _, known := fileHints[issue.Code]; known {
			code = issue.Code
		} else if issue.Code == "version_required" {
			code = "read_required"
		}
		if _, known := in.Baselines[issue.Path]; known {
			path = issue.Path
		}
	}
	if code == "" {
		switch {
		case errors.Is(err, ErrDenied):
			code = "denied"
		case errors.Is(err, ErrVersionRequired):
			code = "read_required"
		case c.Tool.Name == "move_path" && err == ErrConflict:
			// Link refused a pre-existing destination. A stale source has
			// a typed file_changed error and was handled above.
			code = "destination_exists"
		case errors.Is(err, ErrConflict):
			code = "file_changed"
		case errors.Is(err, ErrNotFound):
			code = "not_found"
		case errors.Is(err, ErrInvalid) && c.Tool.Name == "apply_patch":
			code = "invalid_patch"
		case errors.Is(err, ErrInvalid):
			code = "invalid"
		case errors.Is(err, ErrLimit):
			code = "limit"
		case errors.Is(err, ErrUnsupported):
			code = "unsupported"
		default:
			return ToolOutput{}, false
		}
	}
	if c.Tool.Name == "write_file" && in.Expected == "absent" && errors.Is(err, ErrConflict) {
		code = "read_required"
	}
	if c.Tool.Name == "move_path" {
		path = in.From
		if code == "destination_exists" {
			path = in.To
		}
	}
	return fileIssue(c, code, path, issue), true
}
