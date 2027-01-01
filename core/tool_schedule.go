package core

import (
	"encoding/json"
	"path"
	"strings"
)

// ToolBatchSize returns the length of the next contiguous group of independent
// calls. It is a scheduling hint, never a substitute for ValidateToolBatch,
// individual authorization, or the runner's workspace and concurrency guards.
func ToolBatchSize(calls []ProposedCall) int {
	if len(calls) < 2 {
		return len(calls)
	}
	const maxBatch = 16
	var category string
	var targets []string
	for i, call := range calls[:min(len(calls), maxBatch)] {
		kind, paths := schedulingTargets(call)
		if kind == "" || i > 0 && kind != category {
			return max(1, i)
		}
		category = kind
		for _, p := range paths {
			for _, other := range targets {
				if p == other || descendant(p, other) || descendant(other, p) {
					return max(1, i)
				}
			}
			targets = append(targets, p)
		}
	}
	return min(len(calls), maxBatch)
}

func descendant(name, parent string) bool {
	return len(name) > len(parent) && name[len(parent)] == '/' && strings.HasPrefix(name, parent)
}

func schedulingTargets(c ProposedCall) (string, []string) {
	spec, ok := builtins[c.Tool.Name]
	if !ok || c.Tool.Version != "" && c.Tool != spec.def.Ref || len(c.Args) > MaxToolBytes {
		return "", nil
	}
	switch c.Tool.Name {
	case "list_dir", "read_file", "read_image", "grep", "glob":
		return "read", nil
	case "write_file", "edit_file", "edit_notebook", "delete_path", "move_path", "apply_patch":
		var in struct {
			Path, From, To string
			Baselines      map[string]string
		}
		if json.Unmarshal(c.Args, &in) != nil {
			return "", nil
		}
		paths := []string{in.Path}
		switch c.Tool.Name {
		case "move_path":
			paths = []string{in.From, in.To}
		case "apply_patch":
			// Local patch application requires the exact target set before
			// the first write, including patches resolved from an artifact.
			if len(in.Baselines) == 0 || len(in.Baselines) > 64 {
				return "", nil
			}
			paths = nil
			for name := range in.Baselines {
				paths = append(paths, name)
			}
		}
		for i, name := range paths {
			// Conservatively handle both path separators and case-insensitive
			// hosts. Physical aliases are checked by the execution layer.
			name = strings.ReplaceAll(name, "\\", "/")
			if !localPath(name) {
				return "", nil
			}
			name = path.Clean(name)
			if name == "." {
				return "", nil
			}
			for _, part := range strings.Split(name, "/") {
				if strings.TrimRight(part, ". ") != part {
					return "", nil
				}
			}
			paths[i] = strings.ToLower(name)
		}
		return "write", paths
	}
	return "", nil
}
