package app

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/superquail/quailharness/core"
)

// Retain the coarse category for callers using errors.Is, and the exact
// admission rule for the model. No provider, runner or user text is public.
var (
	errChildCapacity     = fmt.Errorf("%w: child count for this run", core.ErrLimit)
	errChildConcurrency  = fmt.Errorf("%w: concurrent child count", core.ErrLimit)
	errModelStepLimit    = fmt.Errorf("%w: maximum model steps reached", core.ErrLimit)
	errParallelWorkspace = fmt.Errorf("%w: parallel writes require isolated workspaces", core.ErrDenied)
)

type toolAdvice struct {
	phase, reason, next, retry string
}

// File-specific guidance is rendered by Core. Keep a public category on the
// receipt even when the activity reader omits the full payload for size.
func publicToolReason(code string) bool {
	if _, ok := toolReasons[code]; ok {
		return true
	}
	switch code {
	case "destination_exists", "read_required", "file_changed", "invalid_text", "invalid_edit",
		"invalid_pattern", "not_directory", "invalid_cursor", "text_not_found", "patch_context_mismatch",
		"ambiguous_edit", "invalid_patch", "unsupported_patch_op", "patch_unified_header", "batch_dependency":
		return true
	}
	return false
}

// A reason code is a key into this table, never the text of an error. Only
// fixed descriptions and recovery instructions cross the model boundary.
var toolReasons = map[string]toolAdvice{
	"child_capacity":      {"delegation", "This run has reached its total child count limit.", "Use an existing child if available or complete the work in the parent. Waiting will not free a slot.", "new_run"},
	"child_concurrency":   {"delegation", "All concurrent child slots are occupied.", "Wait for an active child to finish before delegating again.", "after_child_finishes"},
	"parallel_workspace":  {"delegation", "Parallel writers require isolated workspaces.", "For inspection only, set isolation to read_only. Otherwise wait for active children to finish or use an isolated workspace provided by the host.", "after_change"},
	"review_escalation":   {"authorization", "A sandbox exception requires human approval and cannot be granted by automatic review.", "Stay inside the permitted workspace. Ask the user if a separate host permission is required.", "after_permission_change"},
	"outside_workspace":   {"authorization", "The target is outside the permitted workspace.", "Use an authorized workspace-relative path.", "after_correction"},
	"external_read":       {"authorization", "This external read is not authorized.", "Use a permitted file or request user approval.", "after_permission_change"},
	"read_only":           {"authorization", "This task is read-only.", "Use read-only tools. Ask the user before making changes.", "after_permission_change"},
	"approval_denied":     {"approval", "The user declined this operation.", "Respect the decision. Do not repeat the request without new instructions.", "do_not_retry"},
	"tool_unavailable":    {"authorization", "This tool is not available to this task.", "Choose a tool in the current task's tool list.", "after_change"},
	"tool_not_loaded":     {"authorization", "The tool has not been loaded.", "Load the authorized tool before use.", "after_change"},
	"job_tools_required":  {"authorization", "Job management tools are required for background or interactive commands.", "Use a foreground, non-interactive command if appropriate.", "after_correction"},
	"command_target":      {"authorization", "The command or job target is unavailable to this task.", "Verify the target and its ownership before proceeding.", "after_verification"},
	"commands_disabled":   {"authorization", "This task cannot run commands in its current access mode.", "Use the permitted file tools or ask the user about access.", "after_permission_change"},
	"sandbox_policy":      {"authorization", "The command exceeds the current workspace sandbox policy.", "Use an operation within the current permissions.", "after_change"},
	"sandbox_mode":        {"authorization", "Sandbox exceptions require workspace_write mode.", "Use the current permissions. Do not request an exception in this mode.", "after_permission_change"},
	"sandbox_foreground":  {"authorization", "A sandbox exception is limited to a non-interactive foreground command.", "Do not use background or tty for this request.", "after_correction"},
	"sandbox_unavailable": {"authorization", "The required workspace sandbox is unavailable.", "Use the permitted file tools or ask the user to check the sandbox.", "after_change"},
	"not_direct_child":    {"authorization", "This operation requires a direct child of the current task.", "Load agent_list via tool_search or inspect delivered reports to check child state.", "after_correction"},
	"policy_denied":       {"authorization", "The current policy does not authorize this operation.", "Stay within the granted scope. Do not repeat the same request.", "after_permission_change"},
	"access_denied":       {"execution", "The operating system denied access.", "Check the access permissions of the target and its parent directory.", "after_permission_change"},
	"missing_path":        {"execution", "A required file or directory does not exist.", "Check the program and working directory paths.", "after_correction"},
	"invalid_argument":    {"execution", "The operating system rejected an argument.", "Check the program, arguments and working directory.", "after_correction"},
	"closed":              {"execution", "A required resource is closed.", "Verify the resource is still available before continuing.", "after_verification"},
}

// Only exact built-in verdicts are classified. A custom authorizer can put
// credentials, private paths or instructions in Reason.
func denialReason(reason string) string {
	switch reason {
	case "sandbox escalation unavailable under automatic review":
		return "review_escalation"
	case "command path outside workspace", "path outside workspace":
		return "outside_workspace"
	case "external read not granted":
		return "external_read"
	case "read-only workspace":
		return "read_only"
	case "tool version unavailable", "tool not available to this task":
		return "tool_unavailable"
	case "tool not loaded":
		return "tool_not_loaded"
	case "missing job management tools":
		return "job_tools_required"
	case "command target unavailable":
		return "command_target"
	case "commands unavailable", "commands are disabled in this access mode", "commands need a runner":
		return "commands_disabled"
	case "Command is outside the permitted workspace policy.", "Host access is disabled by policy or unavailable for this command.":
		return "sandbox_policy"
	case "sandbox requests require workspace_write":
		return "sandbox_mode"
	case "only non-interactive foreground commands can be escalated":
		return "sandbox_foreground"
	case "workspace command sandbox unavailable":
		return "sandbox_unavailable"
	case "not a direct child":
		return "not_direct_child"
	}
	return "policy_denied"
}

func executionReason(err error, diagnostic *commandDiagnostic) string {
	switch {
	case errors.Is(err, errChildCapacity):
		return "child_capacity"
	case errors.Is(err, errChildConcurrency):
		return "child_concurrency"
	case errors.Is(err, errParallelWorkspace):
		return "parallel_workspace"
	case diagnostic != nil && diagnostic.Cause != "":
		return diagnostic.Cause
	}
	return ""
}

var toolFailures = map[string]toolAdvice{
	"queue_timeout":         {"queue", "The command timed out waiting for a slot or workspace lock.", commandFailureHint("queue_timeout"), "after_capacity_change"},
	"checkpoint_timeout":    {"checkpoint", "Workspace snapshot preparation timed out before launch.", commandFailureHint("checkpoint_timeout"), "after_change"},
	"checkpoint_failed":     {"checkpoint", "The runner could not prepare a workspace snapshot.", commandFailureHint("checkpoint_failed"), "after_change"},
	"shell_not_found":       {"launch", "The selected shell could not be located.", commandFailureHint("shell_not_found"), "after_correction"},
	"executable_not_found":  {"launch", "The requested executable could not be located.", commandFailureHint("executable_not_found"), "after_correction"},
	"sandbox_access_denied": {"launch", "The sandbox denied access during process startup.", commandFailureHint("sandbox_access_denied"), "after_permission_change"},
	"process_start_failed":  {"launch", "The operating system could not start the process.", commandFailureHint("process_start_failed"), "after_correction"},
	"sandbox_unavailable":   toolReasons["sandbox_unavailable"],
	approvalTimeoutCode:     {"approval", "Approval timed out. The operation was not performed.", "Continue independent steps if possible. Do not repeat this request automatically.", "do_not_retry"},
	"denied":                toolReasons["policy_denied"],
	"invalid":               {"validation", "The tool rejected its input.", "Check the current tool schema and the target state before correcting the request.", "after_correction"},
	"conflict":              {"execution", "The target state or version changed.", "Read the current state before proposing a new change.", "after_verification"},
	"not_found":             {"execution", "The requested target was not found.", "Check the target identifier or path.", "after_correction"},
	"busy":                  {"execution", "The target is busy.", "Wait for the current operation to finish.", "after_capacity_change"},
	"limit":                 {"execution", "A tool or result size limit was reached.", "Check the tool limits and narrow the request.", "after_correction"},
	"unsupported":           {"execution", "This operation is unsupported in the current environment.", "Use a supported tool or execution mode.", "after_change"},
	"budget_exceeded":       {"budget", "The task has exhausted its budget.", "Review the budget with the user before continuing.", "after_change"},
	"cancelled":             {"execution", "The operation was cancelled.", "Wait for new user instructions before taking further action.", "do_not_retry"},
	"timeout":               {"execution", "The operation timed out.", "Verify the result before considering another attempt.", "after_verification"},
	"operation_failed":      {"execution", "The tool failed without a recognized public diagnostic.", "Inspect the target state before considering a different approach.", "after_verification"},
}

// Only public execution errors can originate in a runner or an extension.
// In particular the review and approval codes belong to App alone.
func reconciledFailure(result core.ToolResult) *core.Failure {
	code := "operation_failed"
	switch result.State {
	case "Denied":
		code = "denied"
	case "Cancelled":
		code = "cancelled"
	case "Failed":
		if f := result.Failure; f != nil {
			if info, ok := toolFailures[f.Code]; ok && info.phase != "approval" && (info.phase != "authorization" || f.Code == "sandbox_unavailable") {
				code = f.Code
				if info.beforeLaunch() && len(result.Data) != 0 {
					var job jobReply
					if json.Unmarshal(result.Data, &job) != nil || job.ID != "" || job.Exit != nil || job.TimedOut || jobFinished(job.State) {
						// An exit or an active job contradicts a no-launch claim.
						// Leave the original action unresolved for verification.
						return nil
					}
				}
			}
		}
	}
	f := &core.Failure{Code: code, Reason: code}
	if original := result.Failure; original != nil && toolReasons[original.ReasonCode].phase == "execution" {
		f.ReasonCode = original.ReasonCode
	}
	return f
}

func (a toolAdvice) beforeLaunch() bool {
	return a.phase == "queue" || a.phase == "checkpoint" || a.phase == "launch" || a.phase == "approval" || a.phase == "authorization"
}

// Keep actual process output and locators separate from diagnostic prose.
// Never import an arbitrary object or its process references as feedback.
func reconciledCommandOutput(data json.RawMessage) json.RawMessage {
	var fields struct {
		Output          string   `json:"output,omitempty"`
		Stdout          string   `json:"stdout,omitempty"`
		Stderr          string   `json:"stderr,omitempty"`
		Exit            *int64   `json:"exit_code,omitempty"`
		TimedOut        bool     `json:"timed_out,omitempty"`
		Truncated       bool     `json:"truncated,omitempty"`
		StderrTruncated bool     `json:"stderr_truncated,omitempty"`
		OutputRef       string   `json:"output_ref,omitempty"`
		OutputRefs      []string `json:"output_refs,omitempty"`
	}
	if len(data) == 0 || json.Unmarshal(data, &fields) != nil {
		return nil
	}
	return raw(fields)
}

// Use the same projection for fresh and recovered calls. Failure.Reason and
// Failure.Next can contain arbitrary transport, policy or filesystem text.
func toolFailureFeedback(call core.ProposedCall, result core.ToolResult) json.RawMessage {
	f := result.Failure
	name := call.Tool.Name
	if ((name == "todo_write" && f.Code == "conflict") || name == "agent_send" || f.Code == ReviewDeniedCode || f.Code == ReviewFailedCode) && json.Valid(result.Data) {
		return result.Data
	}
	if name == "result_read" && f.Code == "denied" {
		// Do not distinguish a missing locator from another task's receipt.
		return raw(map[string]string{"error": "denied"})
	}
	info := map[string]any{}
	if (name == "exec_command" || name == "job_output") && (result.State == "Failed" || result.State == "Cancelled") {
		_ = json.Unmarshal(reconciledCommandOutput(result.Data), &info)
	}
	advice, known := toolFailures[f.Code]
	code := f.Code
	if !known {
		if next := publicReasonNext(code); next != "" {
			advice = toolAdvice{"delegation", "The child task could not proceed.", next, "after_verification"}
		} else {
			code = "operation_failed"
			advice = toolFailures[code]
		}
	}
	info["error"] = code
	detail, specific := toolReasons[f.ReasonCode]
	if issue, ok := fileReceiptFeedback(call, result); ok {
		if !specific {
			return issue.Data
		}
		_ = json.Unmarshal(issue.Data, &info)
	}
	if specific {
		info["reason_code"] = f.ReasonCode
		if detail.phase == "execution" && (advice.phase == "checkpoint" || advice.phase == "launch") {
			detail.phase = advice.phase
			detail.reason = advice.reason + " " + detail.reason
		}
		advice = detail
	}
	info["phase"], info["reason"], info["next"], info["retry"] = advice.phase, advice.reason, advice.next, advice.retry
	if name == "exec_command" && advice.beforeLaunch() && (code != "denied" || specific) {
		info["started"] = false
	}
	return raw(info)
}
