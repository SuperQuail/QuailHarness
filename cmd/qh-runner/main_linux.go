package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/superquail/quailharness/runner/ssh"
)

func main() {
	syscall.Umask(0077)
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "bridge":
		err = ssh.Bridge(os.Stdin, os.Stdout)
	case len(os.Args) == 2 && os.Args[1] == "session":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt, syscall.SIGHUP)
		defer stop()
		// A successful exec, not the bootstrap shell, acknowledges startup.
		if _, err = fmt.Fprintln(os.Stdout, "QH1 ready"); err == nil {
			err = ssh.Session(ctx, os.Stdin, os.Stdout)
		}
	case len(os.Args) >= 4 && len(os.Args)%2 == 0 && os.Args[1] == "serve":
		var roots []string
		for i := 2; i < len(os.Args); i += 2 {
			if os.Args[i] != "--root" {
				fmt.Fprintln(os.Stderr, "expected --root /absolute/path")
				os.Exit(2)
			}
			roots = append(roots, os.Args[i+1])
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		err = ssh.Serve(ctx, roots...)
	default:
		fmt.Fprintln(os.Stderr, "usage: qh-runner serve --root /absolute/path | bridge | session")
		os.Exit(2)
	}
	if err != nil {
		if err == ssh.ErrSocketProc {
			fmt.Fprintln(os.Stderr, "qh-runner:", err)
		} else {
			fmt.Fprintln(os.Stderr, "qh-runner: service unavailable or workspace rejected")
		}
		os.Exit(1)
	}
}
