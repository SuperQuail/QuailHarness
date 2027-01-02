package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

type commandArgs struct {
	Argv                []string
	Command, CWD, Shell string
	Timeout             int `json:"timeout_ms"`
	Wait                int `json:"wait_ms"`
	Background, TTY     bool
	Parallel            *bool
	SandboxPermissions  string `json:"sandbox_permissions"`
	Justification       string `json:"justification"`
}

// CommandToolForShell narrows a built-in definition for a model request.
// The shell is recorded in the tool arguments, so approval and dispatch
// never need to re-read a mutable preference. Empty keeps portable shells,
// while "none" means only literal executable arguments are available.
func CommandToolForShell(def ToolDef, shell string) ToolDef {
	return commandToolForShell(def, shell, nil)
}

type shellSandbox interface {
	SandboxShell(shell string, tty bool) bool
}

// CommandToolForRunner resolves the current preference once, while preparing
// the model request. A sandbox probe can launch a fixed test command, so it
// belongs here, never in the preflight or an approval transaction.
func CommandToolForRunner(def ToolDef, mode AccessMode, runner Runner) ToolDef {
	if def.Ref.Name != "exec_command" {
		return def
	}
	var shell string
	if r, ok := runner.(interface{ CommandShell(AccessMode) string }); ok {
		shell = r.CommandShell(mode)
	}
	var sandbox shellSandbox
	if mode == WorkspaceWrite {
		sandbox, _ = runner.(shellSandbox)
	}
	return commandToolForShell(def, shell, sandbox)
}

func commandToolForShell(def ToolDef, shell string, sandbox shellSandbox) ToolDef {
	if def.Ref.Name != "exec_command" {
		return def
	}
	var schema map[string]any
	if json.Unmarshal(def.Schema, &schema) != nil {
		return def
	}
	props, _ := schema["properties"].(map[string]any)
	forms, _ := schema["oneOf"].([]any)
	if len(forms) != 2 {
		return def
	}
	form, _ := forms[1].(map[string]any)
	script, _ := form["properties"].(map[string]any)
	field, _ := props["shell"].(map[string]any)
	required, _ := script["shell"].(map[string]any)
	if field == nil || required == nil {
		return def
	}
	syntax := map[string]string{
		"sh":         "POSIX sh",
		"bash":       "Bash",
		"git-bash":   "Git Bash on Windows",
		"wsl":        "Bash in WSL (Linux paths)",
		"pwsh":       "PowerShell 7",
		"powershell": "Windows PowerShell 5.1",
	}
	if shell != "" && syntax[shell] == "" {
		delete(props, "command")
		delete(schema, "oneOf")
		schema["required"] = []string{"argv"}
		field["enum"] = []string{"none"}
		field["description"] = "Omit for argv."
		def.Description = "Script interpreter unavailable. Use argv. A nonzero exit_code means failure."
		if props["sandbox_permissions"] != nil {
			def.Description += escalationGuidance
		}
	} else {
		names := []string{"bash", "sh", "powershell", "pwsh"}
		if shell != "" {
			// The script default belongs only to this turn's script branch. A
			// provider applying defaults must never attach a shell to argv.
			form["required"] = []string{"command"}
			required["default"] = shell
			field["description"] = "Omit for the default interpreter or argv."
			def.Description += " Scripts default to " + syntax[shell] + "."
			if shell != "sh" && shell != "bash" {
				names = []string{shell}
				// Direct executable calls have independent sandbox requirements.
				if sandbox != nil || shell == "wsl" && props["sandbox_permissions"] != nil {
					if props["background"] != nil && (shell == "wsl" || !sandbox.SandboxShell(shell, false)) {
						script["background"] = map[string]any{"const": false}
						def.Description += " Scripts must run in the foreground."
					}
					if props["tty"] != nil && (shell == "wsl" || !sandbox.SandboxShell(shell, true)) {
						script["tty"] = map[string]any{"const": false}
						def.Description += " No script TTY."
					}
				}
			}
		}
		field["enum"] = append([]string{"none"}, names...)
		required["enum"] = names
	}
	if props["background"] != nil {
		def.Description += " For Running, follow job_id with job_output until finished."
	}
	def.Schema = raw(schema)
	return def
}

// BindCommandShell validates the original arguments against the exact definition
// sent to the model. Pin its default before checkpointing, preflight or approval.
// Explicit shells and argv retain their original argument bytes.
func BindCommandShell(def ToolDef, args json.RawMessage) (json.RawMessage, error) {
	if def.Ref != builtins["exec_command"].def.Ref {
		return nil, ErrInvalid
	}
	if err := ValidateToolArgs(def, args); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return nil, ErrInvalid
	}
	if fields["command"] == nil || fields["shell"] != nil {
		return args, nil
	}
	var schema struct {
		OneOf []struct {
			Properties struct{ Shell struct{ Default string } }
		}
	}
	if json.Unmarshal(def.Schema, &schema) != nil || len(schema.OneOf) != 2 {
		return nil, ErrInvalid
	}
	shell := schema.OneOf[1].Properties.Shell.Default
	if shell == "" || shell == "none" {
		return nil, ErrInvalid
	}
	fields["shell"] = raw(shell)
	bound := raw(fields)
	if err := ValidateToolArgs(def, bound); err != nil {
		return nil, err
	}
	return bound, nil
}

// At dispatch only, the host may have bound the job to a process generation.
// Keep the model schema closed and validate the original keys before decoding.
func validateJobInput(args json.RawMessage) error {
	if len(args) > MaxToolBytes {
		return ErrLimit
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(args) || json.Unmarshal(args, &fields) != nil || !uniqueToolKeys(json.NewDecoder(bytes.NewReader(args)), 0) {
		return ErrInvalid
	}
	if ref, ok := fields["process_ref"]; ok {
		var generation string
		if json.Unmarshal(ref, &generation) != nil || strings.TrimSpace(generation) == "" || strings.ContainsRune(generation, 0) {
			return ErrInvalid
		}
		delete(fields, "process_ref")
	}
	return ValidateToolArgs(builtins["job_input"].def, raw(fields))
}

type commandReceipt struct {
	State    string `json:"state"`
	Exit     *int64 `json:"exit_code"`
	Job      string `json:"job_id"`
	Process  string `json:"process_ref"`
	TimedOut *bool  `json:"timed_out"`
}

func (r commandReceipt) terminal() bool {
	switch r.State {
	case "Stopped":
		return true
	case "Exited":
		return r.Exit != nil
	default:
		return false
	}
}

func (r commandReceipt) failed() bool {
	return r.TimedOut != nil && *r.TimedOut || r.State == "Stopped" || r.State == "Failed" || r.State == "Cancelled" || r.Exit != nil && *r.Exit != 0
}

// The classifier identifies a category, never user-facing text. In
// particular, an error can contain private command arguments and paths.
func commandFailureFeedback(runner Runner, id string, err error) (ToolOutput, bool) {
	var code, phase, reason, next, retry string
	switch {
	case errors.Is(err, ErrQueueTimeout):
		code, phase, retry = "queue_timeout", "queue", "after_capacity_change"
		reason = "The command timed out waiting for a slot or workspace lock."
		next = "The command did not start. Wait for capacity before retrying."
	case errors.Is(err, ErrCheckpointTimeout):
		code, phase, retry = "checkpoint_timeout", "checkpoint", "after_change"
		reason = "Workspace snapshot preparation timed out before launch."
		next = "The command did not start. Use a narrower file tool if possible. Increasing timeout_ms will not extend the snapshot deadline."
	case errors.Is(err, ErrSandboxUnavailable):
		code, phase, retry = "sandbox_unavailable", "authorization", "after_change"
		reason = "The required workspace sandbox is unavailable."
		next = "Use the permitted file tools or ask the user to check the sandbox."
	default:
		classifier, ok := runner.(CommandFailureClassifier)
		if !ok {
			return ToolOutput{}, false
		}
		code, phase, retry = classifier.CommandFailureCode(err), "launch", "after_correction"
		switch code {
		case "shell_not_found":
			reason = "The selected shell could not be located."
			next = "Use argv for a direct program call or ask the user to change the selected shell."
		case "executable_not_found":
			reason = "The requested executable could not be located."
			next = "Check its name and the configured tool search paths."
		case "process_start_failed":
			reason = "The operating system could not start the process."
			next = "Check the executable and working directory before retrying."
		case "sandbox_access_denied":
			retry = "after_permission_change"
			reason = "The sandbox denied access during process startup."
			next = "Check permissions before requesting approval. Do not retry automatically."
		case "checkpoint_failed":
			phase, retry = "checkpoint", "after_change"
			reason = "The runner could not prepare a workspace snapshot."
			next = "Check workspace snapshot storage and file access before retrying."
		default:
			return ToolOutput{}, false
		}
	}
	return ToolOutput{CallID: id, Failed: true, Data: raw(map[string]any{
		"error": code, "phase": phase, "started": false,
		"reason": reason, "next": next, "retry": retry,
	})}, true
}

// The runner may finish reaping the process after the deadline. Only an
// unambiguous receipt can settle that race. A pending stop proves nothing.
func commandResult(ctx context.Context, out json.RawMessage, err error, jobs bool) (json.RawMessage, error) {
	end := ctx.Err()
	if err != nil {
		// A joined error may describe an earlier failed attempt as well as
		// a lost receipt. Never let the former authorize an automatic retry.
		if errors.Is(err, ErrOutcomeUnknown) {
			return nil, err
		}
		// The runner confirmed that this request expired before launch.
		// Plain context errors still leave the outcome of a launch unknown.
		if errors.Is(err, ErrQueueTimeout) {
			return nil, ErrQueueTimeout
		}
		if errors.Is(err, ErrCheckpointTimeout) {
			return nil, ErrCheckpointTimeout
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.Join(ErrOutcomeUnknown, err)
		}
		return nil, err
	}
	var receipt commandReceipt
	private := false
	accept := func(depth int, key string) bool {
		if strings.EqualFold(key, "process_ref") {
			private = true
		}
		if depth == 0 {
			if key == "timed_out" && receipt.TimedOut == nil {
				return false
			}
			for _, field := range []string{"state", "exit_code", "job_id", "process_ref", "timed_out"} {
				if key != field && strings.EqualFold(key, field) {
					return false
				}
			}
		}
		return true
	}
	valid := len(out) <= MaxToolBytes && utf8.Valid(out) && json.Unmarshal(out, &receipt) == nil &&
		!bytes.Equal(bytes.TrimSpace(out), []byte("null")) && checkToolKeys(json.NewDecoder(bytes.NewReader(out)), 0, accept)
	if end != nil && (!valid || !receipt.terminal()) {
		return nil, errors.Join(ErrOutcomeUnknown, end)
	}
	if len(out) > MaxToolBytes {
		return nil, ErrLimit
	}
	if !valid {
		return nil, ErrInvalid
	}
	switch receipt.State {
	case "", "Stopped", "Succeeded", "Failed", "Cancelled":
	case "Exited":
		if receipt.Exit == nil {
			return nil, ErrOutcomeUnknown
		}
	case "Running":
		if strings.TrimSpace(receipt.Job) == "" || receipt.Exit != nil {
			return nil, ErrOutcomeUnknown
		}
	default:
		return nil, ErrOutcomeUnknown
	}
	if !jobs && (receipt.Job != "" || private) {
		return nil, ErrOutcomeUnknown
	}
	return out, nil
}
