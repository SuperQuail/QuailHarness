package local

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestAutomaticReadRunnerAndReceipt(t *testing.T) {
	r, tc := fixture(t)
	for _, p := range []string{"ok.txt", ".env"} {
		if err := os.WriteFile(filepath.Join(tc.Root, p), []byte("needle "+p), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tc = tool(tc, "grep", map[string]any{"pattern": "needle"})
	def, _ := core.BuiltinTool("grep")
	tc.Call.Tool = def.Ref
	tc.Mode, tc.CallID, tc.ActionID = core.AutoApprove, "one", "first"
	if data, err := r.Run(t.Context(), tc); err != nil || !bytes.Contains(data, []byte(".env")) {
		t.Fatal(string(data), err)
	}
	tc.AutomaticRead = true
	if data, err := r.Run(t.Context(), tc); !errors.Is(err, core.ErrConflict) || len(data) > 0 {
		t.Fatal("replayed unrestricted result", string(data), err)
	}
	tc.CallID, tc.ActionID = "two", "second"
	if data, err := r.Run(t.Context(), tc); err != nil || bytes.Contains(data, []byte(".env")) || !bytes.Contains(data, []byte("ok.txt")) {
		t.Fatal(string(data), err)
	}
}
