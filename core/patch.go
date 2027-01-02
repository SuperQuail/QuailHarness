package core

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"
)

var unifiedHunkHeader = regexp.MustCompile(`^-\d+(,\d+)? \+\d+(,\d+)? @@`)

type patchChange struct {
	name          string
	before, after []byte
	mode          fs.FileMode
}

// Update existing files only. Every target must already be represented in the
// map used for authorization, exclusions and locking before opening any file.
func applyLocalPatch(ctx context.Context, r *os.Root, in fileArgs) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := parseLocalPatch(in.Patch)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if in.Baselines[file.path] == "" {
			return nil, &FileToolError{Cause: ErrConflict, Code: "version_required", Path: file.path,
				Next: "Read every patch target before retrying."}
		}
	}
	if len(files) != len(in.Baselines) {
		return nil, invalidPatch(0, "Include versions for exactly the updated files.")
	}

	plan := make([]patchChange, 0, len(files))
	versions := make(map[string]string, len(files))
	total := 0
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		b, mode, err := readLocal(r, file.path)
		if err != nil {
			return nil, err
		}
		if revision(b) != in.Baselines[file.path] {
			return nil, fileChangedError(file.path)
		}
		total += len(b)
		if total > 16<<20 {
			return nil, ErrLimit
		}
		after, err := file.apply(ctx, b)
		if err != nil {
			return nil, err
		}
		versions[file.path] = revision(after)
		plan = append(plan, patchChange{file.path, b, after, mode})
	}
	for i, c := range plan {
		if err := replaceLocal(ctx, r, c.name, c.mode, c.after, in.Baselines[c.name]); err != nil {
			return nil, rollbackLocalPatch(context.WithoutCancel(ctx), r, plan[:i], versions, err)
		}
	}
	return map[string]any{"versions": versions, "previous_versions": in.Baselines}, nil
}

// Restore only versions written by this patch. Continue after a failure, and
// keep the unknown outcome visible even if a filesystem error is also present.
func rollbackLocalPatch(ctx context.Context, r *os.Root, written []patchChange, versions map[string]string, failure error) error {
	var undo error
	for i := len(written) - 1; i >= 0; i-- {
		c := written[i]
		if err := replaceLocal(ctx, r, c.name, c.mode, c.before, versions[c.name]); err != nil {
			undo = errors.Join(undo, err)
		}
	}
	if undo != nil {
		return &FileToolError{Cause: errors.Join(ErrOutcomeUnknown, failure, undo), Code: "rollback_failed",
			Next: "The patch may be partially applied. Check every target before proceeding."}
	}
	return failure
}

func (f patchFile) apply(ctx context.Context, b []byte) ([]byte, error) {
	w, err := newTextRewrite(b)
	if err != nil {
		return nil, err
	}
	// Delimit both sides so a match is always a sequence of complete lines.
	// The leading delimiter's index equals the offset in the unpadded text.
	original := "\n" + w.text
	if !strings.HasSuffix(original, "\n") {
		original += "\n"
	}
	hasBOM := len(w.out) != 0
	cursor := 0
	for i, h := range f.hunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		detail := &FileToolError{Cause: ErrConflict, Code: "patch_context_mismatch", Path: f.path, Index: i + 1,
			Next: "Read the file. Match complete original lines in order without overlapping earlier hunks."}
		if h.anchor != "" {
			var firstLine bool
			if hasBOM {
				h.anchor, firstLine = strings.CutPrefix(h.anchor, textBOM)
			}
			anchor := "\n" + h.anchor + "\n"
			at := strings.Index(original[cursor:], anchor)
			if at < 0 || firstLine && cursor+at != 0 {
				if unifiedHunkHeader.MatchString(h.anchor) && !strings.Contains(original, anchor) {
					detail.Cause, detail.Code = ErrInvalid, "patch_unified_header"
					detail.Next = fileHints[detail.Code].next
					return nil, detail
				}
				detail.Lines = nearbyLines(w.text, h.anchor)
				detail.Next = "Use an exact line before the hunk as @@ context."
				return nil, detail
			}
			cursor += at + len(anchor) - 1
		}
		// A BOM copied with the first source line pins the match to byte 0.
		// Remove it from this hunk copy so the rendering offsets also agree.
		firstLine := false
		if hasBOM && strings.Contains(h.body, textBOM) {
			rest := h.body
			for strings.HasPrefix(rest, "+") {
				_, rest, _ = strings.Cut(rest, "\n")
			}
			if strings.HasPrefix(rest[1:], textBOM) {
				firstLine = true
				h.body = h.body[:len(h.body)-len(rest)+1] + rest[1+len(textBOM):]
			}
		}
		var old strings.Builder
		old.WriteByte('\n')
		for line := range strings.SplitSeq(h.body, "\n") {
			if line[0] != '+' {
				old.WriteString(line[1:])
				old.WriteByte('\n')
			}
		}
		needle := old.String()
		var at int
		if firstLine {
			if cursor != 0 || !strings.HasPrefix(original, needle) || h.eof && len(original) != len(needle) {
				detail.Lines = []int{1}
				return nil, detail
			}
		} else if h.eof {
			at = len(original) - len(needle)
			if at < cursor || !strings.HasSuffix(original, needle) {
				detail.Lines = nearbyLines(w.text, needle)
				detail.Next = "Match the last lines exactly or remove *** End of File."
				return nil, detail
			}
		} else {
			at = strings.Index(original[cursor:], needle)
			if at < 0 {
				detail.Lines = nearbyLines(w.text, needle)
				return nil, detail
			}
			at += cursor
			if err := checkUniqueText(ctx, original, needle, at, detail); err != nil {
				return nil, err
			}
		}
		if err := h.write(w, at); err != nil {
			return nil, err
		}
		if len(w.out)+len(w.raw)-w.off > MaxToolBytes {
			return nil, ErrLimit
		}
		cursor = at + len(needle) - 1
	}
	return w.finish()
}

// Only emit runs of changed lines. Context lines stay in the original byte
// stream, even when several newline styles occur in the same hunk.
func (h patchHunk) write(w *textRewrite, at int) error {
	start := at
	var added strings.Builder
	flush := func() error {
		if start == at && added.Len() == 0 {
			return nil
		}
		value := added.String()
		added.Reset()
		if at <= len(w.text) {
			return w.replace(start, at, value)
		}
		// The match consumed the virtual delimiter of an unterminated
		// last line. Keep that state for a replacement, append or deletion.
		if start > len(w.text) {
			start = len(w.text)
			value = "\n" + value
		}
		if err := w.replace(start, len(w.text), strings.TrimSuffix(value, "\n")); err != nil {
			return err
		}
		if value == "" {
			w.out = trimLastSeparator(w.out)
		}
		return nil
	}
	for line := range strings.SplitSeq(h.body, "\n") {
		switch line[0] {
		case ' ':
			if err := flush(); err != nil {
				return err
			}
			at += len(line) // prefix takes the place of the LF
			start = at
		case '-':
			at += len(line)
		case '+':
			added.WriteString(line[1:])
			added.WriteByte('\n')
		}
	}
	return flush()
}

func trimLastSeparator(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
	}
	if n := len(b); n > 0 && b[n-1] == '\r' {
		b = b[:n-1]
	}
	return b
}
