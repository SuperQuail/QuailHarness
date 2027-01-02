package ssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/superquail/quailharness/core"
)

// Use a private HOME and a real Linux binary. A cross-compiled test can run
// without the Go toolchain by supplying the matching QH_TEST_RUNNER.
func TestBundledRunnerLinux(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("no desktop bundle for this architecture")
	}
	binary := os.Getenv("QH_TEST_RUNNER")
	if binary == "" {
		binary = filepath.Join(t.TempDir(), "qh-runner")
		if output, err := exec.Command("go", "build", "-o", binary, "../../cmd/qh-runner").CombinedOutput(); err != nil {
			t.Fatalf("build: %v: %s", err, output)
		}
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	root := filepath.Join(t.TempDir(), "a 'quoted' $(unused) 项目")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	versions := filepath.Join(home, ".local", "bin", ".qh-runners")
	version := func(data []byte) string {
		return filepath.Join(versions, fmt.Sprintf("qh-runner-%x", sha256.Sum256(data)))
	}
	runner := version(data)
	bundle := fstest.MapFS{"linux-" + runtime.GOARCH + "/qh-runner": {Data: data}}
	cfg := Config{Host: "test", Root: root, NodeID: "ssh:test", Runners: bundle}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	open := func() (io.ReadWriteCloser, error) {
		return startProcess(exec.CommandContext(ctx, "/bin/sh", "-c", cfg.command()), false)
	}
	challenge := func() *Installation {
		t.Helper()
		_, err := dial(ctx, cfg, open)
		var pending *Installation
		if !errors.As(err, &pending) || pending.Arch() != runtime.GOARCH {
			t.Fatal("expected consent", err)
		}
		t.Cleanup(func() { pending.Close() })
		if _, err := os.Lstat(filepath.Join(home, ".local")); !os.IsNotExist(err) {
			t.Fatal("remote write before consent", err)
		}
		return pending
	}
	first := challenge()
	other := cfg
	other.Root = t.TempDir()
	if _, err := first.Confirm(ctx, other); !errors.Is(err, core.ErrDenied) {
		t.Fatal("changed root accepted", err)
	}
	first.Close()
	if _, err := first.Confirm(ctx, cfg); !errors.Is(err, core.ErrDenied) {
		t.Fatal("canceled consent reused", err)
	}
	pending, concurrent := challenge(), challenge()
	c, err := pending.Confirm(ctx, cfg)
	if err != nil {
		t.Fatal("install", err)
	}
	defer c.Close()
	if got, err := c.WorkspaceRoot(ctx, core.WorkspaceRef{}); err != nil || got != root {
		t.Fatal("workspace root", got, err)
	}
	if _, err := os.Stat("/usr/bin/bwrap"); os.IsNotExist(err) && slices.Contains(c.Capabilities(), "sandbox") {
		t.Fatal("advertised sandbox without bwrap")
	}
	if info, err := os.Stat(runner); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("executable permissions", info, err)
	}
	// A second client can confirm a stale "missing" offer after publication.
	if _, err := concurrent.Confirm(ctx, cfg); !errors.Is(err, core.ErrBusy) {
		t.Fatal("stale offer did not reuse the published runner", err)
	}
	if _, err := dial(ctx, cfg, open); !errors.Is(err, core.ErrBusy) {
		t.Fatal("two owners of the same workspace", err)
	}
	parallel, err := dial(ctx, other, open)
	if err != nil {
		t.Fatal("another workspace", err)
	}
	parallel.Close()
	cfg.Identity = c.Identity()
	c.Close()
	before, err := os.Stat(runner)
	if err != nil {
		t.Fatal(err)
	}
	again, err := dial(ctx, cfg, open)
	if err != nil {
		t.Fatal("reconnect", err)
	}
	again.Close()
	if after, err := os.Stat(runner); err != nil || !os.SameFile(before, after) {
		t.Fatal("identical binary was replaced", err)
	}
	withBundle := func(data []byte) Config {
		next := cfg
		next.Runners = fstest.MapFS{"linux-" + runtime.GOARCH + "/qh-runner": {Data: data}}
		return next
	}
	for _, broken := range [][]byte{[]byte("not executable"), []byte("#!/bin/sh\nexit 0\n")} {
		if _, err := dial(ctx, withBundle(broken), open); !errors.Is(err, ErrRunnerStartup) {
			t.Fatal("invalid runner accepted", err)
		}
		if _, err := os.Lstat(version(broken)); !os.IsNotExist(err) {
			t.Fatal("failed startup was published")
		}
	}
	// Different builds can deploy in parallel, including two publishers of
	// one digest. An ELF with a different trailer is still runnable.
	a, b := append(slices.Clone(data), 'A'), append(slices.Clone(data), 'B')
	var wg sync.WaitGroup
	for _, payload := range [][]byte{a, a, b} {
		next := withBundle(payload)
		next.Root, next.Identity = t.TempDir(), ""
		wg.Go(func() {
			client, err := dial(ctx, next, open)
			if err != nil {
				t.Error("concurrent deployment", err)
				return
			}
			client.Close()
		})
	}
	wg.Wait()
	for _, payload := range [][]byte{a, b, data} {
		if got, err := os.ReadFile(version(payload)); err != nil || !bytes.Equal(got, payload) {
			t.Fatal("incorrect binary", err)
		}
	}
	if entries, err := os.ReadDir(versions); err != nil || len(entries) != 3 {
		t.Fatal("unexpected staging files", entries, err)
	}
	older, err := dial(ctx, cfg, open)
	if err != nil {
		t.Fatal("old client after upgrade", err)
	}
	older.Close()
	if after, err := os.Stat(runner); err != nil || !os.SameFile(before, after) {
		t.Fatal("old client replaced its binary", err)
	}
	if err := os.WriteFile(runner+".new", []byte("custom"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(runner+".new", runner); err != nil {
		t.Fatal(err)
	}
	if _, err := dial(ctx, cfg, open); !errors.Is(err, ErrRunnerChanged) {
		t.Fatal("unexpected replacement", err)
	}
}

func TestDeploymentIntegrity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runner := filepath.Join(dir, "qh-runner")
	marker := filepath.Join(dir, ".qh-runner.sha256")
	manual := []byte("#!/bin/sh\nprintf '%s\\n' \"$1\"\n")
	if err := os.WriteFile(runner, manual, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Runners: fstest.MapFS{}}
	run := func(input string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", cfg.command())
		cmd.Stdin = bytes.NewBufferString(input)
		got, err := cmd.Output()
		return string(got), err
	}
	if got, err := run(""); err != nil || got != "QH1 manual\nbridge\n" {
		t.Fatal("manual service must keep its allowlist", got, err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(manual))
	if err := os.WriteFile(marker, []byte(hash+" missing\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{"truncated", "wrong digest"} {
		got, err := run(fmt.Sprintf("%x 12\n%s", sha256.Sum256([]byte("correct data")), payload))
		want := "QH1 " + runtime.GOARCH + " managed\nQH1 upload\nQH1 checksum\n"
		if err == nil || got != want {
			t.Fatal("bad upload accepted", got, err)
		}
		if data, err := os.ReadFile(runner); err != nil || !bytes.Equal(data, manual) {
			t.Fatal("old executable changed", err)
		}
		if entries, err := os.ReadDir(filepath.Join(dir, ".qh-runners")); err != nil || len(entries) != 0 {
			t.Fatal("staging files left behind", err)
		}
	}
	if err := os.Rename(runner, runner+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(runner+".old", runner); err != nil {
		t.Fatal(err)
	}
	if got, err := run(""); err == nil || got != "QH1 path\n" {
		t.Fatal("followed a runner symlink", got, err)
	}
}
