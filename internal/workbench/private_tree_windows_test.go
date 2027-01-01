package workbench

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivateTreeAccessAndJunctions(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	startupCheck(t, err)
	sid := user.User.Sid.String()
	trustee := testSDDLTrustee(t, sid)
	read := func(path string) string {
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		startupCheck(t, err)
		return strings.ReplaceAll(sd.String(), ";;;"+trustee+")", ";;;ME)")
	}
	put := func(path, acl string, protected bool) {
		sd, err := windows.SecurityDescriptorFromString(strings.ReplaceAll(acl, "ME", sid))
		startupCheck(t, err)
		d, _, err := sd.DACL()
		startupCheck(t, err)
		flags := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
		if protected {
			flags |= windows.PROTECTED_DACL_SECURITY_INFORMATION
		} else {
			flags |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
		}
		startupCheck(t, windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, flags, nil, nil, d, nil))
	}
	for _, mode := range []string{"healthy", "private-file", "private-nested", "root", "explicit", "protected-file", "nested", "no-propagation", "outside-junction", "junction-root", "parent-fa-child-inherit-fr"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			startupCheck(t, privateDir(root))
			startupCheck(t, os.WriteFile(filepath.Join(root, "workbench.lock"), nil, 0600))
			child := filepath.Join(root, "workspaces", "ws0", "engine", "projects")
			file := filepath.Join(child, "0.jsonl")
			startupCheck(t, os.MkdirAll(child, 0700))
			startupCheck(t, os.WriteFile(file, []byte("body"), 0600))
			extra := t.TempDir()
			outside := filepath.Join(extra, "marker")
			startupCheck(t, os.WriteFile(outside, []byte("outside-unchanged"), 0600))
			original, rootACL := read(outside), read(extra)
			switch mode {
			case "private-file":
				put(file, "D:P(A;;FA;;;ME)", true)
			case "private-nested":
				put(child, "D:P(A;OICI;FA;;;ME)", true)
			case "root":
				put(root, "D:P(A;OICI;FA;;;ME)(A;OICI;FR;;;WD)", true)
			case "explicit", "protected-file":
				put(file, "D:P(A;;FA;;;ME)(A;;FR;;;WD)", mode == "protected-file")
			case "nested":
				put(child, "D:P(A;OICI;FA;;;ME)(A;OICI;FR;;;WD)", true)
			case "no-propagation":
				// The file loses its inherited access. Restore it after the assertions
				// so Go 1.26 can open it for deletion during TempDir cleanup.
				defer put(file, "D:P(A;;FA;;;ME)", true)
				put(child, "D:P(A;;FA;;;ME)", true)
			case "parent-fa-child-inherit-fr":
				put(child, "D:P(A;;FA;;;ME)(A;OICIIO;FR;;;ME)", true)
				initial, parent := read(file), read(child)
				if initial != "D:AI(A;ID;FR;;;ME)" || !strings.Contains(parent, "(A;;FA;;;ME)") {
					t.Fatal("required parent/child ACL not established")
				}
				err := privateDir(root)
				payload, readErr := os.ReadFile(file)
				if err == nil || initial != read(file) || read(child) != parent || readErr != nil || string(payload) != "body" {
					t.Fatalf("accepted=%v fileChanged=%v parentChanged=%v contentChanged=%v", err == nil, initial != read(file), read(child) != parent, readErr != nil || string(payload) != "body")
				}
				return
			case "outside-junction", "junction-root":
				link := filepath.Join(root, "target")
				startupCheck(t, exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, extra).Run())
				defer os.Remove(link)
				if mode == "junction-root" {
					root = link
				}
			}
			pre := read(file)
			if strings.Contains(mode, "junction") {
				pre = "junction"
			}
			err := privateDir(root)
			payload, errRead := os.ReadFile(outside)
			entries, errDir := os.ReadDir(extra)
			if read(outside) != original || read(extra) != rootACL || errRead != nil || errDir != nil || len(entries) != 1 || string(payload) != "outside-unchanged" {
				t.Fatal("external permissions or content changed")
			}
			if mode == "junction-root" || mode == "outside-junction" {
				if err == nil {
					t.Error("accepted junction under data root")
				}
				return
			}
			if err != nil {
				if mode == "healthy" || strings.HasPrefix(mode, "private-") {
					t.Fatal(err)
				}
				t.Log("fail closed")
				return
			}
			newer := filepath.Join(child, "new")
			startupCheck(t, os.WriteFile(newer, nil, 0600))
			for _, p := range []string{root, child, file, newer} {
				v := read(p)
				if strings.Contains(v, ";;;WD)") || !strings.Contains(v, ";FA;;;ME)") || (p == root || p == child) && !strings.Contains(v, "OICI") {
					t.Errorf("%s unsafe, file before=%s now=%s", filepath.Base(p), pre, v)
				}
			}
		})
	}
}
