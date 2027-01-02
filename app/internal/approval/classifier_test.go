package approval

import (
	"slices"
	"testing"
)

func TestLiteralQueries(t *testing.T) {
	for _, tc := range []struct{ line, kind string }{
		{"Get-ChildItem", "powershell"}, {"Get-ChildItem -Name", "powershell"},
		{"Get-ChildItem -Force", ""}, {"Get-ChildItem -LiteralPath .git", ""}, {"Get-ChildItem ../", ""},
		{"Get-Date", "powershell"}, {"Get-Location", "powershell"}, {"git status --short", "git"},
		{"git diff --stat", "git"}, {"git log --oneline -5", "git"}, {"node --version", "node"}, {"go version", "go"},
		{"git status && npm test", ""}, {"git status; git status", ""}, {"git status\nGet-Location", ""},
		{"git diff", ""}, {"git diff --cached", ""}, {"git diff --check", ""}, {"git diff --staged --name-only", "git"},
		{"git diff --output=result", ""}, {"git diff --ext-diff", ""}, {"git -c color.ui=false status", ""},
		{"git log -p", ""}, {"Get-Location | Out-File path", ""}, {"Get-Date >date", ""},
		{"Get-Date `n", ""}, {"git status $(echo arg)", ""}, {"git  status\u00a0", ""},
		{"git status # comment", ""}, {"git status --ignored", ""}, {"./git status", ""},
		{"git status --work-tree=..", ""}, {"git.exe.exe status", ""}, {"node --version --eval x", ""},
		{"Get-Content .env", ""}, {"python build.py", ""}, {"npm run build", ""},
	} {
		op := Classify("exec_command", raw(command{Shell: "pwsh", Command: tc.line}))
		if op.Query != tc.kind {
			t.Errorf("line %q got %q want %q", tc.line, op.Query, tc.kind)
		}
	}
	for _, c := range []command{
		{Shell: "wsl", Command: "git status"}, {Shell: "bash", Command: "node --version"},
		{Shell: "pwsh", Command: "git status", Cwd: "sub"}, {Command: "git status"},
		{Argv: []string{"git", "status"}, Background: true}, {Argv: []string{"git", "status"}, TTY: true},
		{Argv: []string{"git", "status"}, Permissions: "require_escalated"},
		{Argv: []string{"git", "status --short"}}, {Argv: []string{"git", "status"}, Shell: "pwsh"},
	} {
		if op := Classify("exec_command", raw(c)); op.Query != "" {
			t.Error(c, op)
		}
	}
}

func TestCommandEvidenceHints(t *testing.T) {
	op := Classify("exec_command", raw(command{Shell: "pwsh", Command: "git status; git diff --stat\nnpm run test:docs", Cwd: "."}))
	if op.Query != "" || !slices.Equal(op.Steps, []string{ReadOnly, ReadOnly, "test"}) || len(op.Probes) != 1 || op.Probes[0].Script != "test:docs" {
		t.Fatal(op)
	}
	for _, argv := range [][]string{{"node", "../main.cjs"}, {"node", "C:/main.cjs"}, {"node", "tests/../../main.cjs"}, {"python", "-c", "main.py"}, {"node", "x.js:abc.js"}} {
		if op := Classify("exec_command", raw(command{Argv: argv})); len(op.Probes) > 0 {
			t.Errorf("%v collected %+v", argv, op.Probes)
		}
	}
}

func TestWorkspaceChangeSummary(t *testing.T) {
	in := raw(map[string]any{"baselines": map[string]string{"b.go": "before", "a.go": "before"}, "patch": "diff"})
	if op := Classify("apply_patch", in); op.Change != "update" || !slices.Equal(op.Targets, []string{"a.go", "b.go"}) || op.Bytes != 4 || op.Query != "" {
		t.Fatal(op)
	}
	in = raw(map[string]string{"expected_version": "absent", "path": "new.txt", "content": "示例"})
	if op := Classify("write_file", in); op.Change != "create" || !slices.Equal(op.Targets, []string{"new.txt"}) || op.Bytes != len("示例") || op.Query != "" {
		t.Fatal(op)
	}
	in = raw(command{Argv: []string{"node", "--test", "tests/docs.mjs", "../other.js", "--reporter=../../external.js"}})
	if op := Classify("exec_command", in); op.Category != "test" || !slices.Equal(op.Probes, []Probe{{Kind: "test_entry", Path: "tests/docs.mjs"}}) {
		t.Fatal(op)
	}
}
