package local

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestEnvironmentValidation(t *testing.T) {
	for _, key := range []string{"Path", "PATHEXT", "NoDefaultCurrentDirectoryInExePath", "USERPROFILE", "HOME", "TMP", "temp", "QH_HOST", "QUAIL_HOST", "API_KEY", "aws_secret_access_key", "SSH_AUTH_SOCK", "GITHUB_TOKEN", "Password", "NODE_OPTIONS", "LD_PRELOAD", "PYTHONPATH", "bad key", "a=b", "9invalid"} {
		if err := ValidateEnvironment(EnvironmentConfig{Variables: map[string]string{key: "confidential"}}); !errors.Is(err, core.ErrInvalid) || strings.Contains(err.Error(), "confidential") {
			t.Errorf("key %q: %v", key, err)
		}
	}
	for _, cfg := range []EnvironmentConfig{
		{ExtraPath: []string{""}}, {ExtraPath: []string{"."}}, {ExtraPath: []string{"../bin"}},
		{ExtraPath: []string{t.TempDir() + string(os.PathListSeparator) + t.TempDir()}},
		{Variables: map[string]string{"HTTP_PROXY": "http://user@example.com"}},
		{Variables: map[string]string{"A": "before", "a": "after"}},
		{Variables: map[string]string{"A": "x\x00y"}},
	} {
		if err := ValidateEnvironment(cfg); !errors.Is(err, core.ErrInvalid) {
			t.Fatal(cfg, err)
		}
	}
	if err := ValidateEnvironment(EnvironmentConfig{ExtraPath: []string{filepath.Join(t.TempDir(), "future")}, Variables: map[string]string{"HTTP_PROXY": "http://localhost:1080", "GOFLAGS": "-v", "MY_VALUE": "a=b"}}); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentSensitiveValues(t *testing.T) {
	for _, value := range []string{
		"https://user@example.invalid", "git+ssh://user" + ":demo@example.invalid/repo",
		"option=https://user%40domain@example.invalid", "-----BEGIN OPENSSH PRIVATE KEY-----",
		"prefix\n-----BEGIN PRIVATE KEY-----", "  sk-example", "Bearer example", "Authorization: bearer example",
	} {
		err := ValidateEnvironment(EnvironmentConfig{Variables: map[string]string{"CUSTOM": value}})
		if !errors.Is(err, core.ErrInvalid) || strings.Contains(err.Error(), value) {
			t.Error("accepted or echoed a sensitive value")
		}
	}
	if err := ValidateEnvironment(EnvironmentConfig{Variables: map[string]string{"REGISTRY": "https://example.invalid/@scope/package"}}); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitRuntimeOptions(t *testing.T) {
	root, sdk := t.TempDir(), t.TempDir()
	cfg := EnvironmentConfig{Variables: map[string]string{
		"NODE_OPTIONS": "--max-old-space-size=4096 --enable-source-maps",
		"PYTHONPATH":   root + string(os.PathListSeparator) + sdk,
	}}
	if err := ValidateEnvironment(cfg); err != nil {
		t.Fatal(err)
	}
	env := executableSearch(root, cfg, nil).environment(cfg)
	real, err := resolvedSearchPath(sdk)
	if err != nil || !slices.Contains(env, "PYTHONPATH="+real) || !slices.Contains(env, "NODE_OPTIONS="+cfg.Variables["NODE_OPTIONS"]) {
		t.Fatal("explicit options or path exclusions were lost", err)
	}
	cfg.Variables["NODE_OPTIONS"] = "--require ./bootstrap.js"
	if err := ValidateEnvironment(cfg); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("accepted a preload", err)
	}
}

func TestEnvironmentExcludedRoots(t *testing.T) {
	parent, child, other, allowed := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	deps := filepath.Join(t.TempDir(), "node_modules", ".bin")
	otherBin := filepath.Join(other, "bin")
	for _, dir := range []string{deps, otherBin} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	dirs := []string{parent, child, otherBin, deps, allowed}
	t.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator)))
	t.Setenv("JAVA_HOME", otherBin)
	cfg := EnvironmentConfig{AutoDiscover: true, ExcludedRoots: []string{other}, ExtraPath: dirs, Variables: map[string]string{"SDKROOT": deps}}
	r, err := New(Config{Root: parent, Environment: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cfg.ExcludedRoots[0] = allowed
	view := *r
	view.cfg.Root = child
	search := view.search()
	if !slices.Contains(search.dirs, allowed) {
		t.Fatal("lost an unrelated directory")
	}
	for _, dir := range dirs[:4] {
		if slices.Contains(search.dirs, dir) {
			t.Fatalf("admitted %q", dir)
		}
	}
	for _, v := range search.environment(view.cfg.Environment) {
		if strings.HasPrefix(v, "JAVA_HOME=") || strings.HasPrefix(v, "SDKROOT=") {
			t.Fatal("admitted a workspace or dependency SDK")
		}
	}
	info, err := InspectEnvironment("", r.cfg.Environment)
	if err != nil || slices.Contains(info.Paths, otherBin) {
		t.Fatal("preview admitted another workspace", err)
	}
}

func TestEnvironmentDirectoryLinks(t *testing.T) {
	other := t.TempDir()
	deps := filepath.Join(t.TempDir(), "node_modules", ".bin")
	if err := os.MkdirAll(deps, 0700); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{other, deps} {
		alias := filepath.Join(t.TempDir(), "sdk")
		if err := os.Symlink(target, alias); err != nil {
			t.Skipf("directory links unavailable: %v", err)
		}
		t.Setenv("JAVA_HOME", alias)
		cfg := EnvironmentConfig{AutoDiscover: true, ExtraPath: []string{alias}, ExcludedRoots: []string{other}}
		search := executableSearch("", cfg, nil)
		if slices.Contains(search.dirs, target) || slices.Contains(search.dirs, alias) {
			t.Fatal("admitted an unsafe directory link")
		}
		for _, v := range search.environment(cfg) {
			if strings.HasPrefix(v, "JAVA_HOME=") {
				t.Fatal("admitted an unsafe SDK link")
			}
		}
	}
}

func TestEnvironmentSystemPriority(t *testing.T) {
	name := "sh"
	if runtime.GOOS == "windows" {
		name = "cmd.exe"
		s := searchPath{excluded: []string{`C:\Repo`}}
		if s.inWorkspace(`D:\Repo\bin`) || !s.inWorkspace(`c:\repo\bin`) {
			t.Fatal("incorrect Windows drive or path comparison")
		}
	}
	fake := t.TempDir()
	if err := os.WriteFile(filepath.Join(fake, name), nil, 0700); err != nil {
		t.Fatal(err)
	}
	search := executableSearch(t.TempDir(), EnvironmentConfig{ExtraPath: []string{fake}}, nil)
	if got, err := search.resolve(name, ""); err != nil || checkpointInside(fake, got) {
		t.Fatalf("system program shadowed: %q %v", got, err)
	}
}

func TestEnvironmentSearchAndPreview(t *testing.T) {
	root, extra, host := t.TempDir(), t.TempDir(), t.TempDir()
	name := "qh-test-tool"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	projectBin := filepath.Join(root, "nested")
	if err := os.Mkdir(projectBin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{root, projectBin, extra, host} {
		if err := os.WriteFile(filepath.Join(d, name), []byte("test"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	path := strings.Join([]string{"", ".", "..", "relative", root, projectBin, host, host, extra}, string(os.PathListSeparator))
	t.Setenv("PATH", path)
	cfg := EnvironmentConfig{AutoDiscover: true, ExtraPath: []string{extra, extra}}
	info, err := InspectEnvironment(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Tools) != 5 {
		t.Fatal(info.Tools)
	}
	for _, dir := range info.Paths {
		if checkpointInside(root, dir) || !filepath.IsAbs(dir) {
			t.Fatalf("admitted %q", dir)
		}
	}
	if slices.Index(info.Paths, extra) < 0 || slices.Index(info.Paths, host) <= slices.Index(info.Paths, extra) {
		t.Fatalf("order: %v", info.Paths)
	}
	for _, d := range []string{host, extra} {
		if slices.Contains(info.Paths[slices.Index(info.Paths, d)+1:], d) {
			t.Errorf("duplicate %q", d)
		}
	}
	if p, err := executableSearch(root, cfg, nil).resolve("qh-test-tool", root); err != nil || p != filepath.Join(extra, name) {
		t.Fatal(p, err)
	}
	if p, err := executableSearch(root, EnvironmentConfig{}, nil).resolve("qh-test-tool", root); !errors.Is(err, ErrExecutableNotFound) || !errors.Is(err, core.ErrNotFound) {
		t.Fatal(p, err)
	}
	if p, err := executableSearch(root, cfg, nil).resolve("./qh-test-tool", root); err != nil || p != filepath.Join(root, name) {
		t.Fatal(p, err)
	}
	alias := filepath.Join(t.TempDir(), "via-link")
	if os.Symlink(projectBin, alias) == nil {
		info, err := InspectEnvironment(root, EnvironmentConfig{ExtraPath: []string{alias}})
		if err != nil || slices.Contains(info.Paths, alias) || slices.Contains(info.Paths, projectBin) {
			t.Fatal(info, err)
		}
	}
}

func TestEnvironmentChild(t *testing.T) {
	if len(os.Args) != 4 || os.Args[3] != "--env-check" {
		return
	}
	env := map[string]string{}
	for _, key := range []string{"PATH", "LANG", "GOFLAGS", "NODE_OPTIONS", "PYTHONPATH", "LOCAL_TEST_SECRET", "HTTP_PROXY", "USERPROFILE", "HOME", "TMP", "GOCACHE", "GOMODCACHE", "npm_config_cache", "DEMO", "JAVA_HOME", "NEWLANG_HOME"} {
		env[key] = os.Getenv(key)
	}
	_ = json.NewEncoder(os.Stdout).Encode(env)
	os.Exit(0)
}

func TestRunnerEnvironment(t *testing.T) {
	root, bin, sdk := t.TempDir(), t.TempDir(), t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GOCACHE", filepath.Join(home, "existing-build"))
	t.Setenv("GOMODCACHE", filepath.Join(home, "existing-mod"))
	t.Setenv("npm_config_cache", filepath.Join(home, "existing-npm"))
	t.Setenv("NEWLANG_HOME", home)
	for _, key := range []string{"LOCAL_TEST_SECRET", "GOFLAGS", "NODE_OPTIONS", "PYTHONPATH", "HTTP_PROXY"} {
		t.Setenv(key, "private-value")
	}
	t.Setenv("JAVA_HOME", sdk)
	t.Setenv("LANG", "zh_CN.UTF-8")
	cfg := EnvironmentConfig{AutoDiscover: true, ExtraPath: []string{bin}, Variables: map[string]string{"DEMO": "foo=ok"}}
	r, err := New(Config{Root: root, Environment: cfg})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cfg.ExtraPath[0] = root
	cfg.Variables["DEMO"] = "changed"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	call := tool(core.ToolContext{Root: root, Mode: core.AutoApprove}, "exec_command", map[string]any{"argv": []string{exe, "-test.run=^TestEnvironmentChild$", "--", "--env-check"}})
	var last map[string]string
	for range 2 {
		v := run(t, r, call)
		var got map[string]string
		if v.Code != 0 || json.Unmarshal([]byte(v.Output), &got) != nil {
			t.Fatalf("env child failed: %v", v)
		}
		for _, key := range []string{"LOCAL_TEST_SECRET", "GOFLAGS", "NODE_OPTIONS", "PYTHONPATH", "HTTP_PROXY"} {
			if got[key] != "" {
				t.Errorf("inherited %s", key)
			}
		}
		if got["LANG"] != "zh_CN.UTF-8" || got["JAVA_HOME"] != sdk || got["DEMO"] != "foo=ok" || !slices.Contains(filepath.SplitList(got["PATH"]), bin) {
			t.Fatal("unexpected environment")
		}
		for _, k := range []string{"GOCACHE", "GOMODCACHE", "npm_config_cache"} {
			if got[k] != os.Getenv(k) || last != nil && last[k] != got[k] {
				t.Fatalf("cache: %s=%q", k, got[k])
			}
		}
		if got["HOME"] != home || got["NEWLANG_HOME"] != home || last != nil && got["TMP"] == last["TMP"] {
			t.Fatal("unexpected profile or temporary path")
		}
		if _, err := os.Stat(got["TMP"]); !os.IsNotExist(err) {
			t.Fatal("temporary directory survived job")
		}
		last = got
	}
}

func TestEnvironmentLivePreferences(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	active := Preferences{}
	r, err := New(Config{Root: root, Preferences: func() Preferences { return active }})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	call := tool(core.ToolContext{Root: root, Mode: core.AutoApprove}, "exec_command", map[string]any{"argv": []string{"qh-env-test"}})
	ctx := WithCommandRevision(t.Context(), r.CommandRevision())
	if _, err := r.Run(ctx, call); !errors.Is(err, ErrExecutableNotFound) {
		t.Fatal(err)
	}
	name, body := "qh-env-test", "#!/bin/sh\necho ok\n"
	if runtime.GOOS == "windows" {
		name += ".cmd"
		body = "@echo ok\r\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	active.Environment.ExtraPath = []string{dir}
	if _, err := r.Run(ctx, call); !errors.Is(err, core.ErrDenied) {
		t.Fatal("stale command bypassed revision", err)
	}
	if v := run(t, r, call); v.Code != 0 || strings.TrimSpace(v.Output) != "ok" {
		t.Fatal(v)
	}
}

func TestAutoDiscoverGo(t *testing.T) {
	bin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no Go on PATH")
	}
	root := t.TempDir()
	r, err := New(Config{Root: root, Environment: EnvironmentConfig{AutoDiscover: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	tc := core.ToolContext{Root: root, Mode: core.AutoApprove}
	v := run(t, r, tool(tc, "exec_command", map[string]any{"argv": []string{"go", "version"}}))
	if v.Code != 0 || !strings.Contains(v.Output, "go version") {
		t.Fatalf("failed go version with %s: %+v", bin, v)
	}
}
