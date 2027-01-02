package core

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// AutomaticRead checks the syntax of a proposed built-in workspace read.
// Callers must also select a trusted implementation of RunAutomaticRead.
func AutomaticRead(call ToolCall) bool {
	if !supportsAutomaticRead || len(call.Args) > MaxToolBytes {
		return false
	}
	var in fileArgs
	if json.Unmarshal(call.Args, &in) != nil || !automaticReadTarget(call.Tool, in.Path) {
		return false
	}
	return ValidateToolArgs(builtins[call.Tool.Name].def, call.Args) == nil
}

func automaticReadTarget(tool ToolRef, path string) bool {
	switch tool.Name {
	case "read_file", "read_image", "list_dir", "grep", "glob":
		return tool == builtins[tool.Name].def.Ref && (path == "" || automaticReadPath(path))
	}
	return false
}

// RunAutomaticRead restricts direct lookups and each result in a recursive
// search. The same host exclusions apply as for RunLocalToolExcept.
func RunAutomaticRead(ctx context.Context, root string, workspace os.FileInfo, call ToolCall, excluded ...string) (json.RawMessage, error) {
	return runLocalTool(ctx, root, workspace, call, true, excluded)
}

// These are conservative name-based exclusions. An explicitly requested
// sensitive path needs a separate decision even if it is inside the root.
func automaticReadPath(p string) bool {
	if !localPath(p) {
		return false
	}
	for part := range strings.SplitSeq(strings.ToLower(filepath.ToSlash(p)), "/") {
		if part == "." || part == "" {
			continue
		}
		// Avoid ambiguous Windows spellings, including short-name aliases.
		if strings.ContainsAny(part, "~\\") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		switch part {
		case ".git", ".hg", ".svn", ".alma-snapshots", ".agents", ".codex",
			".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config",
			".netrc", "_netrc", ".npmrc", ".pypirc", ".htpasswd", ".git-credentials",
			".gitconfig", ".terraform", ".envrc", "kubeconfig", "authorized_keys":
			return false
		}
		for _, stem := range []string{".env", "credentials", ".credentials", "secrets", ".secrets", "secret", ".secret", "id_rsa", "id_ecdsa", "id_dsa", "id_ed25519"} {
			if part == stem || strings.HasPrefix(part, stem+".") {
				return false
			}
		}
		for _, suffix := range []string{".env", ".pem", ".key", ".p12", ".pfx", ".ppk", ".jks", ".keystore", ".kdbx", ".tfstate", ".tfstate.backup", "-credentials.json"} {
			if strings.HasSuffix(part, suffix) {
				return false
			}
		}
		if strings.HasPrefix(part, "service-account") && strings.HasSuffix(part, ".json") ||
			strings.HasPrefix(part, ".qh-stage-") || strings.HasPrefix(part, ".quail-") {
			return false
		}
	}
	return true
}

// Pin each directory before descending. A renamed parent or a symlink to a
// protected directory inside the root must not redirect the next lookup.
func automaticReadParent(root *os.Root, p string) (*os.Root, string, error) {
	if !automaticReadPath(p) {
		return nil, "", ErrDenied
	}
	dir := root
	rest := filepath.ToSlash(filepath.Clean(p))
	for {
		part, tail, more := strings.Cut(rest, "/")
		if !more {
			return dir, part, nil
		}
		next, err := ordinarySubdirectory(dir, part)
		if dir != root {
			dir.Close()
		}
		if err != nil {
			return nil, "", err
		}
		dir, rest = next, tail
	}
}

func ordinarySubdirectory(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil || !before.IsDir() || !ordinaryEntry(before) {
		return nil, ErrDenied
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, ErrDenied
	}
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		dir.Close()
		return nil, ErrDenied
	}
	return dir, nil
}

// fs.WalkDir must use the same checked open for directory enumeration as for
// individual files. os.Root alone permits symlinks pointing within its tree.
func (reader localReader) Open(name string) (fs.File, error) {
	f, _, err := reader.open(name, true)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Only open matching files for metadata checks. Content reads check the
// handle themselves, and a glob may exclude most of a large tree.
func (reader localReader) listable(p string) bool {
	if !reader.automatic {
		return true
	}
	// File listings must not advertise hard links to protected files.
	f, _, err := reader.open(p, true)
	if err != nil {
		return false
	}
	f.Close()
	return true
}
