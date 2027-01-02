package core

import (
	"bytes"
	"context"
	"strings"
	"unicode/utf8"
)

const (
	textBOM       = "\ufeff"
	maxMatchLines = 5
)

func normalizeText(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// textRewrite locates spans in LF text but copies unchanged bytes from raw.
// The two cursors advance together, even across mixed CR, CRLF and LF lines.
type textRewrite struct {
	raw, text string
	pos, off  int
	nextBreak int
	separator string
	out       []byte
}

func newTextRewrite(b []byte) (*textRewrite, error) {
	if len(b) > MaxToolBytes {
		return nil, ErrLimit
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return nil, &FileToolError{Cause: ErrInvalid, Code: "invalid_text", Next: "Select a UTF-8 text file without NUL bytes."}
	}
	raw, bom := strings.CutPrefix(string(b), textBOM)
	w := &textRewrite{raw: raw, text: normalizeText(raw), nextBreak: -1}
	if bom {
		w.out = append(w.out, textBOM...)
	}
	return w, nil
}

// take consumes original bytes through the given normalized offset (exclusive).
func (w *textRewrite) take(end int) string {
	start := w.off
	if len(w.text) == len(w.raw) {
		w.off = end
	} else {
		for i := w.pos; i < end; i++ {
			if strings.HasPrefix(w.raw[w.off:], "\r\n") {
				w.off++
			}
			w.off++
		}
	}
	w.pos = end
	return w.raw[start:w.off]
}

func (w *textRewrite) write(s string) error {
	if len(s) > MaxToolBytes-len(w.out) {
		return ErrLimit
	}
	w.out = append(w.out, s...)
	return nil
}

func lineSeparator(s string) string {
	if strings.HasPrefix(s, "\r\n") {
		return "\r\n"
	}
	return s[:1]
}

// New lines inserted within one line inherit its terminator. Cache the next
// break so replace_all on a long single line does not rescan it for each hit.
func (w *textRewrite) nearbySeparator() string {
	if w.nextBreak >= w.off {
		return w.separator
	}
	if i := strings.IndexAny(w.raw[w.off:], "\r\n"); i >= 0 {
		w.nextBreak = w.off + i
		w.separator = lineSeparator(w.raw[w.nextBreak:])
	} else {
		w.nextBreak, w.separator = len(w.raw), "\n"
		if i := strings.LastIndexAny(w.raw[:w.off], "\r\n"); i >= 0 {
			if i > 0 && w.raw[i] == '\n' && w.raw[i-1] == '\r' {
				i--
			}
			w.separator = lineSeparator(w.raw[i:])
		}
	}
	return w.separator
}

// replace consumes non-overlapping spans from left to right. Reuse each
// replaced line's actual separator, including for an unchanged context line.
func (w *textRewrite) replace(start, end int, replacement string) error {
	if start == 0 && len(w.out) != 0 {
		// The original BOM has already been copied, even if the caller
		// included it with the first line of replacement text.
		replacement = strings.TrimPrefix(replacement, textBOM)
	}
	// Keep shared context at either edge verbatim. In particular a deletion
	// must not shift the old newline styles onto the following lines.
	for start < end && len(replacement) > 0 && w.text[start] == replacement[0] {
		start++
		replacement = replacement[1:]
	}
	stop := end
	for stop > start && len(replacement) > 0 && w.text[stop-1] == replacement[len(replacement)-1] {
		stop--
		replacement = replacement[:len(replacement)-1]
	}
	if err := w.write(w.take(start)); err != nil {
		return err
	}
	old := w.take(stop)
	var sep string
	for {
		line, rest, found := strings.Cut(replacement, "\n")
		if err := w.write(line); err != nil {
			return err
		}
		if !found {
			return w.write(w.take(end))
		}
		if i := strings.IndexAny(old, "\r\n"); i >= 0 {
			sep = lineSeparator(old[i:])
			old = old[i+len(sep):]
		} else if sep == "" {
			sep = w.nearbySeparator()
		}
		if err := w.write(sep); err != nil {
			return err
		}
		replacement = rest
	}
}

func (w *textRewrite) finish() ([]byte, error) {
	if err := w.write(w.raw[w.off:]); err != nil {
		return nil, err
	}
	return w.out, nil
}

// Candidate lines are only a reread hint. Whitespace and quote variants must
// never participate in choosing the actual span to edit.
func nearbyLines(text, needle string) []int {
	first, _, _ := strings.Cut(strings.TrimSpace(needle), "\n")
	if first == "" {
		return nil
	}
	if strings.ContainsAny(first, "'\"`“”‘’") {
		quotes := strings.NewReplacer("'", `"`, "`", `"`, "“", `"`, "”", `"`, "‘", `"`, "’", `"`)
		first, text = quotes.Replace(first), quotes.Replace(text)
	}
	var lines []int
	for n, rest := 1, text; rest != "" && len(lines) < maxMatchLines; n++ {
		line, tail, _ := strings.Cut(rest, "\n")
		if strings.Contains(line, first) {
			lines = append(lines, n)
		}
		rest = tail
	}
	return lines
}

// Match offsets may overlap ("aa" occurs twice in "aaa"). Only replace_all
// explicitly selects left-to-right, non-overlapping occurrences.
func checkUniqueText(ctx context.Context, text, needle string, first int, detail *FileToolError) error {
	if !strings.Contains(text[first+1:], needle) {
		return nil
	}
	if detail.Code == "text_not_found" {
		detail.Next = "Add exact context for one match or set replace_all for all matches."
	} else {
		detail.Next = "Add exact context lines or an @@ anchor to select one range."
	}
	detail.Code = "ambiguous_edit"
	// Count overlapping matches in linear time even on very repetitive input.
	// Build a KMP prefix table only on the ambiguous path.
	prefix := make([]int, len(needle))
	step := func(n int, c byte) int {
		for n > 0 && needle[n] != c {
			n = prefix[n-1]
		}
		if needle[n] == c {
			n++
		}
		return n
	}
	for i := 1; i < len(needle); i++ {
		prefix[i] = step(prefix[i-1], needle[i])
	}
	line, last, matched := 1, 0, 0
	for i := first; i < len(text); i++ {
		if i%65536 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		matched = step(matched, text[i])
		if matched != len(needle) {
			continue
		}
		matched = prefix[matched-1]
		detail.Matches++
		if len(detail.Lines) < maxMatchLines {
			at := i + 1 - len(needle)
			line += strings.Count(text[last:at], "\n")
			last = at
			if len(detail.Lines) == 0 || line != detail.Lines[len(detail.Lines)-1] {
				detail.Lines = append(detail.Lines, line)
			}
		}
	}
	return detail
}

// editLocalText preflights all edits in memory. Only the caller can publish
// the result, after rechecking the original version under the write lock.
func editLocalText(ctx context.Context, b []byte, in fileArgs) ([]byte, error) {
	if len(in.Edits) == 0 {
		return nil, ErrInvalid
	}
	for i, edit := range in.Edits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		w, err := newTextRewrite(b)
		if err != nil {
			return nil, err
		}
		old, fresh := normalizeText(edit.Old), normalizeText(edit.New)
		hasBOM := len(w.out) != 0
		explicitBOM := hasBOM && strings.HasPrefix(old, textBOM)
		if explicitBOM {
			old = strings.TrimPrefix(old, textBOM)
		}
		if old == "" || !utf8.ValidString(old) || !utf8.ValidString(fresh) || strings.IndexByte(old, 0) >= 0 || strings.IndexByte(fresh, 0) >= 0 {
			return nil, &FileToolError{Cause: ErrInvalid, Code: "invalid_edit", Path: in.Path, Index: i + 1,
				Next: "Supply nonempty old text and UTF-8 strings without NUL bytes."}
		}
		detail := &FileToolError{Cause: ErrConflict, Code: "text_not_found", Path: in.Path, Index: i + 1,
			Next: "Read the file and copy exact text, including indentation and quotes."}
		at := strings.Index(w.text, old)
		if at < 0 || explicitBOM && at != 0 {
			detail.Lines = nearbyLines(w.text, old)
			return nil, detail
		}
		if !edit.ReplaceAll && !explicitBOM {
			if err := checkUniqueText(ctx, w.text, old, at, detail); err != nil {
				return nil, err
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := w.replace(at, at+len(old), fresh); err != nil {
				return nil, err
			}
			if !edit.ReplaceAll || explicitBOM {
				break
			}
			next := strings.Index(w.text[w.pos:], old)
			if next < 0 {
				break
			}
			at = w.pos + next
		}
		b, err = w.finish()
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}
