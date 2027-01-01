package local

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/proc"
)

// CreateProcess cannot launch batch files directly. Pass only literal, simple
// arguments through the system cmd.exe. Reject metacharacters even in quoted
// strings because the script itself can re-expand them via %* or %~1.
func prepareBatch(spec *proc.Spec) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	switch strings.ToLower(filepath.Ext(spec.Argv[0])) {
	case ".bat", ".cmd":
	default:
		return nil
	}
	var line strings.Builder
	line.WriteString(`cmd.exe /d /s /v:off /c "`)
	for i, arg := range spec.Argv {
		if strings.ContainsAny(arg, "\x00\r\n\t\"&|<>^%!") || i > 0 && strings.ContainsAny(arg, "()") {
			return fmt.Errorf("%w: unsafe batch argument", core.ErrInvalid)
		}
		if i > 0 {
			line.WriteByte(' ')
		}
		// npm.cmd and npx.cmd forward %* to node.exe. Preserve an ordinary
		// trailing backslash on unquoted arguments, reject ambiguous quoted ones.
		if i == 0 || arg == "" || strings.Contains(arg, " ") {
			if strings.HasSuffix(arg, "\\") {
				return fmt.Errorf("%w: ambiguous batch argument", core.ErrInvalid)
			}
			line.WriteByte('"')
			line.WriteString(arg)
			line.WriteByte('"')
		} else {
			line.WriteString(arg)
		}
	}
	line.WriteByte('"')
	system := os.Getenv("SystemRoot")
	if !validDirectoryName(system) {
		return core.ErrDenied
	}
	spec.Argv = []string{filepath.Join(system, "System32", "cmd.exe")}
	spec.WindowsCmdLine = line.String()
	return nil
}

// Only temporary files belong to the job. Tools determine their own cache locations.
func (r *Runner) prepareJob(spec *proc.Spec, id string) (func(), error) {
	if spec.Sandbox && runtime.GOOS == "windows" {
		base := spec.Env
		spec.WindowsSandboxEnv = func(tmp string) []string { return jobEnvironment(base, tmp) }
		return func() {}, nil
	}
	var tmp string
	var cleanup func()
	if spec.Sandbox {
		temp := ".quail-" + id
		if err := r.root.Mkdir(temp, 0700); err != nil {
			return nil, err
		}
		tmp = filepath.Join(r.cfg.Root, temp)
		cleanup = func() { r.root.RemoveAll(temp) }
	} else {
		var err error
		tmp, err = os.MkdirTemp("", "quail-job-")
		if err != nil {
			return nil, err
		}
		cleanup = func() { os.RemoveAll(tmp) }
	}
	spec.Env = jobEnvironment(spec.Env, tmp)
	return cleanup, nil
}
