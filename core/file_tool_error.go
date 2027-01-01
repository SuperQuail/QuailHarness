package core

import "fmt"

// FileToolError describes a failed file operation without quoting file contents
// or host errors. Index is the one-based edit or hunk number within Path. Lines
// are one-based candidates, or patch input lines for invalid syntax.
type FileToolError struct {
	Cause   error  `json:"-"`
	Code    string `json:"code"`
	Next    string `json:"next"`
	Path    string `json:"path,omitempty"`
	Index   int    `json:"index,omitempty"`
	Matches int    `json:"matches,omitempty"`
	Lines   []int  `json:"lines,omitempty"`
}

func (e *FileToolError) Error() string {
	s := e.Code
	if e.Index > 0 {
		s += fmt.Sprintf(" (item %d)", e.Index)
	}
	if e.Matches > 0 {
		s += fmt.Sprintf(" %d matches", e.Matches)
	}
	if len(e.Lines) > 0 {
		s += fmt.Sprintf(" lines %v", e.Lines)
	}
	return s + ". " + e.Next
}

func (e *FileToolError) Unwrap() error { return e.Cause }

func fileChangedError(path string) *FileToolError {
	return &FileToolError{Cause: ErrConflict, Code: "file_changed", Path: path,
		Next: "Read the current file and recheck your changes before retrying."}
}
