package local

import (
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/superquail/quailharness/core"
)

// ToolBatchSize partitions a model response. The core knows generic file
// tools and this runner knows the local CLI conventions. Neither decision
// grants authority to run a tool.
func (r *Runner) ToolBatchSize(calls []core.ProposedCall) int {
	if len(calls) == 0 {
		return 0
	}
	if !r.ParallelEnabled() {
		return 1
	}
	if calls[0].Tool.Name != "exec_command" {
		return core.ToolBatchSize(calls)
	}
	end := min(16, len(calls))
	claimed := make(map[string]bool)
	for i, call := range calls[:end] {
		if call.Tool.Name != "exec_command" || len(call.Args) > core.MaxToolBytes {
			return max(1, i)
		}
		kind, outputs := commandTargets(call.Args)
		if kind == "" {
			return max(1, i)
		}
		for _, out := range outputs {
			if claimed[out] {
				return max(1, i)
			}
			claimed[out] = true
		}
	}
	return end
}

// IndependentCommand can also join a compatible, already promoted group
// from the same task when its next model step arrives.
func IndependentCommand(call core.ProposedCall) bool {
	if call.Tool.Name != "exec_command" || len(call.Args) > core.MaxToolBytes {
		return false
	}
	kind, _ := commandTargets(call.Args)
	return kind != ""
}

// Only literal words from the known independent commands can be grouped.
// No quoting, substitutions, multiple commands, redirects, shell options or
// variable assignments are interpreted by the planner.
var simpleCommand = regexp.MustCompile("^[a-zA-Z0-9_./+ -]+$")

func commandTargets(args json.RawMessage) (string, []string) {
	in := command{Wait: -1}
	if json.Unmarshal(args, &in) != nil || in.TTY || in.Background ||
		in.Permissions != "" || in.Justification != "" || in.Parallel != nil && !*in.Parallel {
		return "", nil
	}
	argv := in.Argv
	script := len(argv) == 0
	if script {
		if !simpleCommand.MatchString(in.Command) {
			return "", nil
		}
		switch in.Shell {
		case "sh", "bash", "git-bash", "powershell", "pwsh":
		default:
			return "", nil
		}
		argv = strings.Fields(in.Command)
	} else if in.Command != "" || in.Shell != "" && in.Shell != "none" {
		return "", nil
	}
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return "", nil
	}
	name := strings.ToLower(path.Base(strings.ReplaceAll(argv[0], "\\", "/")))
	switch ext := path.Ext(name); ext {
	case ".exe", ".com", ".cmd", ".bat":
		name = strings.TrimSuffix(name, ext)
	}
	params := argv[1:]
	// These common verification commands can share a group. Limit each
	// potential output producer to one invocation in the group.
	if len(params) == 1 {
		switch name {
		case "node", "npm", "pnpm", "yarn", "git", "tsc":
			if params[0] == "--version" || params[0] == "-v" {
				return "command", nil
			}
		case "python", "python3", "pip", "rustc", "cargo":
			if params[0] == "--version" || params[0] == "-V" {
				return "command", nil
			}
		case "go":
			if params[0] == "version" {
				return "command", nil
			}
		}
	}
	switch name {
	case "go":
		if len(params) == 0 {
			return "", nil
		}
		switch params[0] {
		case "build", "vet":
		case "test":
			if in.Parallel == nil {
				return "", nil
			}
		default:
			return "", nil
		}
		for _, arg := range params[1:] {
			if strings.HasPrefix(arg, "-") || !filepath.IsLocal(arg) || strings.Contains("/"+arg+"/", "/../") || !simpleCommand.MatchString(arg) {
				return "", nil
			}
		}
		if params[0] == "build" {
			return "command", []string{"go-build"}
		}
		return "command", nil
	case "npm", "pnpm", "yarn":
		if len(params) == 2 && params[0] == "run" && params[1] == "typecheck" ||
			len(params) == 1 && params[0] == "typecheck" && name != "npm" {
			return "command", []string{"typecheck"}
		}
		return "", nil
	case "git", "hg", "svn", "cmd", "sh", "bash", "zsh", "pwsh", "powershell", "wsl", "env",
		"rm", "del", "mv", "move", "cp", "copy", "mkdir", "rmdir", "install", "patch", "apply_patch":
		return "", nil
	}
	if script || in.Parallel == nil {
		return "", nil
	}
	for _, arg := range params {
		if strings.HasPrefix(arg, "-o") || strings.HasPrefix(arg, "--output") {
			return "", nil
		}
	}
	return "command", nil
}
