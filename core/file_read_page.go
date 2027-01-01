package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const maxReadBytes = 50 << 10

// Start/End name the delivered lines. Byte offsets are absolute, zero-based
// and half-open, including any line endings. Range bounds are only needed
// when the caller requested a subset of the file.
type fileReadPage struct {
	Path       string `json:"path"`
	Version    string `json:"version,omitempty"`
	RangeTag   string `json:"range_tag"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	Total      int    `json:"total"`
	StartByte  int    `json:"start_byte"`
	EndByte    int    `json:"end_byte"`
	TotalBytes int    `json:"total_bytes"`
	RangeStart int    `json:"range_start,omitempty"`
	RangeEnd   int    `json:"range_end,omitempty"`
	Content    string `json:"content"`
	Partial    bool   `json:"partial_line,omitempty"`
	LineBytes  int    `json:"line_bytes,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	Next       string `json:"next,omitempty"`
	NextStart  int    `json:"next_start,omitempty"`
	ResultID   string `json:"result_id,omitempty"`
}

// A cursor detects stale or mixed pages. It grants no authority: each read
// still opens and validates the requested file through the normal host path.
func readTag(s string) string {
	digest := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(digest[:12])
}

func (p fileReadPage) cursor(offset int) string {
	position := fmt.Sprintf("%d.%d.%d", offset, p.RangeStart, p.RangeEnd)
	return position + "." + readTag(p.RangeTag+"."+position)
}

func (p *fileReadPage) resume(in fileArgs, b []byte) error {
	invalid := &FileToolError{Cause: ErrInvalid, Code: "invalid_cursor", Next: "Use next with the same path and range."}
	if len(in.Cursor) > 64 {
		return invalid
	}
	var tag string
	if n, err := fmt.Sscanf(in.Cursor, "%d.%d.%d.%s", &p.StartByte, &p.RangeStart, &p.RangeEnd, &tag); err != nil || n != 4 || len(tag) != 16 || p.StartByte <= 0 || p.RangeStart < 0 || p.RangeEnd < 0 {
		return invalid
	}
	if in.Cursor != p.cursor(p.StartByte) {
		return fileChangedError(p.Path)
	}
	start, end := max(1, p.RangeStart), p.RangeEnd
	if end == 0 {
		end = p.Total
	}
	if in.Start != 0 && in.Start != start || in.End != 0 && min(in.End, p.Total) != end || p.StartByte >= len(b) || !utf8.RuneStart(b[p.StartByte]) || b[p.StartByte-1] == '\r' && b[p.StartByte] == '\n' {
		return invalid
	}
	p.Start = 1 + bytes.Count(b[:p.StartByte], []byte("\n"))
	if start > p.Start || p.Start > end || end > p.Total {
		return invalid
	}
	return nil
}

func (p *fileReadPage) more() {
	p.Truncated = true
	p.Next = p.cursor(p.EndByte)
	p.NextStart = 0
	if strings.HasSuffix(p.Content, "\n") {
		p.NextStart = p.End + 1
	}
}

func localText(in fileArgs, b []byte) (any, error) {
	start, end, total, err := textLines(b, in.Start, in.End)
	if err != nil {
		return nil, err
	}
	p := fileReadPage{Path: in.Path, Version: revision(b), Total: total, TotalBytes: len(b), Start: start}
	// Keep a short, non-authorizing tag so later model projections can
	// reissue a cursor even after the host removes the source version.
	p.RangeTag = readTag(p.Path + "\x00" + p.Version)
	if in.Cursor != "" {
		if err := p.resume(in, b); err != nil {
			return nil, err
		}
		end = p.RangeEnd
		if end == 0 {
			end = total
		}
	} else {
		if start > 1 {
			p.RangeStart = start
		}
		if end < total {
			p.RangeEnd = end
		}
		for i := 1; i < start; i++ {
			p.StartByte = lineEnd(b, p.StartByte) + 1
		}
	}
	p.EndByte = p.StartByte
	for i := p.Start; i <= min(end, p.Start+1999); i++ {
		next := min(len(b), lineEnd(b, p.EndByte)+1)
		// Keep a fragment on its own page, including the tail of a long
		// line. A line cursor must never jump over its unread suffix.
		if next-p.StartByte > maxReadBytes || p.StartByte > 0 && b[p.StartByte-1] != '\n' {
			if i == p.Start {
				p.End = i
				p.Partial = true
				p.LineBytes = next - (bytes.LastIndexByte(b[:p.StartByte], '\n') + 1)
				p.EndByte = min(next, p.StartByte+maxReadBytes)
				for p.EndByte < next && !utf8.RuneStart(b[p.EndByte]) {
					p.EndByte--
				}
				if p.EndByte < next && b[p.EndByte-1] == '\r' && b[p.EndByte] == '\n' {
					p.EndByte--
				}
			}
			break
		}
		p.End, p.EndByte = i, next
	}
	p.Content = string(b[p.StartByte:p.EndByte])
	if p.End < end || p.EndByte < len(b) && b[p.EndByte-1] != '\n' {
		p.more()
	}
	return p, nil
}

// Fit a contiguous prefix of a read_file receipt. Never use the raw page's
// cursor after clipping, or infer delivery from a generic head/tail preview.
func previewFileRead(data []byte, budget int, id string) json.RawMessage {
	var p fileReadPage
	if json.Unmarshal(data, &p) == nil && p.Path != "" && len(p.RangeTag) == 16 && p.Start > 0 && p.Start <= p.End && p.End <= p.Total &&
		p.StartByte >= 0 && p.StartByte < p.EndByte && p.EndByte <= p.TotalBytes && p.EndByte-p.StartByte == len(p.Content) {
		p.ResultID = id
		encode := func(n int) json.RawMessage {
			if n == 0 {
				return nil
			}
			page := p
			if n < len(p.Content) {
				if full := strings.LastIndexByte(p.Content[:n], '\n') + 1; full > 0 {
					n = full
					page.End = page.Start + strings.Count(p.Content[:n], "\n") - 1
				} else {
					n = utf8Prefix(p.Content, n)
					if n > 0 && p.Content[n-1] == '\r' && p.Content[n] == '\n' {
						n--
					}
					if n == 0 {
						return nil
					}
					page.End, page.Partial = p.Start, true
					if page.LineBytes == 0 {
						page.LineBytes = strings.IndexByte(p.Content, '\n') + 1
						if page.LineBytes == 0 {
							page.LineBytes = len(p.Content)
						}
					}
				}
				page.Content, page.EndByte = p.Content[:n], p.StartByte+n
				page.more()
			}
			return raw(page)
		}
		if page := fitToolPreview(budget, len(p.Content), encode); page != nil {
			return page
		}
	}
	// No byte was delivered. Preserve the locator when available, without
	// exposing a cursor, byte range or line range that implies progress.
	receipt := map[string]any{"truncated": true}
	if id != "" {
		receipt["result_id"] = id
	}
	return raw(receipt)
}
