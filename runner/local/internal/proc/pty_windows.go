package proc

import (
	"errors"
	"io"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type processIO struct {
	child   []*os.File
	input   *os.File
	console windows.Handle
	outputs sync.WaitGroup
	writer  sync.Mutex
}

// CreatePipe with nil security attributes starts with both ends private.
// ConPTY requires synchronous pipes.
func processPipe() (*os.File, *os.File, error) {
	var read, write windows.Handle
	if err := windows.CreatePipe(&read, &write, nil, 0); err != nil {
		return nil, nil, err
	}
	return os.NewFile(uintptr(read), "proc-read"), os.NewFile(uintptr(write), "proc-write"), nil
}

func (p *processIO) output(dst io.Writer) (windows.Handle, error) {
	r, w, err := processPipe()
	if err != nil {
		return 0, err
	}
	p.child = append(p.child, w)
	if dst == nil {
		dst = io.Discard
	}
	p.outputs.Go(func() {
		defer r.Close()
		buf := make([]byte, 32*1024)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				// The caller may share one writer between stdout and stderr.
				p.writer.Lock()
				written, writeErr := dst.Write(buf[:n])
				p.writer.Unlock()
				if writeErr != nil || written != n {
					dst = io.Discard
				}
			}
			if err != nil {
				return
			}
		}
	})
	return windows.Handle(w.Fd()), nil
}

func (p *processIO) setup(s Spec, si *windows.StartupInfoEx, attrs *windows.ProcThreadAttributeListContainer) error {
	r, w, err := processPipe()
	if err != nil {
		return err
	}
	p.child = append(p.child, r)
	if s.TTY {
		p.input = w
	} else {
		w.Close()
	}
	in := windows.Handle(r.Fd())
	out, err := p.output(s.Stdout)
	if err != nil {
		return err
	}
	if s.TTY {
		// Explicit null standard handles let ConPTY initialize all three even
		// when the runner itself has redirected stdin and stdout.
		si.Flags = windows.STARTF_USESTDHANDLES
		kernel := windows.NewLazySystemDLL("kernel32.dll")
		for _, name := range []string{"CreatePseudoConsole", "ClosePseudoConsole"} {
			if err := kernel.NewProc(name).Find(); err != nil {
				return err
			}
		}
		if err := windows.CreatePseudoConsole(windows.Coord{X: 120, Y: 30}, in, out, 0, &p.console); err != nil {
			return err
		}
		// Unlike HANDLE_LIST this attribute takes the opaque HPCON value itself.
		console := *(*unsafe.Pointer)(unsafe.Pointer(&p.console))
		return attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, console, unsafe.Sizeof(p.console))
	}
	stderr, err := p.output(s.Stderr)
	if err != nil {
		return err
	}
	handles := [3]windows.Handle{in, out, stderr}
	for _, h := range handles {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return err
		}
	}
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = in, out, stderr
	return attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles))
}

func (p *processIO) closeChild() {
	for _, file := range p.child {
		file.Close()
	}
	p.child = nil
}

func (p *processIO) drain() {
	p.closeChild()
	// Keep the reader active during ClosePseudoConsole, which can flush output
	// synchronously. Closing the console also releases blocked input writes.
	if p.console != 0 {
		windows.ClosePseudoConsole(p.console)
	}
	if p.input != nil {
		p.input.Close()
	}
	p.outputs.Wait()
}

func (p *processIO) Write(b []byte) (int, error) {
	if p.input == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := p.input.Write(b)
	if errors.Is(err, os.ErrClosed) {
		return n, io.ErrClosedPipe
	}
	return n, err
}
