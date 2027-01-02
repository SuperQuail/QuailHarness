package prompt_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func ExampleBuilder() {
	p, err := prompt.New().System("Review the code for correctness.").Rules("Order findings by severity.", "Include file paths.").Build(context.Background())
	if err != nil {
		panic(err)
	}
	fmt.Println(p.Text())
	// Output:
	// Review the code for correctness.
	//
	// - Order findings by severity.
	// - Include file paths.
}

func TestFourLayersAndDefaultPrompt(t *testing.T) {
	b := prompt.New()
	for _, layer := range []prompt.Layer{prompt.L4, prompt.L3, prompt.L2, prompt.L1} {
		b.Section(prompt.Section{ID: string(layer), Content: string(layer), Layer: layer})
	}
	b.Section(prompt.Section{ID: "more", Content: "more", Layer: prompt.L3})
	got, err := b.Build(t.Context())
	if err != nil || got.Text() != "L1\n\nL2\n\nL3\n\nmore\n\nL4" {
		t.Fatal(got, err)
	}
	for _, mode := range []core.AccessMode{"", core.ReadOnly, core.WorkspaceWrite, core.AutoApprove, core.FullAccess} {
		p, err := core.DefaultPrompt(mode).Build(t.Context())
		if err != nil || !strings.Contains(p.Text(), "coding assistant") || strings.ContainsFunc(p.Text(), func(r rune) bool { return r > 127 }) ||
			strings.Contains(p.Text(), "read-only") != (mode == "" || mode == core.ReadOnly) {
			t.Fatal(mode, p.Text(), err)
		}
	}
}

func TestTemplates(t *testing.T) {
	files := fstest.MapFS{"review.md": {Data: []byte("{{if .Lang}}in {{.Lang}}{{else}}all{{end}}")}, "bad.md": {Data: []byte{0xff}}}
	source, err := prompt.FromFS(files, "review.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = prompt.FromFS(files, "bad.md"); !errors.Is(err, prompt.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = prompt.FromFS(files, "unknown"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "review.md")
	if err = os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := prompt.FromFile(path); err != nil || got != source {
		t.Fatal(got, err)
	}
	b := prompt.New().Template("guide", source).Add("example", "{{.Var}}")
	for lang, want := range map[string]string{"Go": "in Go", "Rust": "in Rust", "": "all", "{{.Key}}": "in {{.Key}}"} {
		p, err := b.BuildWith(t.Context(), prompt.Input{Vars: map[string]string{"Lang": lang}})
		if err != nil || p.Text() != want+"\n\n{{.Var}}" {
			t.Fatal(p.Text(), err)
		}
	}
	for _, bad := range []string{"{{", "{{.A.B}}", "{{.X | printf}}", "{{range .Items}}x{{end}}"} {
		if _, err := prompt.Render(bad, nil); !errors.Is(err, prompt.ErrInvalid) {
			t.Fatal(err)
		}
	}
	p, err := b.Build(t.Context())
	var detail *prompt.BuildError
	if !errors.Is(err, prompt.ErrMissingVar) || !errors.As(err, &detail) || detail.SectionID != "guide" || !strings.Contains(err.Error(), "Lang") || len(p.Instructions) != 0 {
		t.Fatal(p, err)
	}
}

func TestFormat(t *testing.T) {
	if prompt.Heading(0, "a") != "# a" || prompt.Heading(42, "b") != "###### b" || prompt.List() != "" || prompt.NumberedList("x", "y") != "1. x\n2. y" {
		t.Fatal("markdown")
	}
	if prompt.Join("abc", " ", "  def") != "abc\n\n  def" {
		t.Fatal("join")
	}
	fence := strings.Repeat("\x60", 4)
	if prompt.CodeBlock("go", fence) != fence+"\x60go\n"+fence+"\n"+fence+"\x60" {
		t.Fatal("fence")
	}
	if out, err := prompt.XML("scope", "a & b"); err != nil || out != "<scope>a &amp; b</scope>" {
		t.Fatal(out, err)
	}
	if _, err := prompt.XML("a b", ""); !errors.Is(err, prompt.ErrInvalid) {
		t.Fatal(err)
	}
	if out, err := prompt.JSON([]int{1, 2}); err != nil || out != "[1,2]" {
		t.Fatal(out, err)
	}
	if _, err := prompt.JSON(make(chan int)); err == nil {
		t.Fatal("unsupported value")
	}
}

func TestBuildOrderIsolationAndConditions(t *testing.T) {
	called := 0
	b := prompt.New().Section(prompt.Section{ID: "focus", Layer: prompt.L4, When: prompt.HasTool("grep"), Provider: func(_ context.Context, v prompt.View) (string, error) {
		called++
		return v.Var("Scope"), nil
	}}).Role("reviewer").Section(prompt.Section{ID: "rule", Content: "read", Order: -1, Priority: 4, Source: "review", Version: "v1"}).Section(prompt.Section{ID: "empty", Provider: func(context.Context, prompt.View) (string, error) { return "", nil }})
	in := prompt.Input{ToolNames: []string{"grep", "grep"}, Vars: map[string]string{"Scope": "repo"}}
	a, err := b.BuildWith(t.Context(), in)
	if err != nil || a.Text() != "read\n\nreviewer\n\nrepo" {
		t.Fatal(a, err)
	}
	r := a.Inspect()
	if r.Sections[0].ID != "focus" || r.Sections[3].Reason != "empty" || r.Hash == "" {
		t.Fatal(r)
	}
	r.Sections[0].ID = "modified"
	a.Instructions[0].Content = "changed"
	if a.Inspect().Sections[0].ID != "focus" || called != 1 {
		t.Fatal("inspection mutated built result")
	}
	p, err := b.BuildWith(t.Context(), in)
	if err != nil || p.Inspect().Hash != r.Hash || p.Instructions[0].Content != "read" {
		t.Fatal(p, err)
	}
	q, err := b.Build(t.Context())
	if err != nil || q.Inspect().Sections[0].Reason != "condition_false" || called != 2 || len(q.Instructions) != 2 {
		t.Fatal(q, err)
	}
}

func TestBuildErrors(t *testing.T) {
	denied := errors.New("sensitive provider input")
	for _, tc := range []struct {
		b    *prompt.Builder
		want error
	}{
		{prompt.New().System("x").System("y"), prompt.ErrDuplicate},
		{prompt.New().Add("", "x"), prompt.ErrInvalid},
		{prompt.New().Section(prompt.Section{ID: "x", Layer: "L0", Content: "x"}), prompt.ErrInvalid},
		{prompt.New().Add("id", "x").Template("test", "{{"), prompt.ErrInvalid},
		{prompt.New().Section(prompt.Section{ID: "x", Provider: func(context.Context, prompt.View) (string, error) { return "", denied }}), denied},
		{prompt.New().Section(prompt.Section{ID: "x", Required: true, Provider: func(context.Context, prompt.View) (string, error) { return "", nil }}), prompt.ErrInvalid},
	} {
		p, err := tc.b.Build(t.Context())
		if !errors.Is(err, tc.want) || len(p.Instructions) != 0 || strings.Contains(err.Error(), denied.Error()) {
			t.Fatal(p, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := prompt.New().Section(prompt.Section{ID: "first", Provider: func(context.Context, prompt.View) (string, error) { cancel(); return "x", nil }}).
		Section(prompt.Section{ID: "last", Provider: func(context.Context, prompt.View) (string, error) {
			t.Fatal("called after cancellation")
			return "", nil
		}}).Build(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestConcurrentRoles(t *testing.T) {
	roles := prompt.NewRegistry()
	base := prompt.New().Role("reviewer").Template("lang", "{{.Lang}}")
	if err := roles.Register("reviewer", base); err != nil {
		t.Fatal(err)
	}
	if err := roles.Register("reviewer", base); !errors.Is(err, prompt.ErrDuplicate) {
		t.Fatal(err)
	}
	if _, err := roles.Lookup("absent"); !errors.Is(err, prompt.ErrNotFound) {
		t.Fatal(err)
	}
	base.Add("write", "x")
	for _, lang := range []string{"Go", "Rust", "C"} {
		t.Run(lang, func(t *testing.T) {
			t.Parallel()
			b, err := roles.Lookup("reviewer")
			if err != nil {
				t.Fatal(err)
			}
			p, err := b.Add("id", lang).BuildWith(t.Context(), prompt.Input{Vars: map[string]string{"Lang": lang}})
			if err != nil || p.Text() != "reviewer\n\n"+lang+"\n\n"+lang {
				t.Fatal(p, err)
			}
		})
	}
}
