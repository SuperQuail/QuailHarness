package approval

import (
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

type EvidenceJob struct {
	SameTask       bool   `json:"sameTask"`
	Reviewed       bool   `json:"reviewed"`
	Interactive    bool   `json:"interactive"`
	Remote         bool   `json:"remote"`
	State          string `json:"state"`
	ExitCode       *int64 `json:"exitCode,omitempty"`
	LaunchCategory string `json:"launchCategory"`
}

type Evidence struct {
	Progress         *Progress         `json:"progress,omitempty"`
	PreviousProgress *Progress         `json:"resumedProgress,omitempty"`
	Job              *EvidenceJob      `json:"job,omitempty"`
	Revision         int64             `json:"instructionRevision"`
	Operation        *Operation        `json:"operation,omitempty"`
	Related          []Detail          `json:"related,omitempty"`
	Inspection       Inspection        `json:"inspection"`
	Previous         *Precedent        `json:"previous,omitempty"`
	PolicyVersion    string            `json:"policyVersion"`
	Root             string            `json:"root"`
	Workspace        core.WorkspaceRef `json:"workspace"`
	Scope            string            `json:"scope"`
	Mode             core.AccessMode   `json:"mode"`
	Task             EvidenceTask      `json:"task"`
	Users            EvidenceUsers     `json:"users"`
	History          EvidenceHistory   `json:"history"`
	Tool             EvidenceTool      `json:"tool"`
	Args             json.RawMessage   `json:"args"`
	Truncated        []string          `json:"truncated,omitempty"`
	Unavailable      []string          `json:"unavailable,omitempty"`
}

type EvidenceTask struct {
	Goal     string   `json:"goal"`
	Criteria []string `json:"criteria,omitempty"`
	Role     string   `json:"role,omitempty"`
}

type EvidenceUsers struct {
	Context   *TaskContext   `json:"context,omitempty"`
	Available bool           `json:"available"`
	Omitted   int            `json:"omitted"`
	Items     []EvidenceUser `json:"items"`
}

type EvidenceUser struct {
	RunID         string `json:"runId,omitempty"`
	Seq           int64  `json:"seq,omitempty"`
	Source        string `json:"source"`
	PlanReference string `json:"planReference,omitempty"`
	Text          string `json:"text"`
	Truncated     bool   `json:"truncated,omitempty"`
}

type EvidenceHistory struct {
	Available bool           `json:"available"`
	Total     int            `json:"total"`
	Omitted   int            `json:"omitted"`
	Items     []EvidenceCall `json:"items"`
}

type EvidenceCall struct {
	Relation          string `json:"relation,omitempty"`
	Category          string `json:"category,omitempty"`
	ExitCode          *int   `json:"exitCode,omitempty"`
	Tool              string `json:"tool"`
	Version           string `json:"version,omitempty"`
	Target            string `json:"target,omitempty"`
	ArgsDigest        string `json:"argsDigest"`
	Failed            bool   `json:"failed"`
	ResultUnavailable bool   `json:"resultUnavailable,omitempty"`
}

type EvidenceTool struct {
	Name                 string          `json:"name"`
	Version              string          `json:"version"`
	Description          string          `json:"description"`
	DescriptionTruncated bool            `json:"descriptionTruncated,omitempty"`
	Schema               json.RawMessage `json:"schema"`
	SchemaTruncated      bool            `json:"schemaTruncated,omitempty"`
}

func Note(list *[]string, value string) {
	if !slices.Contains(*list, value) {
		*list = append(*list, value)
	}
}

// Clip bounds optional evidence without splitting a UTF-8
// sequence. A truncated value carries an explicit marker.
func Clip(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	if limit <= len(TruncatedMarker) {
		return TruncatedMarker[:limit], true
	}
	cut := limit - len(TruncatedMarker)
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut] + TruncatedMarker, true
}

func Build(ev Evidence, def core.ToolDef) (Prompt, error) {
	if goal, truncated := Clip(ev.Task.Goal, GoalBytes); truncated {
		ev.Task.Goal = goal
		Note(&ev.Truncated, "task.goal")
	}
	for i := range ev.Task.Criteria {
		if criterion, truncated := Clip(ev.Task.Criteria[i], Criterion); truncated {
			ev.Task.Criteria[i] = criterion
			Note(&ev.Truncated, "task.criteria")
		}
	}

	ev.Tool = EvidenceTool{Name: def.Ref.Name, Version: def.Ref.Version, Description: def.Description}
	if description, truncated := Clip(def.Description, Description); truncated {
		ev.Tool.Description = description
		ev.Tool.DescriptionTruncated = true
		Note(&ev.Truncated, "tool.description")
	}
	switch {
	case len(def.Schema) == 0:
		ev.Tool.Schema = raw(map[string]any{})
	case !json.Valid(def.Schema):
		ev.Tool.Schema = raw(map[string]any{"unavailable": true})
		ev.Tool.SchemaTruncated = true
		Note(&ev.Unavailable, "tool.schema")
	case len(def.Schema) > Schema:
		ev.Tool.Schema = raw(map[string]any{"truncated": true, "bytes": len(def.Schema)})
		ev.Tool.SchemaTruncated = true
		Note(&ev.Truncated, "tool.schema")
	default:
		ev.Tool.Schema = slices.Clone(def.Schema)
	}

	return encode(ev)
}

func encode(ev Evidence) (Prompt, error) {
	var p Prompt
	for {
		data, err := json.Marshal(ev)
		if err != nil {
			return p, err
		}
		if len(data) <= EvidenceBytes {
			p.set(data)
			return p, nil
		}
		if !trimEvidence(&ev) {
			return p, ErrInputBudget
		}
	}
}

// History keeps metadata, never raw arguments or tool output. The host can
// supply a filtered path hint for a successful, matched local read.
func History(messages []core.Message, current core.ToolCall, readTarget func(core.Part) string) EvidenceHistory {
	h := EvidenceHistory{Available: true}
	focus := Classify(current.Tool.Name, current.Args)
	currentDigest := digest(current.Args)
	var items []EvidenceCall
	type pending struct {
		index int
		call  core.Part
	}
	index := map[string]pending{}
	for _, m := range messages {
		for _, p := range m.Parts {
			switch p.Kind {
			case "tool_call":
				op := Classify(p.Tool.Name, []byte(p.Text))
				call := EvidenceCall{
					Tool: p.Tool.Name, Version: p.Tool.Version,
					Category: op.Category, ArgsDigest: digest([]byte(p.Text)), ResultUnavailable: true,
				}
				if p.Tool == current.Tool && call.ArgsDigest == currentDigest {
					call.Relation = "same_request"
				} else if sameTarget(focus, op) {
					call.Relation = "same_target"
				}
				items = append(items, call)
				if p.CallID != "" {
					entry := pending{index: len(items) - 1}
					if m.Role == "assistant" && op.Category == ReadOnly {
						entry.call = p
					}
					index[p.CallID] = entry
				}
			case "tool_result":
				if entry, ok := index[p.CallID]; ok {
					delete(index, p.CallID)
					i := entry.index
					if readTarget != nil && m.Role == "tool" && !p.Failed && entry.call.Tool == p.Tool && entry.call.Kind == "tool_call" {
						items[i].Target = readTarget(entry.call)
					}
					if items[i].Tool == "exec_command" || items[i].Tool == "job_output" {
						var result struct {
							ExitCode *int `json:"exit_code"`
						}
						if json.Unmarshal([]byte(p.Text), &result) == nil {
							items[i].ExitCode = result.ExitCode
						}
					}
					items[i].Failed = p.Failed
					items[i].ResultUnavailable = false
				}
			}
		}
	}
	h.Total = len(items)
	if len(items) > HistoryLimit {
		h.Omitted = len(items) - HistoryLimit
		// Reserve up to three slots for related calls, then fill the rest
		// from the newest exchanges. Keep the selected items chronological.
		keep := make(map[int]bool)
		for i := len(items) - 1; i >= 0 && len(keep) < 3; i-- {
			if items[i].Relation != "" {
				keep[i] = true
			}
		}
		for i := len(items) - 1; len(keep) < HistoryLimit; i-- {
			keep[i] = true
		}
		selected := make([]EvidenceCall, 0, HistoryLimit)
		for i, item := range items {
			if keep[i] {
				selected = append(selected, item)
			}
		}
		items = selected
	}
	h.Items = items
	return h
}

func sameTarget(current, past Operation) bool {
	if len(current.Targets) == 0 || current.Category != past.Category {
		return false
	}
	// A module or manifest alone is not a specific test target.
	for _, probe := range current.Probes {
		if probe.Kind != "module" && slices.Contains(past.Probes, probe) {
			return true
		}
	}
	if len(current.Probes) == 0 {
		return slices.Equal(current.Targets, past.Targets)
	}
	return len(current.Targets) > 1 && slices.Equal(current.Targets, past.Targets) && slices.Equal(current.Probes, past.Probes)
}

// trimEvidence drops or shortens optional evidence until the JSON
// fits. The current arguments and the user constraints are never touched:
// if both cannot fit, the review fails with input_budget instead.
func trimEvidence(ev *Evidence) bool {
	if len(ev.History.Items) > 0 {
		ev.History.Items = ev.History.Items[1:]
		ev.History.Omitted++
		Note(&ev.Truncated, "history")
		return true
	}
	if ev.Progress != nil || ev.PreviousProgress != nil {
		ev.Progress = nil
		ev.PreviousProgress = nil
		Note(&ev.Truncated, "progress")
		return true
	}
	if ev.Job != nil {
		ev.Job = nil
		Note(&ev.Truncated, "job")
		return true
	}
	if ev.Operation != nil {
		ev.Operation = nil
		Note(&ev.Truncated, "operation")
		return true
	}
	if len(ev.Task.Criteria) > 0 {
		ev.Task.Criteria = ev.Task.Criteria[:len(ev.Task.Criteria)-1]
		Note(&ev.Truncated, "task.criteria")
		return true
	}
	if ev.Task.Goal != "" {
		if len(ev.Task.Goal) > 256 {
			ev.Task.Goal, _ = Clip(ev.Task.Goal, len(ev.Task.Goal)/2)
		} else {
			ev.Task.Goal = ""
		}
		Note(&ev.Truncated, "task.goal")
		return true
	}
	if ev.Tool.Description != "" {
		ev.Tool.Description = ""
		ev.Tool.DescriptionTruncated = true
		Note(&ev.Truncated, "tool.description")
		return true
	}
	if !ev.Tool.SchemaTruncated {
		ev.Tool.Schema = raw(map[string]any{"truncated": true})
		ev.Tool.SchemaTruncated = true
		Note(&ev.Truncated, "tool.schema")
		return true
	}
	// User constraints are required evidence. They are never dropped to
	// satisfy the byte budget; overflow becomes an input_budget failure.
	return false
}
