package core

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

const localPathGuidance = " Prefer relative paths. Local tools also accept absolute paths inside the workspace (. for root)."

// LocalFileRunner checks for explicit opt-in. A remote path must never be interpreted
// against the host filesystem, even when its spelling matches the host root.
func LocalFileRunner(r Runner) bool {
	_, ok := r.(interface{ LocalFileTools() })
	return r == nil || ok
}

// LocalFilePath checks the original components before Rel can clean them.
// The result is lexical only. All access still goes through the pinned root.
func LocalFilePath(root, name string) (string, error) {
	if !ordinaryFileName(name) {
		return "", ErrDenied
	}
	if filepath.IsAbs(name) {
		if !filepath.IsAbs(root) {
			return "", ErrDenied
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return "", ErrDenied
		}
		name = rel
	}
	if !localPath(name) {
		return "", ErrDenied
	}
	return filepath.ToSlash(filepath.Clean(name)), nil
}

// OrdinaryAbsoluteFile checks syntax only, including for the external broker.
func OrdinaryAbsoluteFile(name string) bool {
	return filepath.IsAbs(name) && ordinaryFileName(name)
}

func ordinaryFileName(name string) bool {
	if name == "" || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	abs := filepath.IsAbs(name)
	vol := filepath.VolumeName(name)
	if vol != "" && (!abs || len(vol) != 2 || vol[1] != ':' || !asciiLetter(vol[0])) {
		return false
	}
	parts := filepath.ToSlash(name[len(vol):])
	if strings.HasPrefix(parts, "//") || strings.ContainsAny(parts, `:\`) {
		return false
	}
	for part := range strings.SplitSeq(parts, "/") {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return false
		}
		if runtime.GOOS == "windows" {
			// Device aliases with extensions vary across Windows releases.
			stem, _, _ := strings.Cut(part, ".")
			stem = strings.TrimRight(stem, " ")
			if strings.TrimRight(part, ". ") != part || strings.ContainsAny(part, `<>"|?*`) || stem != "" && !filepath.IsLocal(stem) {
				return false
			}
		}
	}
	return true
}

func asciiLetter(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z'
}

func localPatchPaths(root, patch string) (string, error) {
	const header = "*** Update File: "
	var out strings.Builder
	for len(patch) > 0 {
		i := strings.IndexAny(patch, "\r\n")
		if i < 0 {
			i = len(patch)
		}
		line := patch[:i]
		if p, ok := strings.CutPrefix(line, header); ok {
			rel, err := LocalFilePath(root, p)
			if err != nil {
				return "", err
			}
			line = header + rel
		}
		out.WriteString(line)
		if i < len(patch) {
			out.WriteByte(patch[i])
			i++
		}
		patch = patch[i:]
	}
	return out.String(), nil
}

// NormalizeLocalFileCall returns the original call on failure so the host can
// still check a separately authorized external single-file read.
func NormalizeLocalFileCall(root string, call ToolCall) (ToolCall, error) {
	spec, ok := builtins[call.Tool.Name]
	if !ok || spec.managed || call.Tool.Name == "exec_command" || call.Tool.Version != "" && call.Tool != spec.def.Ref {
		return call, nil
	}
	if len(call.Args) > MaxToolBytes {
		return call, ErrLimit
	}
	var args map[string]json.RawMessage
	if !utf8.Valid(call.Args) || json.Unmarshal(call.Args, &args) != nil || args == nil || !uniqueToolKeys(json.NewDecoder(bytes.NewReader(call.Args)), 0) {
		return call, ErrInvalid
	}
	changed := false
	for _, k := range []string{"path", "from", "to", "patch"} {
		b, ok := args[k]
		if !ok {
			continue
		}
		var p string
		if json.Unmarshal(b, &p) != nil || p == "" {
			return call, ErrInvalid
		}
		normalize := LocalFilePath
		if k == "patch" {
			normalize = localPatchPaths
		}
		rel, err := normalize(root, p)
		if err != nil {
			return call, err
		}
		if rel != p {
			args[k], changed = raw(rel), true
		}
	}
	if b, ok := args["baselines"]; ok {
		var bases map[string]json.RawMessage
		if json.Unmarshal(b, &bases) != nil || bases == nil {
			return call, ErrInvalid
		}
		out := make(map[string]json.RawMessage, len(bases))
		for p, base := range bases {
			rel, err := LocalFilePath(root, p)
			if err != nil || out[rel] != nil {
				return call, ErrDenied
			}
			out[rel] = base
			changed = changed || rel != p
		}
		if changed {
			args["baselines"] = raw(out)
		}
	}
	if changed {
		b := raw(args)
		if len(b) > MaxToolBytes {
			return call, ErrLimit
		}
		call.Args = b
	}
	return call, nil
}
