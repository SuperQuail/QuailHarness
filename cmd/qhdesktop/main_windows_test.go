//go:build windows

package main

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type testWindow struct {
	attach func(string) error
	run    func() error
	quit   func()
}

func (w testWindow) Attach(url string) error { return w.attach(url) }
func (w testWindow) Run() error              { return w.run() }
func (w testWindow) Shutdown()               { w.quit() }

func TestDesktopEarlyLaunchAndHostFailure(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	thread := windows.GetCurrentThreadId()
	running, quit := make(chan struct{}), make(chan struct{})
	const address = "loopback-test-fragment"
	window := testWindow{
		attach: func(url string) error {
			if url != address || windows.GetCurrentThreadId() != thread {
				t.Error("attachment left the caller thread or changed the address")
			}
			return nil
		},
		run: func() error {
			if windows.GetCurrentThreadId() != thread {
				t.Error("message loop left the caller thread")
			}
			close(running)
			select {
			case <-quit:
			case <-ctx.Done():
				t.Error("host failure did not shut down the window")
			}
			return nil
		},
		quit: func() { close(quit) },
	}
	err := runDesktop(ctx, stop, window, func(launch func(string) error) error {
		if err := launch(address); err != nil {
			return err
		}
		// Simulate a background initializer that cannot finish until after
		// the window is running. Its failure still terminates the shell.
		select {
		case <-running:
		case <-ctx.Done():
			t.Error("window waited for initialization")
		}
		return errors.New(address)
	})
	if err == nil || strings.Contains(err.Error(), address) {
		t.Fatalf("unsanitized host failure %v", err)
	}
}

func TestDesktopFailureBeforeLaunch(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	err := runDesktop(ctx, stop, testWindow{}, func(func(string) error) error { return errors.New("private") })
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected startup error %v", err)
	}
}

func TestDesktopReleasesHostOnWindowExit(t *testing.T) {
	for _, stage := range []string{"attach", "loop", "normal"} {
		t.Run(stage, func(t *testing.T) {
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			window := testWindow{
				attach: func(string) error {
					if stage == "attach" {
						return errors.New("private")
					}
					return nil
				},
				run: func() error {
					if stage == "attach" {
						t.Error("message loop entered despite failed attachment")
					}
					if stage == "loop" {
						return errors.New("private")
					}
					return nil
				},
				quit: func() { t.Error("shutdown after message loop returned") },
			}
			released := false
			err := runDesktop(ctx, stop, window, func(launch func(string) error) error {
				attachErr := launch("private")
				if (attachErr != nil) != (stage == "attach") {
					t.Error("missing attachment acknowledgement")
				}
				<-ctx.Done()
				released = true
				return attachErr
			})
			if !released || ctx.Err() != context.Canceled || (err == nil) != (stage == "normal") || err != nil && strings.Contains(err.Error(), "private") {
				t.Fatalf("released=%v context=%v result=%v", released, ctx.Err(), err)
			}
		})
	}
}
