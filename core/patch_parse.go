package core

import (
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

type patchFile struct {
	path  string
	hunks []patchHunk
}

type patchHunk struct {
	anchor string
	body   string // prefixed lines, LF-separated, without the final separator
	eof    bool
}

// PatchTargets validates the complete update-only patch and returns its exact
// paths in patch order. It neither opens files nor grants access to them.
func PatchTargets(patch string) ([]string, error) {
	files, err := parseLocalPatch(patch)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(files))
	for i := range files {
		paths[i] = files[i].path
	}
	return paths, nil
}

func invalidPatch(line int, next string) error {
	e := &FileToolError{Cause: ErrInvalid, Code: "invalid_patch", Next: next}
	if line > 0 {
		e.Lines = []int{line}
	}
	return e
}

func unsupportedPatchOperation(line int) error {
	return &FileToolError{Cause: ErrDenied, Code: "unsupported_patch_op", Lines: []int{line}, Next: fileHints["unsupported_patch_op"].next}
}

// Approval and execution must see the same grammar, including malformed tails,
// duplicate targets and operation markers hidden after an otherwise valid hunk.
func parseLocalPatch(patch string) ([]patchFile, error) {
	if len(patch) > MaxToolBytes {
		return nil, ErrLimit
	}
	if !utf8.ValidString(patch) || strings.IndexByte(patch, 0) >= 0 {
		return nil, invalidPatch(0, "Use UTF-8 patch text without NUL bytes.")
	}
	patch = strings.ReplaceAll(strings.ReplaceAll(patch, "\r\n", "\n"), "\r", "\n")
	patch = strings.TrimSuffix(patch, "\n")
	if !strings.HasPrefix(patch, "*** Begin Patch\n") || !strings.HasSuffix(patch, "\n*** End Patch") {
		return nil, invalidPatch(0, "Wrap the patch in *** Begin Patch and *** End Patch.")
	}
	line, rest, _ := strings.Cut(patch, "\n")
	number := 1
	var current string
	advance := func() {
		current = rest
		line, rest, _ = strings.Cut(current, "\n")
		number++
	}
	advance()
	var files []patchFile
	seen := make(map[string]bool)
	for rest != "" {
		p, ok := strings.CutPrefix(line, "*** Update File: ")
		if !ok {
			if strings.HasPrefix(line, "*** ") {
				return nil, unsupportedPatchOperation(number)
			}
			return nil, invalidPatch(number, "Start each file with *** Update File: path.")
		}
		if !localPath(p) || !localPath(strings.ReplaceAll(p, `\`, "/")) || filepath.Clean(p) == "." {
			return nil, ErrDenied
		}
		key := filepath.Clean(p)
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return nil, &FileToolError{Cause: ErrConflict, Code: "invalid_patch", Path: p, Lines: []int{number},
				Next: "Combine all hunks for this file under one Update File header."}
		}
		if len(files) >= 64 {
			return nil, ErrLimit
		}
		seen[key] = true
		f := patchFile{path: p}
		advance()
		for strings.HasPrefix(line, "@@") {
			if line != "@@" && !strings.HasPrefix(line, "@@ ") {
				return nil, invalidPatch(number, "Use @@ or @@ followed by a space and an exact context line.")
			}
			h := patchHunk{anchor: strings.TrimPrefix(line[2:], " ")}
			body := rest
			hasOld, changed := false, false
			advance()
			for !strings.HasPrefix(line, "@@") && !strings.HasPrefix(line, "*** ") {
				if len(line) == 0 || !strings.ContainsAny(line[:1], " +-") {
					return nil, invalidPatch(number, "Prefix each line with a space, - or +.")
				}
				hasOld = hasOld || line[0] != '+'
				changed = changed || line[0] != ' '
				advance()
			}
			if !hasOld || !changed {
				return nil, invalidPatch(number-1, "Include existing lines and at least one change in each hunk.")
			}
			// All hunk lines have a separator before the next header.
			h.body = body[:len(body)-len(current)-1]
			if line == "*** End of File" {
				h.eof = true
				advance()
				if strings.HasPrefix(line, "@@") {
					return nil, invalidPatch(number, "Use *** End of File only after the last hunk for a file.")
				}
			}
			f.hunks = append(f.hunks, h)
		}
		if len(f.hunks) == 0 {
			if strings.HasPrefix(line, "*** Move to:") || strings.HasPrefix(line, "*** Add File:") || strings.HasPrefix(line, "*** Delete File:") {
				return nil, unsupportedPatchOperation(number)
			}
			return nil, invalidPatch(number, "Add an @@ hunk after each Update File header.")
		}
		files = append(files, f)
	}
	if len(files) == 0 || line != "*** End Patch" {
		return nil, invalidPatch(number, "Include at least one Update File block.")
	}
	return files, nil
}
