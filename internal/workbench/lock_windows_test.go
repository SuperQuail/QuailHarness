package workbench

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Windows may render a SID as an SDDL alias (e.g. LA for the built-in
// administrator). Use the same spelling when comparing serialized ACLs.
func testSDDLTrustee(t *testing.T, sid string) string {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid)
	if err != nil {
		t.Fatal(err)
	}
	name, ok := strings.CutPrefix(sd.String(), "O:")
	if !ok || name == "" {
		t.Fatalf("unexpected SDDL owner %q", sd.String())
	}
	return name
}

func privateTree(t testing.TB, files int) string {
	t.Helper()
	dir := t.TempDir()
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workbench.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for i := range files {
		child := filepath.Join(dir, "workspaces", fmt.Sprintf("ws%d", i/20), "engine", "projects")
		if i%20 == 0 {
			if err := os.MkdirAll(child, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(child, fmt.Sprintf("%d.jsonl", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestPrivateDirWindowsProtection(t *testing.T) {
	dir := privateTree(t, 1)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	for range 2 {
		if err := privateDir(dir); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]string{
			dir:                              "D:PAI(A;OICI;FA;;;" + sid + ")",
			filepath.Join(dir, "workspaces"): "D:AI(A;OICIID;FA;;;" + sid + ")",
			filepath.Join(dir, "workspaces", "ws0", "engine", "projects", "0.jsonl"): "D:AI(A;ID;FA;;;" + sid + ")",
		} {
			sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
			if err != nil {
				t.Fatal(err)
			}
			expected, err := windows.SecurityDescriptorFromString(want)
			if err != nil || sd.String() != expected.String() {
				t.Error("unexpected private ACL", filepath.Base(path), strings.ReplaceAll(sd.String(), sid, "CURRENT"), err)
			}
		}
	}
}

func TestPrivateDirRejectsHardlinkedChild(t *testing.T) {
	dir := privateTree(t, 1)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	if !privateTreeMatches(dir, sid) {
		t.Fatal("fresh private tree failed verification")
	}
	// Stage a child with read-only inherited permissions for the same user.
	// A second directory link preserves the original security descriptor.
	staging := t.TempDir()
	src := filepath.Join(staging, "sample")
	if err := os.WriteFile(src, nil, 0600); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + sid + ")(A;OICIIO;FR;;;" + sid + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "workspaces", "ws0", "engine", "projects", "moved")
	if err := os.Link(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(staging, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	moved, err := windows.GetNamedSecurityInfo(dst, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || moved.String() != "D:AI(A;ID;FR;;;"+testSDDLTrustee(t, sid)+")" {
		t.Fatal("fixture did not retain its original read-only inheritance", err)
	}
	if privateTreeMatches(dir, sid) {
		t.Fatal("changed descendant went unnoticed under a protected root")
	}
	if err := privateDir(dir); err == nil {
		t.Fatal("linked outside file accepted")
	}
	outside, err := windows.GetNamedSecurityInfo(src, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || outside.String() != moved.String() {
		t.Fatal("external ACL changed", err)
	}
}

func BenchmarkPrivateDirWindows(b *testing.B) {
	for _, files := range []int{0, 1000, 10000} {
		b.Run(fmt.Sprint(files), func(b *testing.B) {
			dir := privateTree(b, files)
			for b.Loop() {
				if err := privateDir(dir); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func readPrivateTestACL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func TestPrivateDirRepairsIndividualObjects(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	trustee := testSDDLTrustee(t, sid)
	for _, tc := range []struct {
		name, acl         string
		folder, inherited bool
	}{
		{"explicit", "(A;;FA;;;USER)(A;;FR;;;WD)", false, true},
		{"protected", "(A;;FA;;;USER)(A;;FR;;;WD)", false, false},
		{"inheritable", "(A;OICI;FA;;;USER)(A;OICI;FR;;;WD)", true, false},
		{"missing-flags", "(A;;FA;;;USER)", true, false},
		{"private-folder", "(A;OICI;FA;;;USER)", true, false},
		{"private-file", "(A;;FA;;;USER)", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := privateTree(t, 1)
			folder := filepath.Join(dir, "workspaces", "ws0", "engine", "projects")
			file := filepath.Join(folder, "0.jsonl")
			path := file
			if tc.folder {
				path = folder
			}
			sd, err := windows.SecurityDescriptorFromString("D:P" + strings.ReplaceAll(tc.acl, "USER", sid))
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := sd.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "missing-flags" {
				// Keep the existing file accessible while disabling the
				// parent's inheritance. An inaccessible child must fail closed.
				if err := windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
					t.Fatal(err)
				}
			}
			flag := windows.SECURITY_INFORMATION(windows.PROTECTED_DACL_SECURITY_INFORMATION)
			if tc.inherited {
				flag = windows.UNPROTECTED_DACL_SECURITY_INFORMATION
			}
			if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|flag, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(tc.acl, "WD") && !strings.Contains(readPrivateTestACL(t, path), ";;;WD)") {
				t.Fatal("fixture did not install public access")
			}
			if err := privateDir(dir); err != nil {
				t.Fatal(err)
			}
			created := filepath.Join(folder, "after")
			if err := os.WriteFile(created, nil, 0600); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{folder, file, created} {
				v := readPrivateTestACL(t, n)
				if strings.Count(v, "(") != 1 || !strings.Contains(v, ";FA;;;"+trustee+")") || n == folder && !strings.Contains(v, "OICI") {
					t.Fatal("unsafe permissions on", filepath.Base(n))
				}
			}
		})
	}
}

func TestPrivateDirDoesNotExpandRights(t *testing.T) {
	root := privateTree(t, 1)
	file := filepath.Join(root, "workspaces", "ws0", "engine", "projects", "0.jsonl")
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FR;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	before := readPrivateTestACL(t, file)
	if err := privateDir(root); err == nil || readPrivateTestACL(t, file) != before {
		t.Fatal("read-only child was accepted or granted more rights")
	}
}

func TestPrivateDirRejectsInheritedReadOnly(t *testing.T) {
	root := privateTree(t, 1)
	dir := filepath.Join(root, "workspaces", "ws0", "engine", "projects")
	file := filepath.Join(dir, "0.jsonl")
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + sid + ")(A;OIIO;FR;;;" + sid + ")")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	before := readPrivateTestACL(t, file)
	if !strings.Contains(before, ";FR;;;") || strings.Contains(before, ";FA;;;") {
		t.Fatal("fixture was not read-only")
	}
	err = privateDir(root)
	if readPrivateTestACL(t, file) != before {
		t.Fatal("inherited read-only child was modified", err)
	}
	if err == nil {
		t.Fatal("restricted tree accepted")
	}
}

func TestPrivateDirBoundaries(t *testing.T) {
	outside := t.TempDir()
	file := filepath.Join(outside, "keep")
	if err := os.WriteFile(file, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	beforeDir, beforeFile := readPrivateTestACL(t, outside), readPrivateTestACL(t, file)
	root := privateTree(t, 1)
	link := filepath.Join(root, "workspaces", "joint")
	if err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, outside).Run(); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(link)
	for _, dir := range []string{outside, root, link, filepath.Join(link, "new")} {
		if err := privateDir(dir); err == nil {
			t.Fatal("accepted unrecognized or redirected directory", filepath.Base(dir))
		}
	}
	data, err := os.ReadFile(file)
	entries, listErr := os.ReadDir(outside)
	if err != nil || listErr != nil || len(entries) != 1 || string(data) != "unchanged" || readPrivateTestACL(t, outside) != beforeDir || readPrivateTestACL(t, file) != beforeFile {
		t.Fatal("outside directory was modified")
	}
	fresh := filepath.Join(t.TempDir(), "new", "数据")
	if err := privateDir(fresh); err != nil {
		t.Fatal("initialization under normal parent permissions failed", err)
	}
}
