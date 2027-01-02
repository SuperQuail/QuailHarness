package workbench

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
)

func cloneTestHost(t *testing.T) *host {
	t.Helper()
	data := t.TempDir()
	m, err := catalog.Open(t.Context(), catalog.Config{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	})
	return &host{mode: core.WorkspaceWrite, dataDir: data, manager: m}
}

func cloneTestLookup(ctx context.Context, network, name string) ([]netip.Addr, error) {
	deadline, ok := ctx.Deadline()
	if network != "ip" || name != "git.example.com." || !ok || time.Until(deadline) > 5*time.Minute {
		return nil, errors.New("unexpected lookup or unbounded context")
	}
	return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
}

func TestCloneProjectPermissionsAndURL(t *testing.T) {
	for _, mode := range []core.AccessMode{"", core.ReadOnly, "unknown"} {
		h := &host{mode: mode}
		if out, err := h.cloneProject(t.Context(), request{}); out != nil || !errors.Is(err, core.ErrDenied) {
			t.Fatalf("mode %q: %v %v", mode, out, err)
		}
	}
	for _, raw := range []string{
		"", "./repo", "//git.example.com/repo", "git@example.com:org/repo", "file:///tmp/repo",
		"ext::command", "https::helper", "http://git.example.com/repo", "ssh://git.example.com/repo",
		"https://me:" + "test@git.example.com/repo", "https://@git.example.com/repo", "https://me@git.example.com/repo",
		"https://git.example.com/repo?token=secret", "https://git.example.com/repo#", "https://git.example.com/repo?",
		"https://git.example.com:8443/repo", "https://git.example.com:/repo", "https://git.example.com./repo",
		"https://localhost/repo", "https://git.localhost/repo", "https://git.internal/repo", "https://metadata.google.internal/repo",
		"https://127.0.0.1/repo", "https://[::1]/repo", "https://169.254.169.254/repo", "https://0x7f.0x1/repo",
		"https://git.example.com/", "https://git.example.com/.git", "https://git.example.com/.hidden.git",
		"https://git.example.com/org/../repo", "https://git.example.com/org/%2e%2e", "https://git.example.com/a%2Fb",
		"https://git.example.com/a\\b", "https://git.example.com//repo", "https://git.example.com/repo//",
		"https://git.example.com/--upload-pack", "https://git.example.com/aux.txt.git", "https://git.example.com/LPT1.git",
		"https://git.example.com/repo:stream", "https://git.example.com/repo.", "https://git.example.com/o/evil\nrepo",
		"https://git.example.com/" + strings.Repeat("a", 256),
	} {
		if domain, name := cloneSource(raw); domain != "" || name != "" {
			t.Errorf("accepted %q as %q/%q", raw, domain, name)
		}
	}
	for _, raw := range []string{"https://git.example.com/a.b-c_d", "https://Git.Example.Com:443/team/sub/a.b-c_d.git/"} {
		if domain, name := cloneSource(raw); domain != "git.example.com" || name != "a.b-c_d" {
			t.Errorf("rejected %q", raw)
		}
	}
}

func TestCloneProjectNewWorkspace(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("catalog requires local git rev-parse")
	}
	h := cloneTestHost(t)
	parent := t.TempDir()
	for _, key := range []string{"GIT_CONFIG_COUNT", "GIT_DIR", "GIT_EXEC_PATH", "GIT_ASKPASS", "GIT_SSL_NO_VERIFY", "SSH_ASKPASS", "HTTPS_PROXY", "SECRET"} {
		t.Setenv(key, "forbidden-value")
	}
	var projectID string
	for _, mode := range []core.AccessMode{core.WorkspaceWrite, core.AutoApprove, core.FullAccess} {
		h.mode = mode
		name := "demo-" + string(mode)
		q := request{Root: parent, ProjectID: projectID, URL: "https://git.example.com/org/" + name + ".git"}
		target := filepath.Join(parent, name)
		out, err := h.cloneProjectWith(t.Context(), q, cloneTestLookup, func(cmd *exec.Cmd) error {
			if slices.Equal(cmd.Args[1:], []string{"--no-pager", "help", "--config"}) {
				// The local, offline option list must actually contain the pinning option.
				return cmd.Run()
			}
			files, err := os.ReadDir(cmd.Dir)
			if cmd.Dir != target || err != nil || len(files) != 0 || cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
				t.Fatalf("invalid clone destination or stdio: %v", err)
			}
			for _, arg := range []string{
				"core.hooksPath=" + os.DevNull, "core.attributesFile=" + os.DevNull, "core.fsmonitor=false", "core.symlinks=false",
				"filter.lfs.process=", "filter.lfs.smudge=", "credential.helper=", "credential.interactive=false", "core.askPass=",
				"http.proxy=", "http.followRedirects=false", "http.sslVerify=true", "http.curloptResolve=git.example.com:443:1.1.1.1",
				"protocol.allow=never", "protocol.https.allow=always", "submodule.recurse=false", "fetch.recurseSubmodules=false",
				"clone", "--no-local", "--template=", "--no-recurse-submodules",
			} {
				if !slices.Contains(cmd.Args, arg) {
					t.Errorf("missing git argument %q", arg)
				}
			}
			if !slices.Equal(cmd.Args[len(cmd.Args)-3:], []string{"--", q.URL, "."}) || strings.Contains(strings.Join(cmd.Env, "\n"), "forbidden-value") {
				t.Fatal("unsafe command arguments or inherited environment")
			}
			for _, env := range []string{"GIT_CEILING_DIRECTORIES=" + parent, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https", "GIT_LFS_SKIP_SMUDGE=1"} {
				if !slices.Contains(cmd.Env, env) {
					t.Errorf("missing git environment %q", env)
				}
			}
			// Simulate the checkout with a minimal repo for the catalog's local rev-parse.
			for _, sub := range []string{"objects", "refs"} {
				if err := os.MkdirAll(filepath.Join(target, ".git", sub), 0700); err != nil {
					t.Fatal(err)
				}
			}
			return os.WriteFile(filepath.Join(target, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0600)
		})
		if err != nil {
			t.Fatal(err)
		}
		id, _ := out["workspaceID"].(string)
		w, err := h.manager.Workspace(t.Context(), id)
		if err != nil || id == "" || w.Root != target || w.Name != name || w.Host != "" || w.RepositoryID == "" || w.ProjectID == "" || w.ProjectID != out["projectID"] || projectID != "" && projectID != w.ProjectID {
			t.Fatalf("registration mismatch: %+v %v %v", w, out, err)
		}
		projectID = w.ProjectID
	}
}

func TestCloneProjectRejectsBeforeLookup(t *testing.T) {
	h := cloneTestHost(t)
	parent := t.TempDir()
	sentinel := filepath.Join(parent, "existing")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(parent, "empty"), filepath.Join(parent, ".git"), filepath.Join(parent, ".agents", "worktrees"), filepath.Join(h.dataDir, "private")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const raw = "https://git.example.com/org/demo.git"
	deny := func(q request) {
		t.Helper()
		// A nil lookup/run would panic on any attempt to contact the remote.
		if out, err := h.cloneProjectWith(t.Context(), q, nil, nil); out != nil || err != errCloneProject && err != core.ErrNotFound {
			t.Fatalf("unsafe request: %+v %v %v", q, out, err)
		}
	}
	for _, root := range []string{"", ".", "relative", parent + string(filepath.Separator) + "..", filepath.Join(parent, "missing"), sentinel, h.dataDir, filepath.Join(h.dataDir, "private"), filepath.Join(parent, ".git"), filepath.Join(parent, ".agents", "worktrees")} {
		deny(request{Root: root, URL: raw})
	}
	deny(request{Root: parent, URL: raw, Host: "remote"})
	deny(request{Root: parent, URL: raw, ProjectID: "missing"})
	deny(request{Root: parent, URL: "https://token@git.example.com/org/demo.git"})
	deny(request{Root: parent, URL: "https://git.example.com/org/empty.git"})
	deny(request{Root: parent, URL: "https://git.example.com/org/existing.git"})
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "untouched" {
		t.Fatalf("changed preexisting file: %v", err)
	}
	if err := os.Symlink(h.dataDir, filepath.Join(parent, "link")); err == nil {
		deny(request{Root: parent, URL: "https://git.example.com/org/link.git"})
		deny(request{Root: filepath.Join(parent, "link"), URL: raw})
	}
	workspace := t.TempDir()
	if _, err := h.manager.OpenWorkspace(t.Context(), catalog.OpenInput{Root: workspace}); err != nil {
		t.Fatal(err)
	}
	deny(request{Root: workspace, URL: raw})
}

func TestCloneProjectDNSAndFailure(t *testing.T) {
	h := cloneTestHost(t)
	q := request{Root: t.TempDir(), URL: "https://git.example.com/org/demo.git"}
	target := filepath.Join(q.Root, "demo")
	for _, addr := range []string{"0.0.0.1", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.168.0.1", "192.0.2.1", "224.0.0.1", "255.255.255.255", "::1", "::ffff:127.0.0.1", "fc00::1", "fe80::1", "2001:db8::1", "2002:7f00:1::"} {
		lookup := func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr(addr)}, nil
		}
		if out, err := h.cloneProjectWith(t.Context(), q, lookup, nil); out != nil || err != errCloneProject {
			t.Fatalf("accepted mixed result %s", addr)
		}
	}
	if out, err := h.cloneProjectWith(t.Context(), q, cloneTestLookup, func(cmd *exec.Cmd) error {
		if !slices.Contains(cmd.Args, "help") {
			t.Fatal("ran a clone without curloptResolve support")
		}
		return nil
	}); out != nil || err != errCloneProject {
		t.Fatal("accepted Git without DNS pinning")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if out, err := h.cloneProjectWith(ctx, q, cloneTestLookup, func(cmd *exec.Cmd) error {
		if slices.Contains(cmd.Args, "help") {
			_, err := cmd.Stdout.Write([]byte("http.curloptResolve\n"))
			return err
		}
		cancel()
		return errors.New("private command output")
	}); out != nil || err != context.Canceled {
		t.Fatalf("did not cancel: %v %v", out, err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty reservation remains: %v", err)
	}
	if out, err := h.cloneProjectWith(t.Context(), q, cloneTestLookup, func(cmd *exec.Cmd) error {
		if slices.Contains(cmd.Args, "help") {
			_, err := cmd.Stdout.Write([]byte("http.curloptResolve\n"))
			return err
		}
		if err := os.WriteFile(filepath.Join(target, "keep"), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		return errors.New("secret " + target + q.URL)
	}); out != nil || err != errCloneProject {
		t.Fatalf("leaked failure: %v %v", out, err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "keep")); err != nil || string(data) != "keep" {
		t.Fatal("removed user content during cleanup")
	}
	if ws, err := h.manager.ListWorkspaces(t.Context()); err != nil || len(ws) != 0 {
		t.Fatal("registered a failed clone")
	}
}

func TestCloneProjectDestinationRace(t *testing.T) {
	h := cloneTestHost(t)
	q := request{Root: t.TempDir(), URL: "https://git.example.com/org/demo.git"}
	target := filepath.Join(q.Root, "demo")
	// Another writer creates even an empty directory between validation and Git.
	var created os.FileInfo
	lookup := func(ctx context.Context, network, name string) ([]netip.Addr, error) {
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		var err error
		created, err = os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		return cloneTestLookup(ctx, network, name)
	}
	out, err := h.cloneProjectWith(t.Context(), q, lookup, func(*exec.Cmd) error {
		t.Fatal("invoked Git on another writer's directory")
		return nil
	})
	if out != nil || err != errCloneProject || created == nil {
		t.Fatalf("unexpected result: %v %v", out, err)
	}
	if after, err := os.Stat(target); err != nil || !os.SameFile(created, after) {
		t.Fatal("concurrent destination replaced or removed")
	}
}

func isolatedSSHHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if got, err := os.UserHomeDir(); err != nil || got != home {
		t.Fatal("test home was not isolated")
	}
	return home
}

func TestSSHHostsExplicitAliasesOnly(t *testing.T) {
	home := isolatedSSHHome(t)
	h := &host{}
	if out, err := h.sshHosts(); out != nil || err != core.ErrDenied {
		t.Fatalf("SSH disabled: %v %v", out, err)
	}
	h.ssh = true
	check := func(want ...string) {
		t.Helper()
		out, err := h.sshHosts()
		hosts, ok := out["hosts"].([]string)
		if err != nil || len(out) != 1 || !ok || hosts == nil || !slices.Equal(hosts, want) {
			t.Fatalf("got %v %v, want aliases %v", out, err, want)
		}
	}
	check()
	dir := filepath.Join(home, ".ssh")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	check()
	if err := os.WriteFile(filepath.Join(dir, "extra"), []byte("Host hidden\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config := `# Host secret
  Host Alpha beta-1 *.domain !negated * ? [abc] # ignore
    HostName target.example.com
    User nobody
    IdentityFile ~/.ssh/id_example
    ProxyCommand echo private
  Include extra
  Match exec "echo Host command"
  Match host ignored
  hOsT = ALPHA server_2 "dev.example.org" 'quoted' "not an alias"
  Host=prod # comment with a \path
  Host wild*"not an alias"
  Host "bad#name" prod
  Host -option user@domain /path port:22 %h bad,value
  HostName other
`
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(strings.ReplaceAll(config, "\n", "\r\n")), 0600); err != nil {
		t.Fatal(err)
	}
	check("Alpha", "beta-1", "server_2", "dev.example.org", "quoted", "prod")
}

func TestSSHHostsRejectsUnsafeConfig(t *testing.T) {
	h := &host{ssh: true}
	for _, kind := range []string{"folder-link", "file-link", "directory", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			home := isolatedSSHHome(t)
			dir := filepath.Join(home, ".ssh")
			config := filepath.Join(dir, "config")
			if kind != "folder-link" {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			switch kind {
			case "directory":
				if err := os.Mkdir(config, 0700); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				if err := os.WriteFile(config, []byte("Host hidden\n"+strings.Repeat("#", 1<<20)), 0600); err != nil {
					t.Fatal(err)
				}
			default:
				other := t.TempDir()
				source := filepath.Join(other, "config")
				if err := os.WriteFile(source, []byte("Host hidden\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if kind == "folder-link" {
					source, config = other, dir
				}
				if err := os.Symlink(source, config); err != nil {
					t.Skip("temporary symlink unavailable")
				}
			}
			if out, err := h.sshHosts(); out != nil || err != core.ErrDenied {
				t.Fatalf("unsafe SSH config accepted: %v %v", out, err)
			}
		})
	}
}
