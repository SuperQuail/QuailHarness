package proc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type process struct {
	processIO
	job, root windows.Handle
	stop      chan struct{}
	once      sync.Once
	done      chan struct{}
	code      int
	err       error
}

// The runner resolves its allowlisted tools before Start. Never search the
// working directory or PATH for a bare name passed directly to this layer.
func resolveProgram(s Spec) (string, error) {
	name := s.Argv[0]
	if filepath.IsAbs(name) {
		return exec.LookPath(name)
	}
	if strings.ContainsAny(name, `\/:`) {
		if filepath.VolumeName(name) != "" || os.IsPathSeparator(name[0]) {
			return "", os.ErrInvalid
		}
		path, err := filepath.Abs(filepath.Join(s.Dir, name))
		if err != nil {
			return "", err
		}
		return exec.LookPath(path)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	return exec.LookPath(filepath.Join(system, name))
}

func environmentBlock(env []string) ([]uint16, error) {
	if env == nil {
		return nil, nil
	}
	env = slices.Clone(env)
	slices.SortStableFunc(env, func(a, b string) int { return strings.Compare(strings.ToUpper(a), strings.ToUpper(b)) })
	var block []uint16
	for _, entry := range env {
		if entry == "" {
			return nil, os.ErrInvalid
		}
		part, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, err
		}
		block = append(block, part...)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0), nil
}

func Start(s Spec) (Process, error) {
	if len(s.Argv) == 0 || s.Argv[0] == "" {
		return nil, errors.New("missing executable")
	}
	path, err := resolveProgram(s)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", s.Argv[0], err)
	}
	app, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	cmdline := s.WindowsCmdLine
	if cmdline == "" {
		cmdline = windows.ComposeCommandLine(s.Argv)
	}
	line, err := windows.UTF16PtrFromString(cmdline)
	if err != nil {
		return nil, err
	}
	var dir *uint16
	if s.Dir != "" {
		dir, err = windows.UTF16PtrFromString(s.Dir)
		if err != nil {
			return nil, err
		}
	}
	var token windows.Token
	var cleanup func()
	started := false
	if s.Sandbox {
		token, cleanup, err = prepareSandbox(&s)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSandboxUnavailable, err)
		}
		defer func() {
			if !started && cleanup != nil {
				cleanup()
			}
		}()
		if token == 0 || cleanup == nil {
			return nil, errors.New("invalid sandbox credentials")
		}
	}
	env, err := environmentBlock(s.Env)
	if err != nil {
		return nil, err
	}
	job, err := newProcessJob()
	if err != nil {
		return nil, err
	}
	p := &process{job: job, stop: make(chan struct{}), done: make(chan struct{})}
	defer func() {
		if !started {
			windows.CloseHandle(job)
			p.drain()
		}
	}()
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	if err = attrs.Update(jobListAttribute, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return nil, fmt.Errorf("attach job: %w", err)
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrs.List()
	if err = p.setup(s, &si, attrs); err != nil {
		return nil, fmt.Errorf("process I/O: %w", err)
	}
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | windows.CREATE_UNICODE_ENVIRONMENT)
	if !s.TTY {
		// Windows PowerShell exits silently without a console, but a restricted
		// token cannot initialize a hidden console (STATUS_DLL_INIT_FAILED).
		if s.Sandbox {
			flags |= windows.DETACHED_PROCESS
		} else {
			flags |= windows.CREATE_NO_WINDOW
		}
	}
	if s.CheckStart != nil {
		if err = s.CheckStart(); err != nil {
			return nil, err
		}
	}
	var pi windows.ProcessInformation
	if s.Sandbox {
		err = windows.CreateProcessAsUser(token, app, line, nil, nil, !s.TTY, flags, unsafe.SliceData(env), dir, &si.StartupInfo, &pi)
	} else {
		err = windows.CreateProcess(app, line, nil, nil, !s.TTY, flags, unsafe.SliceData(env), dir, &si.StartupInfo, &pi)
	}
	if err != nil {
		return nil, fmt.Errorf("create process: %w", err)
	}
	defer windows.CloseHandle(pi.Thread)
	p.root = pi.Process
	p.closeChild()
	if _, err = windows.ResumeThread(pi.Thread); err != nil {
		return nil, errors.Join(err, terminateTree(job), windows.CloseHandle(pi.Process))
	}
	started = true
	go p.supervise(cleanup)
	return p, nil
}

func (p *process) supervise(cleanup func()) {
	defer close(p.done)
	exited := make(chan error, 1)
	go func() { _, err := windows.WaitForSingleObject(p.root, windows.INFINITE); exited <- err }()
	var waited bool
	select {
	case p.err = <-exited:
		waited = true
	case <-p.stop:
	}
	// Kill descendants before waiting for EOF, even on a normal root exit.
	// A timeout only releases the caller. The reaper retains exclusive
	// ownership of all handles and sandbox grants until the tree is gone.
	type result struct {
		code uint32
		err  error
	}
	finished := make(chan result, 1)
	go func() {
		var r result
		r.err = terminateTree(p.job)
		if r.err != nil {
			for {
				empty, err := jobEmpty(p.job)
				if err == nil && empty {
					break
				}
				windows.TerminateJobObject(p.job, 1)
				time.Sleep(time.Second)
			}
		}
		if !waited {
			r.err = errors.Join(r.err, <-exited)
		}
		r.err = errors.Join(r.err, windows.GetExitCodeProcess(p.root, &r.code), windows.CloseHandle(p.root), windows.CloseHandle(p.job))
		if cleanup != nil {
			cleanup()
		}
		p.drain()
		finished <- r
	}()
	select {
	case r := <-finished:
		p.code = int(r.code)
		p.err = errors.Join(p.err, r.err)
	case <-time.After(2 * reapTimeout):
		p.err = errors.Join(p.err, errors.New("process termination or output drain not confirmed"))
	}
}

func (p *process) Wait() (int, error) { <-p.done; return p.code, p.err }
func (p *process) Stop() error {
	p.once.Do(func() { close(p.stop) })
	select {
	case <-p.done:
		return p.err
	case <-time.After(2*reapTimeout + time.Second):
		return errors.New("process stop timed out")
	}
}
