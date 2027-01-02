package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func checkFileDetail(t *testing.T, err, cause error, code string, index int) *FileToolError {
	t.Helper()
	var detail *FileToolError
	if !errors.Is(err, cause) || !errors.As(err, &detail) || detail.Code != code || detail.Index != index || detail.Next == "" || !strings.Contains(err.Error(), detail.Next) {
		t.Fatalf("want %s at %d wrapping %v, got %#v", code, index, cause, err)
	}
	return detail
}

func checkFileBytes(t *testing.T, root, name, want string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, name))
	if err != nil || string(b) != want {
		t.Fatalf("%s got %q, %v, want %q", name, b, err, want)
	}
}

func TestEditLocalTextLineEndings(t *testing.T) {
	for _, tc := range []struct {
		name, input, old, replacement, want string
		all                                 bool
	}{
		{"mixed", "\ufeff首\r\na\rb\nc\r\n尾", "a\nb\r\nc", "A\r\nB\rC", "\ufeff首\r\nA\rB\nC\r\n尾", false},
		{"context after deletion", "a\r\nb\nc\rd", "a\nb\nc\nd", "a\nc\nd", "a\r\nc\rd", false},
		{"preserve last separator", "a\r\nb\n", "a\nb\n", "z\n", "z\n", false},
		{"CRLF", "x\r\ny\r\n", "x\ny", "m\r\nn\r\no", "m\r\nn\r\no\r\n", false},
		{"CR", "x\ry\r", "x\r\ny", "m\nn", "m\rn\r", false},
		{"LF", "x\ny", "x\r\ny", "m\r\nn", "m\nn", false},
		{"BOM in read", "\ufeffx\r\nx", "\ufeffx", "\ufeffy", "\ufeffy\r\nx", false},
		{"BOM retained", "\ufeffx\r\ny", "x", "z", "\ufeffz\r\ny", false},
		{"per match", "x\r\nx\nx\rx", "x", "A\r\nB", "A\r\nB\r\nA\nB\nA\rB\rA\rB", true},
		{"overlapping all", "aaa", "aa", "bb", "bba", true},
		{"delete", "\ufeffa\rb\r\nc\n", "b\n", "", "\ufeffa\rc\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "a"), []byte(tc.input), 0600); err != nil {
				t.Fatal(err)
			}
			type args = map[string]any
			out, err := localForTest(t, root, "edit_file", args{"path": "a", "baseline": revision([]byte(tc.input)),
				"edits": []args{{"old": tc.old, "new": tc.replacement, "replace_all": tc.all}}})
			if err != nil || out["version"] != revision([]byte(tc.want)) {
				t.Errorf("%v, %v", out, err)
			}
			checkFileBytes(t, root, "a", tc.want)
		})
	}
}

func TestEditLocalTextPreflight(t *testing.T) {
	const input = "\ufeffx\r\n  private()\rx\nx\r\nend"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a"), []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	type args = map[string]any
	edit := func(edits ...args) (map[string]any, error) {
		return localForTest(t, root, "edit_file", args{"path": "a", "baseline": revision([]byte(input)), "edits": edits})
	}
	first := args{"old": "end", "new": "x"}
	_, err := edit(first, args{"old": "x", "new": "no"})
	detail := checkFileDetail(t, err, ErrConflict, "ambiguous_edit", 2)
	if detail.Path != "a" || detail.Matches != 4 || !slices.Equal(detail.Lines, []int{1, 3, 4, 5}) {
		t.Fatalf("unexpected match detail %#v", detail)
	}
	checkFileBytes(t, root, "a", input)
	_, err = edit(first, args{"old": "\tprivate()", "new": "no", "replace_all": true})
	detail = checkFileDetail(t, err, ErrConflict, "text_not_found", 2)
	if !slices.Equal(detail.Lines, []int{2}) || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected hint %#v", detail)
	}
	checkFileBytes(t, root, "a", input)
	_, err = edit(first, args{"old": "x", "new": "ok", "replace_all": true})
	if err != nil {
		t.Fatal(err)
	}
	const expected = "\ufeffok\r\n  private()\rok\nok\r\nok"
	checkFileBytes(t, root, "a", expected)
	_, err = edit(first)
	checkFileDetail(t, err, ErrConflict, "file_changed", 0)
	checkFileBytes(t, root, "a", expected)
}

func TestEditLocalTextRepeatedLongLine(t *testing.T) {
	var in fileArgs
	if err := json.Unmarshal([]byte(`{"path":"a","edits":[{"old":"a","new":"x\ny"}]}`), &in); err != nil {
		t.Fatal(err)
	}
	const n = 128 << 10
	data := []byte("head\r\n" + strings.Repeat("a", n))
	in.Edits[0].Old = strings.Repeat("a", 4096)
	_, err := editLocalText(t.Context(), data, in)
	detail := checkFileDetail(t, err, ErrConflict, "ambiguous_edit", 1)
	if detail.Matches != n-4096+1 || !slices.Equal(detail.Lines, []int{2}) {
		t.Fatal(detail)
	}
	in.Edits[0].Old, in.Edits[0].ReplaceAll = "a", true
	got, err := editLocalText(t.Context(), data, in)
	if err != nil || string(got) != "hex\r\nyd\r\n"+strings.Repeat("x\r\ny", n) {
		t.Fatalf("long line length %d, %v", len(got), err)
	}
}

func TestEditLocalTextLimitsAndExactness(t *testing.T) {
	var in fileArgs
	if err := json.Unmarshal([]byte(`{"path":"a","edits":[{"old":"aa","new":"z"}]}`), &in); err != nil {
		t.Fatal(err)
	}
	_, err := editLocalText(t.Context(), []byte("aaa"), in)
	detail := checkFileDetail(t, err, ErrConflict, "ambiguous_edit", 1)
	if detail.Matches != 2 || !slices.Equal(detail.Lines, []int{1}) {
		t.Fatal(detail)
	}
	in.Edits[0].Old = `"quoted"`
	data, err := editLocalText(t.Context(), []byte("'quoted'\r\nother\r“quoted”"), in)
	detail = checkFileDetail(t, err, ErrConflict, "text_not_found", 1)
	if data != nil || detail.Matches != 0 || !slices.Equal(detail.Lines, []int{1, 3}) || strings.Contains(err.Error(), "quoted") {
		t.Fatalf("quote hints must not change text or expose contents: %q, %#v", data, detail)
	}
	in.Edits[0].Old = ""
	_, err = editLocalText(t.Context(), []byte("input"), in)
	checkFileDetail(t, err, ErrInvalid, "invalid_edit", 1)
	in.Edits[0].Old, in.Edits[0].New, in.Edits[0].ReplaceAll = "a", strings.Repeat("b", 1025), true
	if b, err := editLocalText(t.Context(), []byte(strings.Repeat("a", 4096)), in); b != nil || !errors.Is(err, ErrLimit) {
		t.Fatalf("oversized result %d, %v", len(b), err)
	}
	if _, err := editLocalText(t.Context(), []byte("a\x00b"), in); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := editLocalText(ctx, []byte("a"), in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
