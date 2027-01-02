package local

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/gitstate"
)

// QueryBinding is the runner's platform proof for an App-classified literal
// query. A changed program, environment or repository invalidates it.
type QueryBinding struct {
	Kind, Revision                  string
	ReadPath, ListPath, ReadVersion string
}
type queryKey struct{}

func WithQuery(ctx context.Context, q QueryBinding) context.Context {
	return context.WithValue(ctx, queryKey{}, q)
}

// BindQuery is only called for a verified literal grammar. Never elevate a
// PATH hit, batch wrapper, workspace program or remote shell into a trusted
// implementation merely because its basename matches a common tool.
func (r *Runner) BindQuery(ctx context.Context, tc core.ToolContext, kind string) QueryBinding {
	if runtime.GOOS != "windows" || tc.Mode != core.AutoApprove || tc.Workspace != (core.WorkspaceRef{}) || r.WorktreesEnabled() || tc.Root != r.cfg.Root || ctx.Err() != nil {
		return QueryBinding{}
	}
	view, err := r.withPreferences(ctx)
	if err != nil {
		return QueryBinding{}
	}
	var in command
	if json.Unmarshal(tc.Call.Args, &in) != nil {
		return QueryBinding{}
	}
	_, _, rev := view.queryCommand(in, kind, view.search())
	if rev == "" {
		return QueryBinding{}
	}
	return QueryBinding{Kind: kind, Revision: rev}
}

func (r *Runner) queryCommand(in command, kind string, search searchPath) ([]string, []string, string) {
	if in.Background || in.TTY || in.Permissions != "" || in.Cwd != "" && in.Cwd != "." || in.explicitPath() {
		return nil, nil, ""
	}
	env := search.environment(r.cfg.Environment)
	argv := in.Argv
	if len(argv) == 0 && (in.Shell == "powershell" || in.Shell == "pwsh") {
		argv = strings.Fields(in.Command)
	}
	if len(argv) == 0 {
		return nil, nil, ""
	}
	var repo string
	switch kind {
	case "powershell":
		var err error
		argv, err = in.argumentsFor(search, r.cfg.Root)
		if err != nil || in.Shell != "powershell" && in.Shell != "pwsh" {
			return nil, nil, ""
		}
	case "git", "node", "go":
		if !strings.EqualFold(argv[0], kind) && !strings.EqualFold(argv[0], kind+".exe") {
			return nil, nil, ""
		}
	default:
		return nil, nil, ""
	}
	path, err := search.resolve(argv[0], "")
	if err != nil || !r.installedProgram(path, kind) {
		return nil, nil, ""
	}
	args := argv[1:]
	switch kind {
	case "git":
		if len(args) == 0 {
			return nil, nil, ""
		}
		repo = r.queryRepository()
		if repo == "" {
			return nil, nil, ""
		}
		args, env = gitstate.QuerySettings(r.cfg.Root, args, env)
	case "go":
		// Even a bare go version can otherwise select a project toolchain.
		env = localGoEnv(env)
	}
	return append([]string{path}, args...), env, stateKey(programRevision(path, env), args, repo)
}

func localGoEnv(env []string) []string {
	out := env[:0]
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		switch strings.ToUpper(name) {
		case "GOENV", "GOWORK", "GOTOOLCHAIN", "GOFLAGS":
			continue
		}
		out = append(out, e)
	}
	return append(out, "GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=")
}

func (r *Runner) installedProgram(path, kind string) bool {
	real, err := resolvedSearchPath(path)
	if err != nil || !strings.EqualFold(path, real) || !strings.EqualFold(filepath.Ext(real), ".exe") {
		return false
	}
	pf := os.Getenv("ProgramFiles")
	system := os.Getenv("SystemRoot")
	var expected []string
	switch kind {
	case "powershell":
		expected = []string{filepath.Join(system, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), filepath.Join(pf, "PowerShell", "7", "pwsh.exe")}
	case "go":
		expected = []string{filepath.Join(pf, "Go", "bin", "go.exe")}
	case "node":
		expected = []string{filepath.Join(pf, "nodejs", "node.exe")}
	case "git":
		expected = []string{filepath.Join(pf, "Git", "cmd", "git.exe"), filepath.Join(pf, "Git", "bin", "git.exe")}
	}
	for _, candidate := range expected {
		if strings.EqualFold(real, candidate) {
			return true
		}
	}
	for _, dir := range r.cfg.TrustedPath {
		if strings.EqualFold(filepath.Dir(real), dir) {
			return true
		}
	}
	return false
}

// Only ordinary checkout roots with simple local configuration are eligible.
// Includes, custom drivers, worktree indirection and alternative object stores
// require the normal reviewer. This probe does not start Git.
func (r *Runner) queryRepository() string {
	info, err := r.root.Lstat(".git")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	dir, err := r.root.OpenRoot(".git")
	if err != nil {
		return ""
	}
	defer dir.Close()
	for _, path := range []string{"commondir", "config.worktree", "objects/info/alternates", "objects/info/http-alternates"} {
		if _, err := dir.Lstat(path); !os.IsNotExist(err) {
			return ""
		}
	}
	st, err := dir.Lstat("config")
	if err != nil || !st.Mode().IsRegular() || st.Size() > 64<<10 {
		return ""
	}
	f, err := dir.Open("config")
	if err != nil {
		return ""
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(data) > 64<<10 || !plainGitConfig(string(data)) {
		return ""
	}
	return stateKey(data)
}

func plainGitConfig(text string) bool {
	section := ""
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(strings.ToLower(raw))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.ContainsAny(line, "\x00\r") || strings.HasSuffix(line, "\\") {
			return false
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return false
			}
			section, _, _ = strings.Cut(line[1:len(line)-1], " ")
			switch section {
			case "core", "user", "branch", "remote", "init":
				continue
			}
			return false
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok {
			return false
		}
		switch section + "." + strings.TrimSpace(key) {
		case "core.repositoryformatversion", "core.filemode", "core.bare", "core.logallrefupdates", "core.symlinks", "core.ignorecase", "core.autocrlf", "core.safecrlf", "core.eol", "core.longpaths",
			"user.name", "user.email", "branch.remote", "branch.merge", "branch.vscode-merge-base", "remote.url", "remote.fetch", "init.defaultbranch":
		default:
			return false
		}
	}
	return true
}

// ListingRevision proves the entire nonrecursive listing can be shown.
// PowerShell has no per-entry host filter. A single entry hidden by the
// built-in reader, an incomplete result or a symlink requires model review.
func (r *Runner) ListingRevision(ctx context.Context, path string) string {
	def, _ := core.BuiltinTool("list_dir")
	args, err := json.Marshal(map[string]string{"path": path})
	if err != nil {
		return ""
	}
	call := core.ToolCall{Tool: def.Ref, Args: args}
	if !core.AutomaticRead(call) {
		return ""
	}
	data, err := core.RunAutomaticRead(ctx, r.cfg.Root, r.identity, call)
	var page struct {
		Items []struct {
			Path      string
			Directory bool
		}
		Truncated bool
	}
	if err != nil || json.Unmarshal(data, &page) != nil || page.Truncated {
		return ""
	}
	dir, err := r.root.Open(path)
	if err != nil {
		return ""
	}
	defer dir.Close()
	entries, err := dir.ReadDir(len(page.Items) + 1)
	if err != nil && err != io.EOF || len(entries) != len(page.Items) {
		return ""
	}
	exposed := make(map[string]bool, len(page.Items))
	for _, item := range page.Items {
		exposed[filepath.Base(item.Path)] = item.Directory
	}
	for _, entry := range entries {
		if directory, ok := exposed[entry.Name()]; !ok || directory != entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return ""
		}
	}
	return stateKey(path, data)
}
