// Package toolset describes immutable sets of built-in tool candidates.
// Selecting a candidate grants no permissions and starts no executors.
package toolset

import (
	"slices"

	"github.com/superquail/quailharness/internal/toolselection"
)

type Group = toolselection.Group
type Set = toolselection.Set[catalog]

type catalog struct{}

func (catalog) Known(name string) bool               { return Known(name) }
func (catalog) Members(group Group) ([]string, bool) { names, ok := members[group]; return names, ok }

const (
	Files      Group = "files"
	Edits      Group = "edits"
	FileOps    Group = "file_ops"
	Commands   Group = "commands"
	Jobs       Group = "jobs"
	ResultRead Group = "result_read"
	Skills     Group = "skills"
	Discovery  Group = "discovery"
	Questions  Group = "questions"
)

var members = map[Group][]string{
	Files:      {"list_dir", "read_file", "read_image", "glob", "grep"},
	Edits:      {"write_file", "edit_file", "apply_patch"},
	FileOps:    {"move_path", "delete_path", "edit_notebook"},
	Commands:   {"exec_command"},
	Jobs:       {"job_list", "job_output", "job_input", "job_stop"},
	ResultRead: {"result_read"},
	Skills:     {"skill_load", "skill_list", "skill_search"},
	Discovery:  {"tool_search"},
	Questions:  {"ask_user"},
}

// Known reports whether the name is reserved by Core.
func Known(name string) bool {
	for _, names := range members {
		if slices.Contains(names, name) {
			return true
		}
	}
	return false
}

func None() Set              { return toolselection.None[catalog]() }
func ReadOnly() Set          { return Of(Files) }
func Editor() Set            { return Of(Files, Edits) }
func Coding() Set            { return Of(Files, Edits, Commands) }
func Of(groups ...Group) Set { return None().With(groups...) }

func Only(names ...string) Set { return toolselection.Only[catalog](names...) }
