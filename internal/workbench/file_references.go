package workbench

import (
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// Start is a textarea offset (UTF-16 code units) in the original message.
// The host, never the caller, assigns the part marker. Text parts remain
// ordinary user text for every model adapter. They grant no file access.
type fileReference struct {
	Start int    `json:"start"`
	Path  string `json:"path"`
}

const fileReferencePrefix = "workspace-file:"

func validFileReferencePath(name string) bool {
	if name == "." || len(name) > 4096 || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func referenceToken(name string) string {
	if strings.ContainsAny(name, " \"") {
		return `@"` + strings.ReplaceAll(name, `"`, `\"`) + `"`
	}
	return "@" + name
}

func textUnits(text string) int {
	n := 0
	for _, r := range text {
		n += utf16.RuneLen(r)
	}
	return n
}

// Split once, in source order. A mismatched, overlapping or stale selection
// must not silently point at a different file or a different occurrence.
func referenceParts(text string, refs []fileReference) ([]core.Part, error) {
	if len(refs) > 64 {
		return nil, core.ErrLimit
	}
	var parts []core.Part
	pos, offset := 0, 0
	for _, ref := range refs {
		if !validFileReferencePath(ref.Path) {
			return nil, core.ErrInvalid
		}
		start := pos
		for offset < ref.Start && start < len(text) {
			r, size := utf8.DecodeRuneInString(text[start:])
			start += size
			offset += utf16.RuneLen(r)
		}
		token := referenceToken(ref.Path)
		if offset != ref.Start || !strings.HasPrefix(text[start:], token) {
			return nil, core.ErrInvalid
		}
		if start > pos {
			parts = append(parts, core.Part{Kind: "text", Text: text[pos:start]})
		}
		parts = append(parts, core.Part{Kind: "text", Text: token, Ref: fileReferencePrefix + ref.Path})
		pos, offset = start+len(token), offset+textUnits(token)
	}
	if pos < len(text) || len(parts) == 0 {
		parts = append(parts, core.Part{Kind: "text", Text: text[pos:]})
	}
	return parts, nil
}

// Reconstruct labels only from the marked user parts. A pasted @path, model
// reply or attachment body cannot create a reference. No file lookup on replay.
func messageFileReferences(m core.Message) []fileReference {
	var refs []fileReference
	offset := 0
	for _, part := range m.Parts[:uploadDelimiter(m.Parts)] {
		if part.Kind != "text" {
			break
		}
		if name, ok := strings.CutPrefix(part.Ref, fileReferencePrefix); ok && validFileReferencePath(name) && part.Text == referenceToken(name) {
			refs = append(refs, fileReference{Start: offset, Path: name})
		}
		offset += textUnits(part.Text)
	}
	return refs
}
