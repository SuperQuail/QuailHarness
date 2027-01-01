package core

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
)

// FileVersions belongs to one trusted checkpoint, never to an Agent or a
// transcript. The owner of the turn updates it after all workers have joined.
type FileVersions struct {
	Scope   string                 `json:",omitempty"`
	Files   map[string]fileVersion `json:",omitempty"`
	Pending []pendingRead          `json:",omitempty"`

	localRoot string // Rebound from trusted task state, never from the transcript.
}

type fileVersion struct {
	Version string
	Full    bool
	Total   int
	Ranges  [][2]int `json:",omitempty"`
}

type pendingRead struct {
	CallID, Path, Version      string
	FromEnd, Start, End, Total int
}

// Bind rejects a moved checkpoint before a frozen proposal can reach policy.
// WorkspaceRef includes the version of host-provisioned workspaces. Fixed
// remote runners additionally distinguish identical paths on different nodes.
func (v *FileVersions) Bind(task, root string, workspace WorkspaceRef, runner Runner) error {
	var identity string
	if r, ok := runner.(interface{ Identity() string }); ok {
		identity = r.Identity()
	}
	key := digest(raw([]any{task, root, workspace, identity}))
	if v.Scope != "" && v.Scope != key {
		return ErrConflict
	}
	v.Scope = key
	v.localRoot = ""
	if LocalFileRunner(runner) {
		v.localRoot = root
	}
	return nil
}

// Don't resolve symlinks, inspect the current file, or use a host's casing
// rules to grant access to a different file on a remote system.
func (v *FileVersions) fileKey(name string) string {
	if !localPath(name) || !localPath(strings.ReplaceAll(name, `\`, "/")) {
		return ""
	}
	key := filepath.Clean(name)
	if key == "." {
		return ""
	}
	if v.localRoot != "" && filepath.Separator == '\\' {
		return strings.ToLower(key)
	}
	return key
}

type filePage struct {
	Path, Version string
	Content       *string
	Start         *int `json:"start_byte"`
	End           *int `json:"end_byte"`
	Total         *int `json:"total_bytes"`
	Truncated     bool
}

func (p filePage) valid() bool {
	return p.Content != nil && p.Start != nil && p.End != nil && p.Total != nil &&
		*p.Start >= 0 && *p.Start <= *p.End && *p.End <= *p.Total &&
		*p.End-*p.Start == len(*p.Content) && (*p.End > *p.Start || *p.Total == 0) &&
		!(*p.Start == 0 && *p.End == *p.Total && p.Truncated)
}

func (v *FileVersions) store(key string, state fileVersion) {
	if key == "" || state.Version == "" || state.Version == "absent" {
		return
	}
	if v.Files == nil {
		v.Files = make(map[string]fileVersion)
	}
	v.Files[key] = state
}

func (v *FileVersions) addRange(key, version string, start, end, total int) {
	s := v.Files[key]
	if s.Version != version || s.Total != total && !s.Full {
		s = fileVersion{Version: version, Total: total}
	}
	if s.Full {
		return
	}
	s.Ranges = append(s.Ranges, [2]int{start, end})
	slices.SortFunc(s.Ranges, func(a, b [2]int) int { return a[0] - b[0] })
	merged := s.Ranges[:0]
	for _, r := range s.Ranges {
		if n := len(merged); n > 0 && r[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], r[1])
		} else {
			merged = append(merged, r)
		}
	}
	s.Ranges = merged
	if len(merged) == 1 && merged[0] == [2]int{0, total} {
		s.Full, s.Ranges = true, nil
	}
	v.store(key, s)
}

// Settle uses confirmed writes immediately. For reads capture only the
// receipt identity and upper bounds, not a second copy of the file. Even a
// successful preview may be shortened again by FitContext or after restart.
func (v *FileVersions) Settle(calls []ProposedCall, outputs []ToolOutput) {
	v.Pending = nil
	for i, c := range calls {
		if i >= len(outputs) || outputs[i].Failed || outputs[i].CallID != c.CallID {
			continue
		}
		switch c.Tool.Name {
		case "read_file", "write_file", "edit_file", "edit_notebook", "apply_patch", "delete_path", "move_path":
		default:
			continue
		}
		var in struct {
			Path, From, To string
			Baselines      map[string]string
		}
		if json.Unmarshal(c.Args, &in) != nil {
			continue
		}
		key := v.fileKey(in.Path)
		data := outputs[i].Data
		switch c.Tool.Name {
		case "read_file":
			var p filePage
			if key == "" || json.Unmarshal(data, &p) != nil || p.Path != in.Path || !p.valid() || p.Version == "" || p.Version == "absent" {
				continue
			}
			v.Pending = append(v.Pending, pendingRead{c.CallID, p.Path, p.Version, len(calls) - i, *p.Start, *p.End, *p.Total})
		case "delete_path":
			delete(v.Files, key)
		case "move_path":
			delete(v.Files, v.fileKey(in.From))
			delete(v.Files, v.fileKey(in.To))
		case "apply_patch":
			var out struct{ Versions map[string]string }
			_ = json.Unmarshal(data, &out)
			for name, base := range in.Baselines {
				key := v.fileKey(name)
				prior := v.Files[key]
				delete(v.Files, key)
				v.store(key, fileVersion{Version: out.Versions[name], Full: prior.Full && prior.Version == base})
			}
		default:
			var out struct{ Path, Version string }
			prior := v.Files[key]
			delete(v.Files, key)
			if json.Unmarshal(data, &out) == nil && (out.Path == "" || out.Path == in.Path) {
				// Targeted edits never upgrade a partial read to full coverage.
				v.store(key, fileVersion{Version: out.Version, Full: c.Tool.Name == "write_file" || prior.Full})
			}
		}
	}
}

// Delivered is called only for a successful non-summary model request. Match
// the latest batch by ordinal as well as ID (IDs may repeat across turns).
func (v *FileVersions) Delivered(messages []Message) {
	end := len(messages)
	for end > 0 && messages[end-1].Role == "user" {
		end--
	}
	for _, r := range v.Pending {
		if r.FromEnd < 1 || r.FromEnd > end {
			continue
		}
		m := messages[end-r.FromEnd]
		if m.Role != "tool" || len(m.Parts) != 1 {
			continue
		}
		part := m.Parts[0]
		if part.Kind != "tool_result" || part.Failed || part.CallID != r.CallID || part.Tool.Name != "read_file" || part.Text != m.Text {
			continue
		}
		var p filePage
		if json.Unmarshal([]byte(part.Text), &p) != nil || !p.valid() || p.Path != r.Path || p.Version != "" && p.Version != r.Version ||
			*p.Start != r.Start || *p.End > r.End || *p.Total != r.Total {
			continue
		}
		v.addRange(v.fileKey(r.Path), r.Version, r.Start, *p.End, r.Total)
	}
	v.Pending = nil
}
