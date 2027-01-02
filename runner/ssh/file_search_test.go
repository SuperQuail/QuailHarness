package ssh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

func TestFileSearchSSH(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	for i := range 120 {
		if err := os.WriteFile(filepath.Join(f.root, fmt.Sprintf("entry%03d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.root, "终端 记录[1].md"), []byte("private contents"), 0600); err != nil {
		t.Fatal(err)
	}
	tc := core.ToolContext{Mode: core.ReadOnly, Root: f.root}
	admitted, finished := 0, 0
	f.c.BindOperations(func(write bool) (func(error), error) {
		if write {
			t.Fatal("unexpected write admission")
		}
		admitted++
		return func(error) { finished++ }, nil
	})
	out, err := f.c.SearchFiles(ctx, tc, "终 录[1]")
	if err != nil || out.Truncated || !slices.Equal(out.Items, []string{"终端 记录[1].md"}) {
		t.Fatal(out, err)
	}
	out, err = f.c.SearchFiles(ctx, tc, "")
	if err != nil || !out.Truncated || len(out.Items) != 30 || admitted != 2 || finished != 2 {
		t.Fatal(out, err, admitted, finished)
	}
	if entries, err := os.ReadDir(f.s.journal.dir); err != nil || len(entries) != 0 {
		t.Fatal("search created operation journal entries", entries, err)
	}
	wrong := tc
	wrong.Root = "/foreign"
	if _, err := f.c.SearchFiles(ctx, wrong, ""); !errors.Is(err, core.ErrDenied) || admitted != 2 {
		t.Fatal("foreign directory", err)
	}
	if err := (request{Method: "file-search", TC: &tc}).permitted(hello{Root: f.root, Capabilities: []string{"git-read"}}); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal("missing files capability", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.c.SearchFiles(cancelled, tc, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.c.BindOperations(func(bool) (func(error), error) { return nil, core.ErrDenied })
	if _, err := f.c.SearchFiles(ctx, tc, ""); !errors.Is(err, core.ErrDenied) {
		t.Fatal("revoked grant", err)
	}
	f.c.BindOperations(nil)
	f.c.link.close()
	if out, err := f.c.SearchFiles(ctx, tc, ""); !errors.Is(err, core.ErrOutcomeUnknown) || len(out.Items) != 0 {
		t.Fatal("disconnected transport", out, err)
	}
}

func TestProjectInstructionsSSH(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(f.root, "AGENTS.md"), []byte(strings.Repeat("x", (16<<10)-1)+"界"), 0600); err != nil {
		t.Fatal(err)
	}
	text, err := f.c.ReadProjectInstructions(ctx, f.root)
	if err != nil || len(text) != (16<<10)-1 || !utf8.ValidString(text) {
		t.Fatal(len(text), err)
	}
	if _, err = f.c.ReadProjectInstructions(ctx, "/foreign"); !errors.Is(err, core.ErrDenied) {
		t.Fatal("foreign root", err)
	}
	if entries, err := os.ReadDir(f.s.journal.dir); err != nil || len(entries) != 0 {
		t.Fatal("project instructions were journaled", entries, err)
	}
	f.c.BindOperations(func(bool) (func(error), error) { return nil, core.ErrDenied })
	if _, err = f.c.ReadProjectInstructions(ctx, f.root); !errors.Is(err, core.ErrDenied) {
		t.Fatal("revoked grant", err)
	}
}
