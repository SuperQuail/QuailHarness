package approval

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestHintGrammarNeverExpandsLiteralQuery(t *testing.T) {
	for _, line := range []string{
		"git status && git diff --stat", "git status || node --version", "'git' status", "git 'status'",
		"git status;", "git status\n", "git status $x", "git status && $(Get-Location)",
		"Get-Content 'file name.txt'", "node 'a && b.js'", "go 'version'",
	} {
		if op := Classify("exec_command", raw(command{Command: line, Shell: "pwsh"})); op.Query != "" || op.ReadPath != "" || op.ListPath != "" {
			t.Fatalf("new rule %q: %v", line, op)
		}
	}
	for _, line := range []string{
		"node $(resolve)", "node <<'JS'\nnode other.js\nJS", "cd elsewhere && node check.js", "node \"$ROOT/main.js\"",
		"npm run start -w other", "npm run start --prefix outside", "node --eval 'node other.js'", "python -c 'handler.py'",
		"node 'unterminated.js", "node '../entry.js'", "node 'C:/file.js'", "git status | node file.js",
	} {
		if op := Classify("exec_command", raw(command{Command: line, Shell: "git-bash"})); len(op.Probes) != 0 {
			t.Fatalf("unexpected reads %q: %v", line, op)
		}
	}
}
func TestEvidenceForQuotedAndCompoundCommands(t *testing.T) {
	op := Classify("exec_command", raw(command{Shell: "git-bash", Command: "npm run test:docs && git status --short && git diff --check || echo failure"}))
	if op.Query != "" || op.Category != "compound" || len(op.Steps) != 4 || len(op.Probes) != 1 || op.Probes[0].Script != "test:docs" {
		t.Fatal(op)
	}
	const filter = "^Test(Desktop|Inspect|SSHHosts.*)$"
	op = Classify("exec_command", raw(command{Shell: "git-bash", Command: "go test -count=1 -run '" + filter + "' ./internal/workbench"}))
	if op.Category != "test" || !slices.Equal(op.TestFilters, []string{filter}) || !slices.Equal(op.Targets, []string{"go.mod", "./internal/workbench"}) {
		t.Fatal(op)
	}
	for cmd, want := range map[string]string{
		`pwsh -NoProfile -File "tests/test entry.ps1"`: "tests/test entry.ps1",
		"python -u 'some dir/start.py'":                "some dir/start.py",
		"node --enable-source-maps 'tests/test.cjs'":   "tests/test.cjs",
		"node 'a;b.js'":                        "a;b.js",
		"go test -run=TestEntry check_test.go": "check_test.go",
	} {
		op := Classify("exec_command", raw(command{Shell: "pwsh", Command: cmd}))
		if !slices.Contains(op.Targets, want) || op.Query != "" {
			t.Errorf("no entry for %s: %v", cmd, op)
		}
	}
}
func TestNestedScriptEvidenceBoundedAndRedacted(t *testing.T) {
	calls := map[string]int{}
	read := func(ctx context.Context, path string) (Page, error) {
		calls[path]++
		switch path {
		case "ui/package.json":
			return Page{Version: "m", Content: `{"scripts":{"pretest:docs":"echo ready","test:docs":"npm run helper && echo done","posttest:docs":"echo token=PRIVATE_SENTINEL","helper":"npm run test:docs || node 'tests/test docs.mjs'","other":"node ignored.js"}}`}, nil
		case "ui/tests/test docs.mjs":
			return Page{Version: "s", Content: "process.exit(0)"}, nil
		default:
			t.Fatal(path)
			return Page{}, nil
		}
	}
	op := Classify("exec_command", raw(command{Shell: "git-bash", Cwd: "ui", Command: "npm run test:docs && git status"}))
	s := Collect(t.Context(), op, read)
	if !s.Incomplete || len(s.Items) != 3 || calls["ui/package.json"] != 1 || calls["ui/tests/test docs.mjs"] != 1 || strings.Contains(string(raw(s)), "PRIVATE_SENTINEL") || !strings.Contains(s.Items[0].Text, "echo ready") {
		t.Fatalf("bad nested evidence %v %v", s, calls)
	}
}
