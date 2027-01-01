package settings

import (
	"errors"
	"testing"
)

func TestExecutionSettingsAreDetachedAndPersistent(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc := s.Snapshot().Document
	p := doc.Preferences.Environment
	if p == nil || !p.AutoDiscover || !p.Snapshots || !p.IgnoreGit || p.MaxFileMiB != 64 {
		t.Fatal(p)
	}
	toolDir := t.TempDir()
	if len(p.Trusted) != 0 || !p.Parallel || p.WorkspaceLimit != 4 || p.GlobalLimit != 8 {
		t.Fatal(p)
	}
	p.WorkspaceLimit = 2
	p.GlobalLimit = 6
	p.Parallel = false
	p.AutoDiscover = false
	p.ExtraPath = []string{toolDir}
	p.Variables["BUILD_FLAVOR"] = "debug"
	p.MaxFileMiB = 8
	p.IgnoreGit = false
	p.Snapshots = false
	snap, err := s.Save(0, doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.ExtraPath[0] = "mutated"
	snap.Document.Preferences.Environment.Variables["BUILD_FLAVOR"] = "mutated"
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []*Store{s, reopened} {
		cfg := store.LocalPreferences()
		if cfg.Parallelism.Enabled || cfg.Parallelism.WorkspaceLimit != 2 || cfg.Parallelism.GlobalLimit != 6 {
			t.Fatal(cfg)
		}
		if cfg.Environment.AutoDiscover || cfg.Environment.ExtraPath[0] != toolDir || cfg.Environment.Variables["BUILD_FLAVOR"] != "debug" ||
			!cfg.Checkpoints.Disabled || !cfg.Checkpoints.IncludeGitIgnored || cfg.Checkpoints.MaxFileBytes != 8<<20 {
			t.Fatal(cfg)
		}
		cfg.Environment.Variables["BUILD_FLAVOR"] = "leak"
		if store.LocalPreferences().Environment.Variables["BUILD_FLAVOR"] != "debug" {
			t.Fatal("mutable environment")
		}
	}
}

func TestRejectUnsafeExecutionSettings(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Environment){
		func(e *Environment) { e.WorkspaceLimit = 0 },
		func(e *Environment) { e.WorkspaceLimit = 33 },
		func(e *Environment) { e.GlobalLimit = 65 },
		func(e *Environment) { e.Variables["QH_API_KEY"] = "x" },
		func(e *Environment) { e.Variables["Path"] = "." },
		func(e *Environment) { e.Variables["TEMP"] = "any" },
		func(e *Environment) { e.Variables["GITHUB_TOKEN"] = "x" },
		func(e *Environment) { e.Variables["HTTPS_PROXY"] = "http://user:pass@proxy.invalid" },
		func(e *Environment) { e.ExtraPath = []string{"."} },
		func(e *Environment) { e.MaxFileMiB = 0 },
		func(e *Environment) { e.MaxFileMiB = 65 },
	} {
		doc := s.Snapshot().Document
		change(doc.Preferences.Environment)
		if _, err = s.Save(0, doc, nil); !errors.Is(err, ErrEnvironment) {
			t.Fatalf("unsafe setting accepted: %v", err)
		}
	}
}
