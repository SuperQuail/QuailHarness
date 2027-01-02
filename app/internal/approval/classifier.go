package approval

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Classifications describe evidence. A Query is only a candidate until a
// trusted runner independently verifies the executable and environment.
type Operation struct {
	ReadPath    string   `json:"-"`
	ListPath    string   `json:"-"`
	Category    string   `json:"category"`
	Change      string   `json:"change,omitempty"`
	Bytes       int      `json:"bytes,omitempty"`
	Steps       []string `json:"steps,omitempty"`
	Targets     []string `json:"targets,omitempty"`
	TestFilters []string `json:"testFilters,omitempty"`
	Query       string   `json:"-"`
	Probes      []Probe  `json:"-"`
}

type Probe struct {
	Kind, Path, Script string
}

type command struct {
	Shell, Command, Cwd string
	Argv                []string
	Permissions         string `json:"sandbox_permissions"`
	Background, TTY     bool
}

const (
	ReadOnly = "read_only"
	Unknown  = "unknown"
)

// Deliberately small literal language. Quoting, substitutions, escapes,
// redirects, wildcards, pipelines and non-ASCII whitespace stay with the AI.
var literal = regexp.MustCompile(`^[A-Za-z0-9_./:-]+$`)

func fields(text string) []string {
	if strings.Trim(text, " \t") == "" || strings.ContainsAny(text, "\r\n") {
		return nil
	}
	words := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '\t' })
	for _, word := range words {
		if !literal.MatchString(word) {
			return nil
		}
	}
	return words
}

func Category(tool string, args json.RawMessage) string {
	return Classify(tool, args).Category
}

func Classify(tool string, args json.RawMessage) Operation {
	switch tool {
	case "read_file", "read_image", "grep", "glob", "list_dir", "job_output", "job_list", "task_list", "agent_list", "agent_wait", "todo_list":
		return Operation{Category: ReadOnly}
	case "write_file", "edit_file", "apply_patch", "move_path", "edit_notebook":
		return fileOperation(args)
	case "agent_spawn":
		return Operation{Category: "delegation"}
	case "exec_command":
	default:
		return Operation{Category: Unknown}
	}
	var in command
	if json.Unmarshal(args, &in) != nil {
		return Operation{Category: Unknown}
	}
	cwd := filepath.ToSlash(in.Cwd)
	if cwd == "" {
		cwd = "."
	}
	if !safePath(cwd) {
		return Operation{Category: Unknown}
	}
	if len(in.Argv) > 0 && in.Command == "" && (in.Shell == "" || in.Shell == "none") {
		return analyze(in.Argv, cwd, in, false)
	}
	if len(in.Argv) > 0 || in.Command == "" {
		return Operation{Category: Unknown}
	}
	return shellHints(in.Command, cwd, in)
}

// Only summarize proposed changes. The file runner must verify baselines
// before writing, even if the operation has been authorized.
func fileOperation(args json.RawMessage) Operation {
	op := Operation{Category: "workspace_write"}
	var in struct {
		Path, From, To, Content, Patch string
		Expected                       string `json:"expected_version"`
		Baselines                      map[string]string
	}
	if json.Unmarshal(args, &in) != nil {
		return op
	}
	for _, name := range []string{in.Path, in.From, in.To} {
		if name != "" {
			op.Targets = append(op.Targets, name)
		}
	}
	for name := range in.Baselines {
		op.Targets = append(op.Targets, name)
	}
	slices.Sort(op.Targets)
	op.Targets = slices.Compact(op.Targets)
	if len(op.Targets) > 8 {
		op.Targets = op.Targets[:8]
	}
	op.Bytes = len(in.Content) + len(in.Patch)
	switch {
	case in.Expected == "absent":
		op.Change = "create"
	case in.From != "":
		op.Change = "move"
	case in.Expected != "" || len(in.Baselines) > 0:
		op.Change = "update"
	}
	return op
}

func safePath(p string) bool {
	return len(p) <= 320 && filepath.IsLocal(p) && !strings.ContainsAny(p, ":*?[]~") &&
		!slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..")
}

func analyze(argv []string, cwd string, in command, shell bool) Operation {
	op := Operation{Category: Unknown}
	if len(argv) == 0 {
		return op
	}
	program := strings.TrimSuffix(strings.ToLower(argv[0]), ".exe")
	args := argv[1:]
	if in.Permissions == "" && !in.Background && !in.TTY && cwd == "." && (!shell || in.Shell == "powershell" || in.Shell == "pwsh") {
		switch {
		case shell && len(args) == 0 && (program == "get-date" || program == "get-location") && strings.EqualFold(argv[0], program):
			op.Query = "powershell"
		case shell && strings.EqualFold(argv[0], "get-childitem"):
			switch {
			case len(args) == 0, len(args) == 1 && strings.EqualFold(args[0], "-Name"):
				args = []string{"."}
			case len(args) == 2 && strings.EqualFold(args[0], "-LiteralPath"):
				args = args[1:]
			}
			if len(args) == 1 && !strings.HasPrefix(args[0], "-") && safePath(args[0]) {
				def, _ := core.BuiltinTool("list_dir")
				if core.AutomaticRead(core.ToolCall{Tool: def.Ref, Args: raw(map[string]string{"path": args[0]})}) {
					op.Query, op.ListPath = "powershell", args[0]
				}
			}
		case shell && strings.EqualFold(argv[0], program) && (program == "get-content" || program == "get-item" || program == "test-path"):
			if len(args) == 2 && strings.EqualFold(args[0], "-LiteralPath") {
				args = args[1:]
			}
			if len(args) == 1 && !strings.HasPrefix(args[0], "-") && safePath(args[0]) {
				file, _ := core.BuiltinTool("read_file")
				if core.AutomaticRead(core.ToolCall{Tool: file.Ref, Args: raw(map[string]string{"path": args[0]})}) {
					op.Query, op.ReadPath = "powershell", args[0]
				}
			}
		case program == "git" && safeGitArgs(args):
			op.Query = "git"
		case program == "node" && slices.Equal(args, []string{"--version"}), program == "go" && slices.Equal(args, []string{"version"}):
			op.Query = program
		}
		if op.Query != "" {
			op.Category = ReadOnly
			return op
		}
	}
	if len(args) == 0 {
		return op
	}
	probe := func(kind, path, script string) {
		if !safePath(path) {
			return
		}
		name := filepath.ToSlash(filepath.Join(cwd, path))
		if safePath(name) {
			op.Targets = append(op.Targets, name)
			op.Probes = append(op.Probes, Probe{Kind: kind, Path: name, Script: script})
		}
	}
	switch program {
	case "npm", "npm.cmd", "pnpm", "yarn", "bun":
		task := args[0]
		if task == "run" || task == "run-script" {
			if len(args) < 2 {
				return op
			}
			task = args[1]
		}
		switch task {
		case "install", "i", "ci", "add", "update", "uninstall":
			op.Category = "dependency_install"
			return op
		case "publish":
			op.Category = "network"
			return op
		}
		if !literal.MatchString(task) || strings.HasPrefix(task, "-") || len(task) > 128 {
			return op
		}
		op.Category = "script"
		if strings.HasPrefix(task, "test") || task == "lint" || task == "check" {
			op.Category = "test"
		}
		if strings.HasPrefix(task, "build") {
			op.Category = "build"
		}
		for _, arg := range args[1:] {
			if arg == "--" {
				break
			}
			if strings.HasPrefix(arg, "-w") || strings.HasPrefix(arg, "--workspace") || strings.HasPrefix(arg, "--prefix") || strings.HasPrefix(arg, "--dir") || arg == "-C" {
				return Operation{Category: Unknown}
			}
		}
		probe("script_definition", "package.json", task)
	case "node", "python", "python3", "py", "pwsh", "powershell":
		path := args[0]
		if program == "node" && path == "--test" {
			op.Category = "test"
			for _, arg := range args[1:] {
				if len(op.Probes) >= 4 {
					break
				}
				switch strings.ToLower(filepath.Ext(arg)) {
				case ".js", ".ts", ".cjs", ".mjs":
					if !strings.HasPrefix(arg, "-") {
						probe("test_entry", arg, "")
					}
				}
			}
			return op
		}
		for len(args) > 0 {
			flag := strings.ToLower(args[0])
			switch {
			case (program == "pwsh" || program == "powershell") && (flag == "-noprofile" || flag == "-noninteractive" || flag == "-nologo"),
				program == "node" && (flag == "--no-warnings" || flag == "--enable-source-maps"),
				(program == "python" || program == "python3" || program == "py") && (flag == "-u" || args[0] == "-B" || args[0] == "-I"):
				args = args[1:]
				continue
			case (program == "pwsh" || program == "powershell") && flag == "-file", flag == "--":
				args = args[1:]
			}
			break
		}
		if len(args) == 0 {
			return op
		}
		path = args[0]
		if strings.HasPrefix(path, "-") {
			return op
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".js", ".ts", ".mjs", ".cjs", ".py", ".ps1":
			op.Category = "script"
			if strings.Contains(strings.ToLower(path), "test") {
				op.Category = "test"
			}
			probe("source", path, "")
		}
	case "go":
		switch args[0] {
		case "test", "vet":
			op.Category = "test"
			probe("module", "go.mod", "")
			for i := 1; i < len(args) && len(op.Targets) < 4; i++ {
				arg := args[i]
				if arg == "-args" || arg == "--" {
					break
				}
				if arg == "-run" || strings.HasPrefix(arg, "-run=") {
					filter := strings.TrimPrefix(arg, "-run=")
					if arg == "-run" {
						if i+1 >= len(args) {
							break
						}
						i++
						filter = args[i]
					}
					if len(filter) <= 256 && len(op.TestFilters) < 4 {
						op.TestFilters = append(op.TestFilters, filter)
					}
					continue
				}
				if strings.HasSuffix(arg, "_test.go") && !strings.HasPrefix(arg, "-") {
					probe("test_entry", arg, "")
				} else if arg == "." || strings.HasPrefix(arg, "./") && safePath(arg) {
					op.Targets = append(op.Targets, arg)
				}
			}
		case "build":
			op.Category = "build"
			probe("module", "go.mod", "")
		case "get", "install":
			op.Category = "dependency_install"
		}
	case "git":
		switch args[0] {
		case "push", "pull", "fetch", "clone":
			op.Category = "network"
		case "clean", "reset", "restore":
			op.Category = "destructive"
		}
	case "curl", "wget", "invoke-webrequest", "invoke-restmethod":
		op.Category = "network"
	case "rm", "del", "remove-item", "rmdir":
		op.Category = "destructive"
	}
	return op
}

func safeGitArgs(args []string) bool {
	if len(args) == 0 || len(args) > 5 {
		return false
	}
	var allowed []string
	switch args[0] {
	case "status":
		allowed = []string{"-s", "--short", "--branch", "-b", "-sb", "--porcelain", "--porcelain=v1", "--porcelain=v2"}
	case "diff":
		// A patch or --check can print arbitrary lines from protected
		// files. Only output formats limited to names and counts qualify.
		summary := []string{"--stat", "--name-only", "--name-status", "--shortstat"}
		if !slices.ContainsFunc(args[1:], func(flag string) bool { return slices.Contains(summary, flag) }) {
			return false
		}
		allowed = append(summary, "--cached", "--staged")
	case "log":
		allowed = []string{"--oneline", "-1", "-3", "-5", "-10", "-20", "--stat"}
	default:
		return false
	}
	for _, a := range args[1:] {
		if !slices.Contains(allowed, a) {
			return false
		}
	}
	return true
}
