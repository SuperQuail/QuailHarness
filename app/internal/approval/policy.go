package approval

import (
	"encoding/json"

	"github.com/superquail/quailharness/core"
)

type Route uint8

const (
	Review Route = iota
	Direct
	WorkspaceRead
	LocalQuery
	JobOutput
)

// RouteFor applies only to the host's exact built-in implementation. Core's
// hard limits, visibility checks, and any host confirmation always precede it.
func RouteFor(call core.ToolCall, externalCatalog bool) Route {
	switch call.Tool.Name {
	case "agent_wait", "agent_list", "task_list", "job_list", "todo_list", "todo_write":
		return Direct
	case "tool_search":
		var args struct {
			Query  string
			Select *core.ToolRef
		}
		if !externalCatalog && json.Unmarshal(call.Args, &args) == nil && args.Query != "" && args.Select == nil {
			return Direct
		}
	case "read_file", "read_image", "grep", "glob", "list_dir":
		return WorkspaceRead
	case "exec_command":
		return LocalQuery
	case "job_output":
		return JobOutput
	}
	return Review
}

// Job output is directly readable only for a launch reviewed and dispatched
// in this task under the same instructions and policy.
func SameJob(rv ApprovalReview, taskID, runID, callID, policy string, revision, instruction int64, mode core.AccessMode) bool {
	return rv.ConsumedAt != nil && rv.FailureReason == "" && (rv.Decision == "allow" || rv.Decision == "ask") &&
		rv.Tool.Name == "exec_command" && rv.CallID == callID && rv.RunID == runID && rv.TaskID == taskID &&
		rv.PolicyID == policy && rv.PolicyRevision == revision && rv.PolicyVersion == PolicyVersion && rv.InstructionVersion == instruction && rv.Mode == mode
}
