package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func updatePatch(blocks string) string {
	return "*** Begin Patch\n" + blocks + "\n*** End Patch"
}

func TestPatchTargetsCompleteGrammar(t *testing.T) {
	const a = "*** Update File: dir/a b\n@@ header\n-old\n+*** Update File: literal\n*** End of File"
	const b = "*** Update File: b\n@@\n same\n+extra\n@@\n-removed"
	for _, sep := range []string{"\n", "\r", "\r\n"} {
		patch := strings.ReplaceAll(updatePatch(a+"\n"+b)+"\n", "\n", sep)
		targets, err := PatchTargets(patch)
		if err != nil || !slices.Equal(targets, []string{"dir/a b", "b"}) {
			t.Fatalf("separator %q: %v, %v", sep, targets, err)
		}
	}
	for _, tc := range []struct {
		bad   string
		cause error
	}{
		{"*** Add File: x\n+new", ErrDenied},
		{"*** Delete File: x", ErrDenied},
		{"*** Update File: b\n*** Move to: x\n@@\n-a\n+b", ErrDenied},
		{"*** Update File: ../x\n@@\n-a", ErrDenied},
		{"*** Update File: ..\\x\n@@\n-a", ErrDenied},
		{"*** Update File: /x\n@@\n-a", ErrDenied},
		{"*** Update File: dir/./a b\n@@\n-a", ErrConflict},
		{"*** Update File: b\n@@\n+new", ErrInvalid},
		{"*** Update File: b\n@@\n old", ErrInvalid},
		{"*** Update File: b\n@@\n-old\nwrong", ErrInvalid},
		{"*** Update File: b\n@@\n-old\n*** End of File\n@@\n-x", ErrInvalid},
		{"*** Update File: b\n@@\n-old\n+\x00", ErrInvalid},
		{"*** Update File: b", ErrInvalid},
	} {
		targets, err := PatchTargets(updatePatch(a + "\n" + tc.bad))
		if targets != nil || !errors.Is(err, tc.cause) {
			t.Errorf("invalid tail %q: %v, %v, want %v", tc.bad, targets, err, tc.cause)
		}
	}
	_, err := PatchTargets(updatePatch("*** Update File: a\n@@\n-old\nsecret"))
	detail := checkFileDetail(t, err, ErrInvalid, "invalid_patch", 0)
	if !slices.Equal(detail.Lines, []int{5}) || strings.Contains(err.Error(), "secret") {
		t.Fatal(detail)
	}
	var parts []string
	for i := range 65 {
		parts = append(parts, fmt.Sprintf("*** Update File: f%d\n@@\n-old", i))
	}
	if names, err := PatchTargets(updatePatch(strings.Join(parts[:64], "\n"))); err != nil || len(names) != 64 {
		t.Fatal(names, err)
	}
	if _, err := PatchTargets(updatePatch(strings.Join(parts, "\n"))); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if _, err := PatchTargets(strings.Repeat("x", MaxToolBytes+1)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

func TestPatchOriginalRanges(t *testing.T) {
	for _, tc := range []struct{ name, input, hunk, want string }{
		{"anchor", "\ufefffirst\r\nx\n  second\rx\r\nend", "@@   second\n-x\n+y", "\ufefffirst\r\nx\n  second\ry\r\nend"},
		{"EOF", "same\rsame\r", "@@\n-same\n+last\n*** End of File", "same\rlast\r"},
		{"explicit BOM", "\ufeffx\r\nx", "@@\n-\ufeffx\n+\ufeffy", "\ufeffy\r\nx"},
		{"explicit BOM context", "\ufeffx\ny", "@@\n \ufeffx\n-y\n+z", "\ufeffx\nz"},
		{"BOM anchor", "\ufeffa\rb", "@@ \ufeffa\n-b\n+B", "\ufeffa\rB"},
		{"ordered", "x\ncut\nx\n", "@@\n x\n-cut\n+new\n@@\n-x\n+last", "x\nnew\nlast\n"},
		{"inserted text ignored", "a\r\nb", "@@\n-a\n+b\n@@\n-b\n+c", "b\r\nc"},
		{"two runs", "\ufeffa\rb\r\nc\nd\re", "@@\n-a\n+A\n+AA\n b\n-c\n d\n-e\n+E", "\ufeffA\rAA\rb\r\nd\rE"},
		{"append", "a\r\nlast", "@@\n last\n+extra\n*** End of File", "a\r\nlast\r\nextra"},
		{"delete final", "a\r\nlast", "@@\n-last\n*** End of File", "a"},
		{"delete only", "\ufefflast", "@@\n-last", "\ufeff"},
		{"blank line", "a\r\n\r\nb\n", "@@\n-\n+x", "a\r\nx\r\nb\n"},
		{"prefix addition", "a\r\nb\n", "@@\n+first\n a", "first\r\na\r\nb\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, err := parseLocalPatch(updatePatch("*** Update File: a\n" + tc.hunk))
			if err != nil {
				t.Fatal(err)
			}
			got, err := files[0].apply(t.Context(), []byte(tc.input))
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestPatchRequiresExactUniqueRange(t *testing.T) {
	for _, tc := range []struct {
		name, input, hunk, code string
		index                   int
		lines                   []int
	}{
		{"duplicate", "x\r\nx\nx", "@@\n-x", "ambiguous_edit", 1, []int{1, 2, 3}},
		{"overlap", "x\nx\nx", "@@\n-x\n-x", "ambiguous_edit", 1, []int{1, 2}},
		{"anchor missing", "a\nx", "@@ missing\n-x", "patch_context_mismatch", 1, nil},
		{"wrong order", "x\na", "@@ a\n-x", "patch_context_mismatch", 1, []int{1}},
		{"anchor not enough", "a\nx\nx", "@@ a\n-x", "ambiguous_edit", 1, []int{2, 3}},
		{"wrong EOF", "x\na", "@@\n-x\n*** End of File", "patch_context_mismatch", 1, []int{1}},
		{"substring", "prefix x", "@@\n-x", "patch_context_mismatch", 1, []int{1}},
		{"wrong indent", "  x", "@@\n-\tx", "patch_context_mismatch", 1, []int{1}},
		{"generated", "a\rx", "@@\n-a\n+new\n@@\n-new", "patch_context_mismatch", 2, nil},
		{"shared context", "a\r\nx\nb", "@@\n-a\n+new\n x\n@@\n x\n-b", "patch_context_mismatch", 2, []int{2}},
		{"backwards", "x\na", "@@\n-a\n@@\n-x", "patch_context_mismatch", 2, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files, err := parseLocalPatch(updatePatch("*** Update File: a\n" + tc.hunk))
			if err != nil {
				t.Fatal(err)
			}
			got, err := files[0].apply(t.Context(), []byte(tc.input))
			detail := checkFileDetail(t, err, ErrConflict, tc.code, tc.index)
			if got != nil || detail.Path != "a" || !slices.Equal(detail.Lines, tc.lines) {
				t.Fatalf("got %q, %#v", got, detail)
			}
		})
	}
}

func TestPatchPreflightAndVersions(t *testing.T) {
	root := t.TempDir()
	base := map[string]string{}
	for p, data := range map[string]string{"a": "\ufeffold\r\n", "b": "head\rold"} {
		if err := os.WriteFile(filepath.Join(root, p), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		base[p] = revision([]byte(data))
	}
	const blocks = "*** Update File: a\n@@\n-old\n+new\n*** Update File: b\n@@ head\n-old\n+new\n*** End of File"
	patch := updatePatch(blocks)
	call := func(text string, versions map[string]string) (map[string]any, error) {
		return localForTest(t, root, "apply_patch", map[string]any{"patch": text, "baselines": versions})
	}
	for _, tc := range []struct {
		text     string
		versions map[string]string
		code     string
		cause    error
		index    int
	}{
		{strings.Replace(patch, "@@ head", "@@ missing", 1), base, "patch_context_mismatch", ErrConflict, 1},
		{patch, map[string]string{"a": base["a"], "b": "stale"}, "file_changed", ErrConflict, 0},
		{patch, map[string]string{"a": base["a"]}, "version_required", ErrConflict, 0},
		{patch, map[string]string{"a": base["a"], "b": base["b"], "extra": "absent"}, "invalid_patch", ErrInvalid, 0},
	} {
		_, err := call(tc.text, tc.versions)
		checkFileDetail(t, err, tc.cause, tc.code, tc.index)
		checkFileBytes(t, root, "a", "\ufeffold\r\n")
		checkFileBytes(t, root, "b", "head\rold")
	}
	args, err := json.Marshal(map[string]any{"patch": patch, "baselines": base})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunLocalToolExcept(t.Context(), root, nil, ToolCall{Tool: builtinRefForTest(t, "apply_patch"), Args: args}, "b"); !errors.Is(err, ErrDenied) {
		t.Fatalf("reserved target: %v", err)
	}
	checkFileBytes(t, root, "a", "\ufeffold\r\n")
	checkFileBytes(t, root, "b", "head\rold")
	out, err := call(strings.ReplaceAll(patch, "\n", "\r\n"), base)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"a": "\ufeffnew\r\n", "b": "head\rnew"} {
		checkFileBytes(t, root, p, want)
		if out["versions"].(map[string]any)[p] != revision([]byte(want)) || out["previous_versions"].(map[string]any)[p] != base[p] {
			t.Fatal(out)
		}
	}
}

func TestPatchPreflightBudgets(t *testing.T) {
	root := t.TempDir()
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	full := []byte("a\nb\n" + strings.Repeat("x", MaxToolBytes-4))
	base := map[string]string{}
	var blocks []string
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		data := full
		if name == "e" {
			data = []byte("a")
		}
		if err := r.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
		base[name] = revision(data)
		blocks = append(blocks, "*** Update File: "+name+"\n@@\n-a\n+A")
	}
	// One byte beyond the aggregate 16 MiB limit.
	if _, err := applyLocalPatch(t.Context(), r, fileArgs{Patch: updatePatch(strings.Join(blocks, "\n")), Baselines: base}); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	// The first hunk exceeds 4 MiB even though the second would shrink it.
	patch := updatePatch("*** Update File: a\n@@\n-a\n+aa\n@@\n-b")
	if _, err := applyLocalPatch(t.Context(), r, fileArgs{Patch: patch, Baselines: map[string]string{"a": base["a"]}}); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	for path, version := range base {
		data, err := r.ReadFile(path)
		if err != nil || revision(data) != version {
			t.Fatalf("unexpected write to %s: %v", path, err)
		}
	}
}

func TestPatchConditionalRollback(t *testing.T) {
	root := t.TempDir()
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var plan []patchChange
	versions := map[string]string{}
	for _, p := range []string{"a", "b"} {
		if err := r.WriteFile(p, []byte("our change"), 0600); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, patchChange{p, []byte("original"), []byte("our change"), 0600})
		versions[p] = revision([]byte("our change"))
	}
	if err := r.WriteFile("b", []byte("concurrent change"), 0600); err != nil {
		t.Fatal(err)
	}
	err = rollbackLocalPatch(t.Context(), r, plan, versions, context.Canceled)
	checkFileDetail(t, err, ErrOutcomeUnknown, "rollback_failed", 0)
	if !errors.Is(err, ErrConflict) || !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "concurrent change") {
		t.Fatal(err)
	}
	checkFileBytes(t, root, "a", "original")
	checkFileBytes(t, root, "b", "concurrent change")
	if err := r.WriteFile("b", []byte("our change"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := rollbackLocalPatch(t.Context(), r, plan[1:], versions, ErrDenied); err != ErrDenied {
		t.Fatal(err)
	}
	checkFileBytes(t, root, "b", "original")
}
