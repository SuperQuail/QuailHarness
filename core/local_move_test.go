package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Inject a competing replacement at the exact unlink boundary without racing
// a goroutine against filesystem timing. All file operations use a real root.
type interruptedMoveRoot struct {
	*os.Root
	remove func(string) error
}

func (r interruptedMoveRoot) Remove(name string) error { return r.remove(name) }

func TestLocalMovePreservesReplacementAfterLink(t *testing.T) {
	for _, when := range []string{"before_unlink", "failed_unlink"} {
		t.Run(when, func(t *testing.T) {
			r, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if err := r.WriteFile("from", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			source, err := r.Lstat("from")
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Link("from", "to"); err != nil {
				t.Fatal(err)
			}
			replace := func() {
				if err := r.Remove("to"); err != nil {
					t.Fatal(err)
				}
				if err := r.WriteFile("to", []byte("independent"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if when == "before_unlink" {
				replace()
			}
			root := interruptedMoveRoot{r, func(name string) error {
				if name != "from" || when == "before_unlink" {
					t.Fatalf("unsafe removal of %s", name)
				}
				replace()
				return os.ErrPermission
			}}
			err = localToolError(finishLocalMove(root, source, "from", "to"))
			if !errors.Is(err, ErrOutcomeUnknown) || when == "failed_unlink" && !errors.Is(err, os.ErrPermission) {
				t.Fatal("lost uncertain outcome or cause", err)
			}
			for name, want := range map[string]string{"from": "original", "to": "independent"} {
				if got, err := r.ReadFile(name); err != nil || string(got) != want {
					t.Fatalf("%s: got %q, %v, want %q", name, got, err, want)
				}
			}
		})
	}
}

func TestLocalMoveSourceBaseline(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		bound, changeSource, lateTarget, overwrite bool
	}{
		{name: "unchanged", bound: true},
		{name: "stale", bound: true, changeSource: true},
		{name: "late_target", bound: true, lateTarget: true},
		{name: "stale_before_overwrite", bound: true, changeSource: true, lateTarget: true, overwrite: true},
		{name: "host_no_overwrite", lateTarget: true},
		{name: "host_explicit_overwrite", changeSource: true, lateTarget: true, overwrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src, dst := filepath.Join(root, "from"), filepath.Join(root, "to")
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(path, want string) {
				t.Helper()
				got, err := os.ReadFile(path)
				if want == "" && errors.Is(err, os.ErrNotExist) {
					return
				}
				if want == "" || err != nil || string(got) != want {
					t.Fatalf("%s: got %q, %v, want %q", filepath.Base(path), got, err, want)
				}
			}
			source, target := "before", ""
			write(src, source)
			args := map[string]any{"from": "from", "to": "to"}
			if tc.overwrite {
				args["overwrite"] = true
			}
			call := ToolCall{Tool: builtinRefForTest(t, "move_path"), Args: raw(args)}
			if tc.bound {
				data, err := RunLocalTool(t.Context(), root, nil, ToolCall{Tool: builtinRefForTest(t, "read_file"), Args: json.RawMessage(`{"path":"from"}`)})
				var read struct{ Version string }
				if err != nil || json.Unmarshal(data, &read) != nil || read.Version == "" {
					t.Fatal("missing source revision", err)
				}
				call.Baseline = read.Version
			}
			// The call is frozen. Simulate changes during the approval wait.
			if tc.changeSource {
				source = "edited"
				write(src, source)
			}
			if tc.lateTarget {
				target = "independent"
				write(dst, target)
			}
			out, err := RunLocalTool(t.Context(), root, nil, call)
			if tc.bound && tc.changeSource || tc.lateTarget && !tc.overwrite {
				check(src, source)
				check(dst, target)
				if !errors.Is(err, ErrConflict) || len(out) != 0 {
					t.Fatal("expected a conflict without side effects", err)
				}
				if tc.bound && tc.changeSource {
					var detail *FileToolError
					if !errors.As(err, &detail) || detail.Code != "file_changed" || detail.Path != "from" {
						t.Fatal("missing source conflict detail", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			check(src, "")
			check(dst, source)
		})
	}
}
