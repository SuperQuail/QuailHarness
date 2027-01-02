// Package toolset selects App and Core candidates for managed sessions.
// Selection grants no authority and does not start an executor.
package toolset

import (
	"slices"

	coretools "github.com/superquail/quailharness/core/toolset"
	"github.com/superquail/quailharness/internal/toolselection"
)

type Group = toolselection.Group
type Set = toolselection.Set[catalog]

type catalog struct{}

func (catalog) Known(name string) bool { return Known(name) }
func (catalog) Members(group Group) ([]string, bool) {
	if names, ok := members[group]; ok {
		return names, true
	}
	set := coretools.Of(group)
	return set.Names(), set.Validate() == nil
}

const (
	Files                 = coretools.Files
	Edits                 = coretools.Edits
	FileOps               = coretools.FileOps
	Commands              = coretools.Commands
	Jobs                  = coretools.Jobs
	ResultRead            = coretools.ResultRead
	Skills                = coretools.Skills
	Discovery             = coretools.Discovery
	Questions             = coretools.Questions
	Todo            Group = "todo"
	Tasks           Group = "tasks"
	Delegation      Group = "delegation"
	ChildReport     Group = "child_report"
	MemoryRead      Group = "memory_read"
	MemoryWrite     Group = "memory_write"
	ArtifactRead    Group = "artifact_read"
	ArtifactPublish Group = "artifact_publish"
)

var members = map[Group][]string{
	Todo:            {"todo_list", "todo_write"},
	Tasks:           {"task_create", "task_list", "task_update"},
	Delegation:      {"agent_spawn", "agent_send", "agent_wait", "agent_interrupt", "agent_list", "agent_models", "agent_handoff"},
	ChildReport:     {"agent_progress", "agent_result"},
	MemoryRead:      {"memory_search", "memory_read"},
	MemoryWrite:     {"memory_save", "memory_update", "memory_forget"},
	ArtifactRead:    {"artifact_read", "artifact_list"},
	ArtifactPublish: {"artifact_publish"},
}

// Known reports whether the name is a built-in candidate for managed sessions.
func Known(name string) bool {
	for _, names := range members {
		if slices.Contains(names, name) {
			return true
		}
	}
	return coretools.Known(name)
}

func None() Set              { return toolselection.None[catalog]() }
func ReadOnly() Set          { return Of(Files) }
func Editor() Set            { return Of(Files, Edits) }
func Coding() Set            { return Of(Files, Edits, Commands) }
func Coordinator() Set       { return Of(Tasks, Delegation, Discovery) }
func Reviewer() Set          { return Of(Files, ArtifactRead, ChildReport, Discovery) }
func Of(groups ...Group) Set { return None().With(groups...) }

func Only(names ...string) Set { return toolselection.Only[catalog](names...) }
