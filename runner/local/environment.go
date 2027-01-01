package local

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

var (
	ErrExecutableNotFound  = fmt.Errorf("%w: executable", core.ErrNotFound)
	ErrShellNotFound       = fmt.Errorf("%w: shell", core.ErrNotFound)
	ErrProcessStart        = errors.New("local: process start failed")
	ErrSandboxAccessDenied = errors.New("local: sandbox denied process start")
)

// EnvironmentConfig is host policy. Tool arguments cannot extend its grants.
type EnvironmentConfig struct {
	AutoDiscover bool
	ExtraPath    []string
	Variables    map[string]string
	Trusted      []TrustedDirectory
	// ExcludedRoots are host-registered workspaces. Neither PATH nor SDK
	// discovery may take a tool from an unrelated checkout.
	ExcludedRoots []string
}

func (cfg EnvironmentConfig) clone() EnvironmentConfig {
	cfg.ExtraPath = slices.Clone(cfg.ExtraPath)
	cfg.Trusted = slices.Clone(cfg.Trusted)
	cfg.ExcludedRoots = slices.Clone(cfg.ExcludedRoots)
	cfg.Variables = maps.Clone(cfg.Variables)
	return cfg
}

var variableName = regexp.MustCompile("^[a-zA-Z_][a-zA-Z_0-9]*$")
var privateVariable = regexp.MustCompile("(^|_)(TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIALS?|AUTH|PRIVATE_KEY|API_?KEY|ACCESS_KEY|KEY|COOKIE|BEARER)($|_)")
var privateValue = regexp.MustCompile(`(?i)//[^/?#\s]*@|-----BEGIN [\w ]*PRIVATE KEY-----|\bBearer\s+|^sk-`)
var nodeOption = regexp.MustCompile(`^--(max[-_]old[-_]space[-_]size=[1-9][0-9]{0,5}|enable-source-maps|no-warnings|trace-warnings|trace-deprecation|no-deprecation|unhandled-rejections=(strict|throw|warn|none|warn-with-error-code))$`)

func validDirectoryName(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsAny(path, "\x00\r\n"+string(os.PathListSeparator)) &&
		(runtime.GOOS != "windows" || len(filepath.VolumeName(path)) == 2 && !strings.ContainsAny(path[2:], "\":<>|?*"))
}

// ValidateEnvironment checks syntax without inspecting files, running a shell,
// or returning any configured values in errors.
func ValidateEnvironment(cfg EnvironmentConfig) error {
	for _, dir := range cfg.ExtraPath {
		if !validDirectoryName(dir) {
			return fmt.Errorf("%w: invalid executable directory", core.ErrInvalid)
		}
	}
	for _, d := range cfg.Trusted {
		if !validDirectoryName(d.Path) || (d.Access != "read" && d.Access != "write") {
			return core.ErrInvalid
		}
	}
	seen := map[string]bool{}
	for key, value := range cfg.Variables {
		k := strings.ToUpper(key)
		if !variableName.MatchString(key) || !utf8.ValidString(value) || strings.ContainsRune(value, 0) || seen[k] ||
			strings.HasPrefix(k, "QH_") || strings.HasPrefix(k, "QUAIL_") || privateVariable.MatchString(k) ||
			privateValue.MatchString(strings.TrimSpace(value)) {
			return fmt.Errorf("%w: invalid or sensitive environment variable", core.ErrInvalid)
		}
		seen[k] = true
		switch k {
		case "PATH", "PATHEXT", "COMSPEC", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "NODEFAULTCURRENTDIRECTORYINEXEPATH",
			"HOME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA", "PROGRAMFILES", "PROGRAMW6432", "PROGRAMDATA",
			"TMP", "TEMP", "TMPDIR", "BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH",
			"PYTHONHOME", "PSMODULEPATH", "SSH_AUTH_SOCK", "GIT_ASKPASS":
			return fmt.Errorf("%w: reserved environment variable", core.ErrInvalid)
		case "NODE_OPTIONS":
			// An explicit memory limit is useful for builds. Loading a module
			// before every invocation would also affect npm and its scripts.
			for _, option := range strings.Fields(value) {
				if !nodeOption.MatchString(option) {
					return fmt.Errorf("%w: unsupported Node option", core.ErrInvalid)
				}
			}
		case "PYTHONPATH":
			for _, dir := range filepath.SplitList(value) {
				if !validDirectoryName(dir) {
					return fmt.Errorf("%w: invalid Python directory", core.ErrInvalid)
				}
			}
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "GOPROXY", "NPM_CONFIG_PROXY", "NPM_CONFIG_HTTPS_PROXY":
			// GOPROXY also accepts lists of endpoints and the literals direct/off.
			for _, endpoint := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' }) {
				u, err := url.Parse(endpoint)
				if err != nil || u.User != nil || strings.Contains(endpoint, "@") {
					return fmt.Errorf("%w: invalid proxy or embedded credentials", core.ErrInvalid)
				}
			}
		}
	}
	return nil
}

type EnvironmentInfo struct {
	Paths []string          `json:"paths"`
	Tools []EnvironmentTool `json:"tools"`
}

type EnvironmentTool struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// InspectEnvironment uses the same search order as exec_command. Never run
// discovered executables or expose variable values during a settings preview.
func InspectEnvironment(root string, cfg EnvironmentConfig) (EnvironmentInfo, error) {
	if err := ValidateEnvironment(cfg); err != nil {
		return EnvironmentInfo{}, err
	}
	if root != "" {
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			return EnvironmentInfo{}, err
		}
		root, err = filepath.Abs(real)
		if err != nil {
			return EnvironmentInfo{}, err
		}
	}
	search := executableSearch(root, cfg, nil)
	info := EnvironmentInfo{Paths: search.dirs}
	for _, name := range []string{"go", "node", "npm", "git", "python"} {
		path, _ := search.resolve(name, "")
		info.Tools = append(info.Tools, EnvironmentTool{Name: name, Path: path})
	}
	return info, nil
}

// Preserve the account's ordinary tool configuration. Neither discovery nor
// a cache location grants access to the underlying files.
func (s searchPath) environment(cfg EnvironmentConfig) []string {
	env := make(map[string]string)
	for _, pair := range os.Environ() {
		key, val, ok := strings.Cut(pair, "=")
		k := strings.ToUpper(key)
		if !ok || !variableName.MatchString(key) || !inheritable(k, val) {
			continue
		}
		if strings.HasSuffix(k, "_HOME") || strings.HasSuffix(k, "_ROOT") || k == "SDKROOT" {
			if validDirectoryName(val) && s.inWorkspace(filepath.Clean(val)) {
				continue
			}
			if validDirectoryName(val) && localVolume(val) {
				if real, err := resolvedSearchPath(val); err == nil && !s.allowedDirectory(real) {
					continue
				}
			}
		}
		env[key] = val
	}
	if env["LANG"] == "" {
		env["LANG"] = "C.UTF-8"
	}
	if env["TERM"] == "" {
		env["TERM"] = "xterm-256color"
	}
	env["PATH"] = strings.Join(s.dirs, string(os.PathListSeparator))
	if runtime.GOOS == "windows" {
		system := os.Getenv("SystemRoot")
		env["SystemRoot"], env["WINDIR"], env["SystemDrive"] = system, system, filepath.VolumeName(system)
		env["ComSpec"] = filepath.Join(system, "System32", "cmd.exe")
		env["NoDefaultCurrentDirectoryInExePath"] = "1"
		env["PATHEXT"] = ".EXE;.COM;.CMD;.BAT"
		for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "ProgramData", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "OS"} {
			if val := os.Getenv(key); val != "" {
				env[key] = val
			}
		}
	}
	for key, val := range cfg.Variables {
		if runtime.GOOS == "windows" {
			for k := range env {
				if strings.EqualFold(k, key) {
					delete(env, k)
				}
			}
		}
		if k := strings.ToUpper(key); strings.HasSuffix(k, "_HOME") || strings.HasSuffix(k, "_ROOT") || k == "SDKROOT" {
			delete(env, key)
			if val = s.directory(val); val == "" {
				continue
			}
		} else if k == "PYTHONPATH" {
			var dirs []string
			for _, dir := range filepath.SplitList(val) {
				if real := s.directory(dir); real != "" {
					dirs = append(dirs, real)
				}
			}
			if len(dirs) == 0 {
				continue
			}
			val = strings.Join(dirs, string(os.PathListSeparator))
		}
		env[key] = val
	}
	block := make([]string, 0, len(env))
	for k, v := range env {
		block = append(block, k+"="+v)
	}
	slices.Sort(block)
	return block
}

// Never pass harness credentials, authentication sockets, loaded startup
// scripts or flags that silently rewrite execution to child processes.
var hiddenEnvironment = regexp.MustCompile("(?i)(SECRET|TOKEN|PASSWORD|PASSWD|CREDENTIAL|API_?KEY|PRIVATE_KEY|AUTHORIZATION|ACCESS_KEY|SESSION_COOKIE|CONNECTION_STRING|(^|_)(KEY|COOKIE|AUTH|BEARER)($|_))")

func inheritable(k, v string) bool {
	if hiddenEnvironment.MatchString(k) || privateValue.MatchString(strings.TrimSpace(v)) || !utf8.ValidString(v) {
		return false
	}
	for _, prefix := range []string{"QH_", "QUAIL_", "CODEX_", "OPENAI_", "BASH_FUNC_", "GIT_CONFIG_", "LD_", "DYLD_", "SSH_", "GPG_", "AWS_", "AZURE_"} {
		if strings.HasPrefix(k, prefix) {
			return false
		}
	}
	switch k {
	case "PATH", "PATHEXT", "TMPDIR", "TEMP", "TMP", "PWD", "OLDPWD", "BASH_ENV", "ENV", "BASHOPTS", "SHELLOPTS", "PROMPT_COMMAND",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "GIT_ASKPASS", "GIT_SSH_COMMAND", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
		"PYTHONPATH", "PYTHONHOME", "PYTHONSTARTUP", "NODE_OPTIONS", "NODE_PATH", "GOFLAGS", "GOCACHEPROG", "PSMODULEPATH", "RUBYOPT", "PERL5OPT", "JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS", "RUSTC_WRAPPER", "RUSTC_WORKSPACE_WRAPPER", "PAGER", "EDITOR", "VISUAL":
		return false
	case "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "COMSPEC", "NODEFAULTCURRENTDIRECTORYINEXEPATH", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "PROGRAMDATA", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "OS":
		return runtime.GOOS != "windows"
	}
	return true
}

func jobEnvironment(env []string, tmp string) []string {
	return append(slices.Clone(env), "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp)
}
