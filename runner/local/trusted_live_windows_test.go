//go:build windows && live

package local

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

// Never alter permissions of a live Go installation during a test. The
// version query only requires the real binary and its tool-root marker.
func TestLiveTrustedSDKRead(t *testing.T) {
	exe, err := exec.LookPath("go.exe")
	if err != nil {
		t.Fatal(err)
	}
	sdk, root := t.TempDir(), t.TempDir()
	if err = os.MkdirAll(filepath.Join(sdk, "pkg", "tool"), 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(sdk, "bin")
	if err = os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(bin, "go.exe"), body, 0700); err != nil {
		t.Fatal(err)
	}
	grant, err := BindTrustedDirectory(sdk, "read")
	if err != nil {
		t.Fatal(err)
	}
	pref := Preferences{Environment: EnvironmentConfig{ExtraPath: []string{bin}, Variables: map[string]string{"GOROOT": sdk}}}
	r, err := New(Config{Root: root, Preferences: func() Preferences { return pref }})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tc := tool(core.ToolContext{Root: root, Mode: core.WorkspaceWrite}, "exec_command", map[string]any{"argv": []string{"go", "version"}})
	for _, allowed := range []bool{false, true, false} {
		pref.Environment.Trusted = nil
		if allowed {
			pref.Environment.Trusted = []TrustedDirectory{grant}
		}
		data, err := r.Run(t.Context(), tc)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Code      *int `json:"exit_code"`
			Output    string
			Sandboxed bool
		}
		if err := json.Unmarshal(data, &result); err != nil || !result.Sandboxed || result.Code == nil || (*result.Code == 0 && strings.Contains(result.Output, "go version go")) != allowed {
			t.Fatalf("trusted=%v: %.500s %v", allowed, data, err)
		}
		t.Logf("trusted=%t, sandboxed=%t, exit=%d, got version=%t", allowed, result.Sandboxed, *result.Code, strings.Contains(result.Output, "go version go"))
	}
}
