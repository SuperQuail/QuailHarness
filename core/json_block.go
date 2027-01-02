package core

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// UnwrapJSONBlock removes a single whole-response JSON or plain code fence.
// Callers must still validate the complete result against their JSON contract.
func UnwrapJSONBlock(text string) string {
	header, rest, ok := strings.Cut(strings.TrimSpace(text), "\n")
	if !ok {
		return text
	}
	switch strings.TrimSuffix(header, "\r") {
	case "```json", "```":
	default:
		return text
	}
	body, ok := strings.CutSuffix(rest, "\n```")
	if !ok {
		return text
	}
	// Literal backticks in a JSON string (for example, a Markdown file)
	// are data. A new fence line means this is not a single block.
	for line := range strings.Lines(body) {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			return text
		}
	}
	return strings.TrimSuffix(body, "\r")
}

// UnmarshalJSONBlock accepts one complete JSON value, optionally fenced.
// Reject duplicate object keys at every level before decoding into a struct.
func UnmarshalJSONBlock(text string, dst any) error {
	body := UnwrapJSONBlock(text)
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if !utf8.ValidString(body) || !uniqueToolKeys(dec, 0) {
		return ErrInvalid
	}
	return json.Unmarshal([]byte(body), dst)
}
