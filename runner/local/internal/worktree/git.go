package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/internal/hostexec"
	"github.com/superquail/quailharness/internal/startuptrace"
)

// Look up the system Git CLI once. The package never links a Git library and
// never installs one: a missing CLI is a hard, explicit failure.
var gitBinary = sync.OnceValues(func() (string, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("worktree: git CLI is unavailable: %w", err)
	}
	return bin, nil
})

// configOverrides pin the behaviour this package depends on. Hooks are never
// executed, the filesystem monitor daemon, the user's global attributes file
// and the LFS filters (whose smudge step may reach the network) are disabled,
// and no transport protocol is permitted, so no invocation can fetch or prompt.
var configOverrides = []string{
	"-c", "core.hooksPath=" + os.DevNull,
	"-c", "core.fsmonitor=false",
	"-c", "core.attributesFile=" + os.DevNull,
	"-c", "filter.lfs.clean=",
	"-c", "filter.lfs.smudge=",
	"-c", "filter.lfs.process=",
	"-c", "filter.lfs.required=false",
	"-c", "protocol.allow=never",
	"-c", "worktree.useRelativePaths=false",
}

// handle is one safe Git entry point: the sanitized environment plus the
// binary. Callers only ever see values, never a shell.
type handle struct {
	bin string
	env []string
}

func newHandle() (handle, error) {
	bin, err := gitBinary()
	if err != nil {
		return handle{}, err
	}
	return handle{bin: bin, env: sanitizedEnv()}, nil
}

// sanitizedEnv drops every inherited Git location and configuration variable
// so a parent Git process (or a hostile environment) cannot redirect the
// commands at another repository, index or config file.
func sanitizedEnv() []string {
	parent := os.Environ()
	out := make([]string, 0, len(parent)+7)
	for _, kv := range parent {
		name, _, _ := strings.Cut(kv, "=")
		if inheritedGitVar(name) {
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
		"LC_ALL=C",
	)
}

func inheritedGitVar(name string) bool {
	upper := strings.ToUpper(name)
	if strings.HasPrefix(upper, "GIT_") {
		return true
	}
	switch upper {
	case "LANGUAGE", "LC_ALL", "LC_MESSAGES":
		return true
	}
	return false
}

// run executes one Git command in dir and returns its trimmed standard output.
func (h handle) run(ctx context.Context, dir string, args ...string) (string, error) {
	return h.runWith(ctx, dir, nil, args...)
}

// Always drain both pipes. Never parse a truncated list of worktrees or filters.
type gitOutput struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (o *gitOutput) Write(p []byte) (int, error) {
	n := min(len(p), o.limit-o.buf.Len())
	o.over = o.over || n < len(p)
	o.buf.Write(p[:n])
	return len(p), nil
}

// runWith executes one Git command with additional configuration overrides
// that apply only to that command.
func (h handle) runWith(ctx context.Context, dir string, extra []string, args ...string) (string, error) {
	defer startuptrace.Start("git_command")()
	full := make([]string, 0, len(configOverrides)+len(extra)+len(args))
	full = append(full, configOverrides...)
	full = append(full, extra...)
	full = append(full, args...)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := hostexec.CommandContext(ctx, h.bin, full...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = dir
	cmd.Env = h.env
	stdout, stderr := gitOutput{limit: 4 << 20}, gitOutput{limit: 4096}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		detail := strings.TrimSpace(stderr.buf.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.buf.String())
		}
		if len(detail) > 400 {
			detail = detail[:400]
		}
		if detail == "" {
			return "", fmt.Errorf("worktree: git %s: %w", subcommand(args), err)
		}
		return "", fmt.Errorf("worktree: git %s: %w: %s", subcommand(args), err, detail)
	}
	if stdout.over {
		return "", fmt.Errorf("worktree: git %s output exceeded limit", subcommand(args))
	}
	return strings.TrimSpace(stdout.buf.String()), nil
}

// noFilters blanks out every filter the repository configures. A checkout runs
// clean and smudge filters, which are arbitrary programs and may reach the
// network, so the overrides are derived from the repository's own filter names
// and applied to the one command that writes files.
func (h handle) noFilters(ctx context.Context, dir string) ([]string, error) {
	out, err := h.run(ctx, dir, "config", "--null", "--name-only", "--get-regexp", `^filter\.`)
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return nil, nil // no filter is configured
		}
		return nil, err
	}
	seen := make(map[string]bool)
	var overrides []string
	for key := range strings.SplitSeq(out, "\x00") {
		if strings.ContainsAny(key, "=\r\n") {
			return nil, errors.New("worktree: invalid filter key")
		}
		parts := strings.Split(key, ".")
		if len(parts) < 3 || !strings.EqualFold(parts[0], "filter") {
			continue
		}
		name := strings.Join(parts[1:len(parts)-1], ".")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		overrides = append(overrides,
			"-c", "filter."+name+".clean=",
			"-c", "filter."+name+".smudge=",
			"-c", "filter."+name+".process=",
			"-c", "filter."+name+".required=false",
		)
	}
	return overrides, nil
}

// exists reports whether a Git revision resolves. A plain "not found" exit is
// reported as false; any other failure stays an error so a broken repository is
// never mistaken for a missing branch.
func (h handle) exists(ctx context.Context, dir string, args ...string) (bool, error) {
	_, err := h.run(ctx, dir, args...)
	if err == nil {
		return true, nil
	}
	if code, ok := exitCode(err); ok && code == 1 {
		return false, nil
	}
	return false, err
}

// path resolves a Git-reported path and makes it absolute relative to dir.
func (h handle) path(ctx context.Context, dir, revision string) (string, error) {
	out, err := h.run(ctx, dir, "rev-parse", revision)
	if err != nil {
		return "", err
	}
	out = cleanPath(out)
	if !filepath.IsAbs(out) {
		out = filepath.Join(dir, out)
	}
	return out, nil
}

func exitCode(err error) (int, bool) {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), true
	}
	return 0, false
}

func subcommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
