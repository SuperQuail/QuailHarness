package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/hostexec"
	"github.com/superquail/quailharness/internal/startuptrace"
)

var hostAlias = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func unsafeRoot(root string) bool {
	p := "/" + strings.ToLower(strings.ReplaceAll(root, `\`, "/")) + "/"
	return !utf8.ValidString(root) || strings.ContainsAny(root, "\x00\r\n") || strings.Contains(p, "/.git/") || strings.Contains(p, "/.agents/worktrees/")
}
func contains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}
func overlap(a, b string) bool {
	if contains(a, b) || contains(b, a) {
		return true
	}
	// 大小写别名、短文件名和挂载别名未必共享相同的路径前缀。
	return physicalAncestor(a, b) || physicalAncestor(b, a)
}

func physicalAncestor(parent, child string) bool {
	p, err := os.Stat(parent)
	if err != nil {
		return false
	}
	for {
		f, err := os.Stat(child)
		if err == nil && os.SameFile(p, f) {
			return true
		}
		next := filepath.Dir(child)
		if next == child {
			return false
		}
		child = next
	}
}
func samePath(a, b string) bool { return contains(a, b) && contains(b, a) }

func localRoot(name, state string) (string, string, error) {
	abs, err := filepath.Abs(name)
	if err != nil {
		return "", "", err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", err
	}
	if filepath.Dir(root) == root || unsafeRoot(root) || overlap(state, root) {
		return "", "", core.ErrDenied
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", core.ErrInvalid
	}
	// 已有隔离池不能靠重新登记为普通主根绕过 Shell 限制。
	if _, err = os.Lstat(filepath.Join(root, ".agents", "worktrees")); !errors.Is(err, os.ErrNotExist) {
		return "", "", core.ErrDenied
	}
	id, err := directoryID(root)
	return root, id, err
}

func gitEnv() []string {
	var env []string
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			env = append(env, v)
		}
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_OPTIONAL_LOCKS=0")
}

// 仅探测所选根。不能让 Git 向上发现父仓库并扩大授权。
func repository(ctx context.Context, root, state string) (Repository, error) {
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if errors.Is(err, os.ErrNotExist) {
		return Repository{}, nil
	}
	if err != nil {
		return Repository{}, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return Repository{}, core.ErrDenied
	}
	cmd := hostexec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "-c", "core.hooksPath="+os.DevNull, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	cmd.Dir = root
	cmd.Env = gitEnv()
	finish := startuptrace.Start("git_command")
	out, err := cmd.Output()
	finish()
	if err != nil {
		return Repository{}, err
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 2 {
		return Repository{}, core.ErrInvalid
	}
	top, err := filepath.EvalSymlinks(filepath.FromSlash(strings.TrimSuffix(lines[0], "\r")))
	if err != nil || !samePath(top, root) {
		return Repository{}, core.ErrDenied
	}
	common, err := filepath.EvalSymlinks(filepath.FromSlash(strings.TrimSuffix(lines[1], "\r")))
	if err != nil {
		return Repository{}, err
	}
	if !filepath.IsAbs(common) || overlap(common, state) {
		return Repository{}, core.ErrDenied
	}
	id, err := directoryID(common)
	return Repository{Identity: id, Root: common}, err
}
