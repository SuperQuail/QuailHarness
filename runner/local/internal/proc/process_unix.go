//go:build (linux && !android) || (darwin && !ios)

package proc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type process struct {
	master     *os.File
	stop, done chan struct{}
	once       sync.Once
	code       int
	err        error
}

func Start(s Spec) (Process, error) {
	if len(s.Argv) == 0 || s.Argv[0] == "" {
		return nil, errors.New("missing executable")
	}
	if s.Sandbox {
		var err error
		s, err = sandbox(s, func(root, dir string) []string { return sandboxPrefix(root, dir, s.Trusted...) })
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSandboxUnavailable, err)
		}
	}
	cmd := exec.Command(s.Argv[0], s.Argv[1:]...)
	cmd.Dir, cmd.Env = s.Dir, s.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &process{stop: make(chan struct{}), done: make(chan struct{}), code: -1}
	var readers, children []*os.File
	var outputs []io.Writer
	defer func() {
		for _, f := range children {
			f.Close()
		}
	}()
	closeReaders := func() {
		for _, f := range readers {
			f.Close()
		}
	}
	if s.TTY {
		master, slave, err := openPTY()
		if err != nil {
			return nil, fmt.Errorf("open PTY: %w", err)
		}
		p.master = master
		readers, children = []*os.File{master}, []*os.File{slave}
		outputs = []io.Writer{s.Stdout}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	} else {
		outputs = []io.Writer{s.Stdout, s.Stderr}
		for range outputs {
			r, w, err := os.Pipe()
			if err != nil {
				closeReaders()
				return nil, err
			}
			readers, children = append(readers, r), append(children, w)
		}
		cmd.Stdout, cmd.Stderr = children[0], children[1]
	}
	if s.CheckStart != nil {
		if err := s.CheckStart(); err != nil {
			closeReaders()
			return nil, err
		}
	}
	if err := cmd.Start(); err != nil {
		closeReaders()
		return nil, err
	}
	// Own the pipes ourselves so reaping never waits for inherited descriptors.
	var drains sync.WaitGroup
	var outputMu sync.Mutex
	for i, r := range readers {
		dst := outputs[i]
		drains.Go(func() {
			buf := make([]byte, 32768)
			for {
				n, err := r.Read(buf)
				if n > 0 && dst != nil {
					outputMu.Lock()
					_, writeErr := dst.Write(buf[:n])
					outputMu.Unlock()
					if writeErr != nil {
						dst = nil
					}
				}
				if err != nil {
					return
				}
			}
		})
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	go func() {
		defer close(p.done)
		p.supervise(cmd, exited)
		// An escaped descendant might still hold a writer open.
		timer := time.AfterFunc(2*time.Second, closeReaders)
		drains.Wait()
		if !timer.Stop() && p.err == nil {
			p.err = errors.New("output descriptors remained open after process group exit")
		}
		closeReaders()
	}()
	return p, nil
}

func (p *process) supervise(cmd *exec.Cmd, exited <-chan error) {
	group := -cmd.Process.Pid
	reap := func(err error) {
		exited = nil
		var e *exec.ExitError
		if err != nil && !errors.As(err, &e) {
			p.err = err
			return
		}
		status := cmd.ProcessState.Sys().(syscall.WaitStatus)
		p.code = status.ExitStatus()
		if status.Signaled() {
			p.code = 128 + int(status.Signal())
		}
	}
	select {
	case err := <-exited:
		reap(err)
	case <-p.stop:
	}
	// Clean up residual group members even after a normal leader exit.
	if exited == nil && unix.Kill(group, 0) == unix.ESRCH {
		return
	}
	_ = unix.Kill(group, unix.SIGTERM)
	grace := time.NewTimer(300 * time.Millisecond)
	defer grace.Stop()
	limit := time.NewTimer(3 * time.Second)
	defer limit.Stop()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		if exited == nil && unix.Kill(group, 0) == unix.ESRCH {
			return
		}
		select {
		case err := <-exited:
			reap(err)
		case <-poll.C:
		case <-grace.C:
			_ = unix.Kill(group, unix.SIGKILL)
		case <-limit.C:
			p.err = fmt.Errorf("cannot confirm termination of process group %d", -group)
			return
		}
	}
}

func (p *process) Wait() (int, error) { <-p.done; return p.code, p.err }
func (p *process) Stop() error        { p.once.Do(func() { close(p.stop) }); <-p.done; return p.err }
func (p *process) Write(b []byte) (int, error) {
	if p.master == nil {
		return 0, errors.New("stdin requires a PTY")
	}
	return p.master.Write(b)
}
