// Package gitstate answers read-only Git questions about one checkout and
// captures and replays the uncommitted baseline (B0) that an isolated worktree
// inherits from its source workspace.
//
// Every invocation uses a fixed argument vector, never a shell, and a sanitized
// environment: inherited Git variables are dropped, no transport protocol is
// allowed, hooks, the filesystem monitor, the user's attributes file, the LFS
// filters, external diff drivers and textconv programs, end-of-line conversion
// and pathspec expansion are all switched off, and stdin is closed. No command
// can prompt, fetch, refresh the caller's index or interpret a path as a
// pattern. Output is bounded: an oversized answer is an error, never a silently
// truncated list.
package gitstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/hostexec"
	"github.com/superquail/quailharness/internal/startuptrace"
)

const (
	// commandTimeout bounds one Git invocation. Capturing a large working tree
	// legitimately needs more time than a single status query.
	commandTimeout = 5 * time.Minute

	// maxListBytes bounds every list-shaped answer (status, log, branches).
	maxListBytes = 8 << 20
	// maxDiffBytes bounds a rendered diff.
	maxDiffBytes = 2 << 20
	// maxErrBytes bounds the diagnostic text quoted from Git's standard error.
	maxErrBytes = 4 << 10
)

// configOverrides pin the behaviour this package depends on. Hooks are never
// executed, the filesystem monitor daemon never starts, the user's global
// attributes file and the LFS filters (whose smudge step may reach the network)
// are disabled, no transport protocol is permitted, and end-of-line conversion
// and path quoting are switched off so byte comparison stays exact.
var configOverrides = []string{
	"-c", "core.hooksPath=" + os.DevNull,
	"-c", "core.fsmonitor=false",
	"-c", "core.attributesFile=" + os.DevNull,
	"-c", "filter.lfs.clean=",
	"-c", "filter.lfs.smudge=",
	"-c", "filter.lfs.process=",
	"-c", "filter.lfs.required=false",
	"-c", "protocol.allow=never",
	"-c", "core.autocrlf=false",
	"-c", "core.safecrlf=false",
	"-c", "core.eol=lf",
	"-c", "core.quotepath=false",
	"-c", "core.precomposeunicode=false",
	"-c", "core.pager=cat",
	"-c", "diff.renames=false",
	"-c", "diff.mnemonicPrefix=false",
	"-c", "diff.noprefix=false",
	"-c", "gc.auto=0",
	"-c", "maintenance.auto=false",
	"-c", "commit.gpgSign=false",
	"-c", "advice.detachedHead=false",
}

// gitBinary looks the system Git CLI up once. The package never links a Git
// library and never installs one: a missing CLI is an explicit failure.
var gitBinary = sync.OnceValues(func() (string, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("%w: the git CLI is unavailable: %v", core.ErrUnsupported, err)
	}
	return bin, nil
})

// handle is the one safe entry point to Git: the binary plus its environment.
// Callers only ever see values, never a shell.
type handle struct {
	bin string
	env []string
}

func newHandle() (handle, error) {
	bin, err := gitBinary()
	if err != nil {
		return handle{}, err
	}
	return handle{bin: bin, env: gitEnv()}, nil
}

// gitEnv drops every inherited Git location and configuration variable, so a
// parent Git process or a hostile environment cannot point the commands at
// another repository, index, config file or diff driver.
func gitEnv() []string {
	return isolatedEnv(os.Environ())
}

func isolatedEnv(parent []string) []string {
	out := make([]string, 0, len(parent)+14)
	for _, kv := range parent {
		name, _, _ := strings.Cut(kv, "=")
		if inheritedVar(name) {
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=",
		"GIT_LFS_SKIP_SMUDGE=1",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_LITERAL_PATHSPECS=1",
		"GIT_PAGER=cat",
		"PAGER=cat",
		"LC_ALL=C",
	)
}

// inheritedVar reports whether an environment variable must not survive into a
// Git invocation. Every GIT_* variable is dropped, as are the locale variables
// that would translate Git's output.
func inheritedVar(name string) bool {
	upper := strings.ToUpper(name)
	if strings.HasPrefix(upper, "GIT_") {
		return true
	}
	switch upper {
	case "LANGUAGE", "LC_ALL", "LC_MESSAGES", "PAGER":
		return true
	}
	return false
}

// buffer collects at most limit bytes and remembers that it dropped some, so a
// caller never mistakes a truncated answer for a short one.
type buffer struct {
	data  []byte
	limit int64
	over  bool
}

func (b *buffer) Write(p []byte) (int, error) {
	n := len(p)
	room := int(b.limit) - len(b.data)
	if room < 0 {
		room = 0
	}
	if n > room {
		b.over = true
		p = p[:room]
	}
	b.data = append(b.data, p...)
	return n, nil
}

// invocation is one Git command. The argument vector is fixed by the caller and
// is never assembled from a shell string.
type invocation struct {
	dir     string
	args    []string
	stdin   []byte
	limit   int64
	collect bool
}

// gitError keeps the subcommand name and exit status, so callers can tell a
// plain "not found" answer from a broken repository.
type gitError struct {
	subcmd string
	code   int
	detail string
	err    error
}

func (e *gitError) Error() string {
	if e.detail != "" {
		return fmt.Sprintf("gitstate: git %s failed: %s", e.subcmd, e.detail)
	}
	return fmt.Sprintf("gitstate: git %s: %v", e.subcmd, e.err)
}

func (e *gitError) Unwrap() error { return e.err }

// exec runs one Git command. Both pipes are always drained, the child never
// inherits this process's stdin, and the command is killed when ctx ends.
func (h handle) exec(ctx context.Context, inv invocation) ([]byte, error) {
	defer startuptrace.Start("git_command")()
	args := make([]string, 0, len(configOverrides)+len(inv.args))
	args = append(args, configOverrides...)
	args = append(args, inv.args...)
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := hostexec.CommandContext(ctx, h.bin, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = inv.dir
	cmd.Env = h.env
	if len(inv.stdin) > 0 {
		cmd.Stdin = bytes.NewReader(inv.stdin)
	}
	stdout := &buffer{limit: inv.limit}
	var sink io.Writer = io.Discard
	if inv.collect {
		sink = stdout
	}
	stderr := &buffer{limit: maxErrBytes}
	cmd.Stdout = sink
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, &gitError{subcmd: subcommand(inv.args), err: err}
		}
		detail := strings.TrimSpace(string(stderr.data))
		if detail == "" {
			detail = strings.TrimSpace(string(stdout.data))
		}
		if len(detail) > 400 {
			detail = detail[:400]
		}
		if detail == "" {
			return nil, &gitError{subcmd: subcommand(inv.args), code: exit.ExitCode(), err: err}
		}
		return nil, &gitError{subcmd: subcommand(inv.args), code: exit.ExitCode(), detail: detail, err: err}
	}
	if stdout.over {
		return nil, fmt.Errorf("%w: git %s output exceeded %d bytes", core.ErrLimit, subcommand(inv.args), inv.limit)
	}
	return stdout.data, nil
}

// text returns the trimmed standard output of one command.
func (h handle) text(ctx context.Context, dir string, args ...string) (string, error) {
	data, err := h.exec(ctx, invocation{dir: dir, args: args, limit: maxListBytes, collect: true})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// raw returns the untrimmed standard output of one command; binary content and
// diffs are never trimmed.
func (h handle) raw(ctx context.Context, dir string, limit int64, args ...string) ([]byte, error) {
	return h.exec(ctx, invocation{dir: dir, args: args, limit: limit, collect: true})
}

// send feeds input on standard input and returns the trimmed standard output.
func (h handle) send(ctx context.Context, dir string, input []byte, args ...string) (string, error) {
	data, err := h.exec(ctx, invocation{dir: dir, args: args, stdin: input, limit: maxListBytes, collect: true})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// exitCode reports the exit status of a failed Git command.
func exitCode(err error) (int, bool) {
	var g *gitError
	if errors.As(err, &g) && g.code != 0 {
		return g.code, true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), true
	}
	return 0, false
}

func subcommand(args []string) string {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg
	}
	return ""
}

// cleanPath normalizes a Git-reported path for the current platform.
func cleanPath(p string) string {
	return filepath.Clean(filepath.FromSlash(p))
}

// samePath compares two paths, tolerating the case-insensitive filesystems of
// Windows while still requiring the same spelling everywhere else.
func samePath(a, b string) bool {
	a, b = cleanPath(a), cleanPath(b)
	if a == b {
		return true
	}
	return runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

// QuerySettings applies the same transport, driver, hook and pager limits
// to classified exec_command queries. Keep the runner's filtered environment.
func QuerySettings(root string, args, env []string) ([]string, []string) {
	out := append([]string{"--no-pager"}, configOverrides...)
	out = append(out, args...)
	switch args[0] {
	case "status":
		out = append(out, "--ignore-submodules=all")
	case "diff":
		out = append(out, "--no-ext-diff", "--no-textconv", "--ignore-submodules=all")
	case "log":
		out = append(out, "--no-ext-diff", "--no-textconv", "--no-show-signature", "--no-notes")
	}
	return out, append(isolatedEnv(env), "GIT_CEILING_DIRECTORIES="+filepath.Dir(root))
}
