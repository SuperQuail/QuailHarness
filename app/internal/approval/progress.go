package approval

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Progress describes only observed, matched tool receipts in a task frame.
// It is informational, never permission. Compaction may omit older work.
type Progress struct {
	CompletedEdits    int    `json:"completedEdits,omitempty"`
	ModifiedFiles     int    `json:"modifiedFiles,omitempty"`
	CompletedTests    int    `json:"completedTests,omitempty"`
	LastTestExitCode  *int   `json:"lastTestExitCode,omitempty"`
	CompletedBuilds   int    `json:"completedBuilds,omitempty"`
	LastBuildExitCode *int   `json:"lastBuildExitCode,omitempty"`
	Phase             string `json:"phaseHint,omitempty"`
}

func VerifiedProgress(messages []core.Message, historyLen int, runID string, current core.ToolCall) *Progress {
	if historyLen < 0 || historyLen >= len(messages) {
		return nil
	}
	pending := map[string]core.Part{}
	files := map[string]bool{}
	var progress Progress
	for _, m := range messages[historyLen:] {
		if m.RunID != "" && m.RunID != runID {
			continue
		}
		for _, p := range m.Parts {
			if p.CallID == "" {
				continue
			}
			if m.Role == "assistant" && p.Kind == "tool_call" {
				pending[p.CallID] = p
				continue
			}
			if m.Role != "tool" || p.Kind != "tool_result" {
				continue
			}
			call, ok := pending[p.CallID]
			delete(pending, p.CallID)
			if !ok || p.Tool != call.Tool {
				continue
			}
			def, ok := core.BuiltinTool(p.Tool.Name)
			if !ok || def.Ref != p.Tool {
				continue
			}
			switch p.Tool.Name {
			case "write_file", "edit_file", "edit_notebook", "apply_patch", "move_path", "delete_path":
				if p.Failed {
					continue
				}
				var in struct {
					Path, From, To string
					Baselines      map[string]json.RawMessage
				}
				if json.Unmarshal([]byte(call.Text), &in) != nil {
					continue
				}
				add := func(path string) {
					if path != "" && safePath(path) {
						files[strings.ToLower(filepath.Clean(path))] = true
					}
				}
				switch p.Tool.Name {
				case "move_path":
					add(in.From)
					add(in.To)
				case "apply_patch":
					// Model-facing calls omit host baselines. Core projects the
					// verified revision map as paths in the matching receipt.
					var receipt struct{ Paths []string }
					if json.Unmarshal([]byte(p.Text), &receipt) == nil && len(receipt.Paths) > 0 {
						for _, path := range receipt.Paths {
							add(path)
						}
					} else {
						for path := range in.Baselines {
							add(path)
						}
					}
				default:
					add(in.Path)
				}
				progress.CompletedEdits++
			case "exec_command":
				var result struct {
					ExitCode *int `json:"exit_code"`
				}
				if json.Unmarshal([]byte(p.Text), &result) != nil || result.ExitCode == nil || p.Failed && *result.ExitCode == 0 {
					continue
				}
				switch Category("exec_command", []byte(call.Text)) {
				case "test":
					progress.CompletedTests++
					progress.LastTestExitCode = result.ExitCode
				case "build":
					progress.CompletedBuilds++
					progress.LastBuildExitCode = result.ExitCode
				}
			}
		}
	}
	if progress.CompletedEdits+progress.CompletedTests+progress.CompletedBuilds == 0 {
		return nil
	}
	progress.ModifiedFiles = len(files)
	op := Classify(current.Tool.Name, current.Args)
	if op.Category == "test" || op.Category == "build" || slices.Contains(op.Steps, "test") || slices.Contains(op.Steps, "build") {
		progress.Phase = "verification"
	}
	return &progress
}
