package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestWALReadersOverlapWriter(t *testing.T) {
	for _, count := range []int{4, 8} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cfg := Config{DataDir: t.TempDir()}
			if count != 4 {
				cfg.SQLiteReaders = count
			}
			e := mustOpen(t, cfg)
			set := func(v string) error {
				return e.store.Update(ctx, func(tx Transaction) error { return tx.Put("test", "key", []byte(v)) })
			}
			if err := set("before"); err != nil {
				t.Fatal(err)
			}
			ready, done := make(chan error, count), make(chan error, count)
			release := make(chan struct{})
			for range count {
				go func() {
					done <- e.store.View(ctx, func(r Reader) error {
						v, err := r.Get("test", "key")
						if err != nil || string(v) != "before" {
							return fmt.Errorf("first: %q %v", v, err)
						}
						ready <- nil
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-release:
						}
						v, err = r.Get("test", "key")
						if err != nil || string(v) != "before" {
							return fmt.Errorf("snapshot changed: %q %v", v, err)
						}
						return nil
					})
				}()
			}
			for range count {
				select {
				case <-ready:
				case err := <-done:
					t.Fatal(err)
				case <-ctx.Done():
					t.Fatal("readers serialized")
				}
			}
			if err := set("after"); err != nil {
				t.Fatal(err)
			}
			close(release)
			for range count {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			if err := e.store.View(ctx, func(r Reader) error {
				v, err := r.Get("test", "key")
				if err != nil || string(v) != "after" {
					return fmt.Errorf("new snapshot: %q %v", v, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Use an actual second process so a process-local mutex cannot satisfy this test.
func TestWALProcessExchange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const env = "QUAIL_TEST_WAL_DIRECTORY"
	if dir := os.Getenv(env); dir != "" {
		e := mustOpen(t, Config{DataDir: dir, ModelID: "host", Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			t.Error("live parent's request must not be relaunched")
			return core.Reply{}, core.ErrInvalid
		})})
		if _, err := e.Models().SaveProvider(ctx, Provider{Preset: "magpie"}); err != nil {
			t.Fatal(err)
		}
		active, err := e.Sessions().Get(ctx, "active")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = active.Send(ctx, "busy"); !errors.Is(err, core.ErrBusy) {
			t.Fatal(err)
		}
		if r, err := active.Send(ctx, "original", Key("process")); err != nil || r.State != "Running" {
			t.Fatal(r, err)
		}
		s, err := e.Sessions().Create(ctx, SessionConfig{ID: "other", Scope: "proj", ModelID: "mock/demo", Title: "CLI"})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.Chat(ctx, "shared")
		if err != nil || r.Text != "shared" {
			t.Fatal(r, err)
		}
		return
	}
	dir := t.TempDir()
	ready, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	e := mustOpen(t, Config{DataDir: dir, Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		if calls.Add(1) == 1 {
			close(ready)
		}
		select {
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		case <-release:
			return core.Reply{Text: "once"}, nil
		}
	})})
	active, err := e.Session(ctx, "active")
	if err != nil {
		t.Fatal(err)
	}
	run, err := active.Send(ctx, "original", Key("process"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWALProcessExchange$")
	cmd.Env = append(os.Environ(), env+"="+dir)
	out, err := cmd.CombinedOutput()
	close(release)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.Text != "once" || calls.Load() != 1 {
		t.Fatal(result, err, calls.Load())
	}
	providers, err := e.Models().Providers(ctx)
	if err != nil || len(providers) != 1 || providers[0].ID != "magpie" {
		t.Fatal(providers, err)
	}
	page, err := e.Sessions().List(ctx, "proj", Page{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "CLI" || page.Items[0].UpdatedAt.IsZero() {
		t.Fatal(page, err)
	}
	s, err := e.Sessions().Get(ctx, page.Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	history, err := s.Messages(ctx, Page{Limit: 1})
	if err != nil || len(history.Items) != 1 || history.Items[0].Text != "shared" || history.Next != "1" {
		t.Fatal(history, err)
	}
	next, err := s.Messages(ctx, Page{After: history.Next})
	if err != nil || len(next.Items) != 1 || next.Items[0].Role != "assistant" {
		t.Fatal(next, err)
	}
	if result, err := s.Chat(ctx, "follow up"); err != nil || result.Text != "follow up" {
		t.Fatal(result, err)
	}
	updated, err := e.Sessions().List(ctx, "proj", Page{})
	if err != nil || len(updated.Items) != 1 || updated.Items[0].Version <= page.Items[0].Version || updated.Items[0].UpdatedAt.Before(page.Items[0].UpdatedAt) {
		t.Fatal(updated, err)
	}
	checkTranscript(t, transcriptPath(t, e, s.ID), 5)
}

// Compare reader counts under the same number of callers (-cpu=8).
func BenchmarkProvidersWAL(b *testing.B) {
	for _, n := range []int{4, 8} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			e, err := Open(b.Context(), Config{DataDir: b.TempDir(), SQLiteReaders: n})
			if err != nil {
				b.Fatal(err)
			}
			defer e.Close()
			providers := e.Models()
			for _, p := range BuiltinProviders() {
				if p.Endpoint == "" {
					p.Endpoint = "https://example.invalid/v1"
				}
				if _, err := providers.SaveProvider(b.Context(), p); err != nil {
					b.Fatal(err)
				}
			}
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if _, err := providers.Providers(b.Context()); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

func TestWALConcurrentWriters(t *testing.T) {
	ctx := integrationContext(t)
	const env = "QUAIL_TEST_WAL_WRITERS"
	dir := os.Getenv(env)
	child := dir != ""
	if !child {
		dir = t.TempDir()
	}
	e := mustOpen(t, Config{DataDir: dir})
	const iterations = 30
	increment := func() error {
		return e.update(ctx, func(tx Transaction) error {
			n, err := get[int](tx, "wal_test", "counter")
			if err != nil {
				return err
			}
			return put(tx, "wal_test", "counter", n+1)
		})
	}
	if child {
		for range iterations {
			if err := increment(); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	if err := e.update(ctx, func(tx Transaction) error { return put(tx, "wal_test", "counter", 0) }); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWALConcurrentWriters$")
	cmd.Env = append(os.Environ(), env+"="+dir)
	done := make(chan error, 1)
	go func() {
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		done <- err
	}()
	for range iterations {
		if err := increment(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n, err := read[int](ctx, e, "wal_test", "counter"); err != nil || n != iterations*2 {
		t.Fatal(n, err)
	}
}

func TestWALOwnerCrashLostReceipt(t *testing.T) {
	ctx := integrationContext(t)
	const env = "QUAIL_TEST_WAL_CRASH"
	const lost = 17
	if dir := os.Getenv(env); dir != "" {
		e := mustOpen(t, Config{DataDir: dir, Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			os.Exit(lost) // No Close, no receipt. The OS must release the owner lock.
			return core.Reply{}, nil
		})})
		s := mustCreate(t, e, SessionConfig{ID: "crash"})
		_, err := s.Chat(ctx, "once", Key("crash-test"))
		t.Fatal("expected child to exit", err)
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWALOwnerCrashLostReceipt$")
	cmd.Env = append(os.Environ(), env+"="+dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != lost {
		t.Fatalf("child exit: %v %s", err, out)
	}
	e := mustOpen(t, Config{DataDir: dir, Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		t.Error("redelivered an unacknowledged request")
		return core.Reply{}, core.ErrInvalid
	})})
	s, err := e.Sessions().Get(ctx, "crash")
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, "once", Key("crash-test"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Unknown" || result.Usage.UnknownCount != 1 {
		t.Fatal(result, err)
	}
	checkTimelinePages(t, s, 1)
	page, err := s.DisplayTimelinePage(ctx, "", 1)
	if err != nil || page.Failures[run.ID].State != "Unknown" || len(page.Messages) != 1 || page.Messages[0].Text != "once" {
		t.Fatal("lost receipt must keep its input and unknown outcome", page, err)
	}
}

func TestWALPeerCancel(t *testing.T) {
	ctx := integrationContext(t)
	started := make(chan struct{})
	cfg := Config{DataDir: t.TempDir(), Model: core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		close(started)
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	})}
	e := mustOpen(t, cfg)
	peer := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	run, err := s.Send(ctx, "cancel this")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	current, err := peer.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = peer.Runs().Cancel(ctx, run.ID, "stop", Expect(current.Version)); err != nil {
		t.Fatal(err)
	}
	result, err := peer.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Cancelled" {
		t.Fatal(result, err)
	}
}
