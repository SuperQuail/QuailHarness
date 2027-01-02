package workbench

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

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
