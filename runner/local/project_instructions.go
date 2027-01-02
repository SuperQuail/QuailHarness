package local

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

const MaxProjectInstructionBytes = 16 << 10

// ReadProjectInstructions only reads the registered root's AGENTS.md. The
// runner pins the directory and dispatches through core.RunAutomaticRead,
// including the ordinary-file, reparse-point and hard-link checks.
func (r *Runner) ReadProjectInstructions(ctx context.Context, root string) (string, error) {
	def, _ := core.BuiltinTool("read_file")
	data, err := r.Run(ctx, core.ToolContext{
		Root: root, Mode: core.ReadOnly, AutomaticRead: true,
		Call: core.ToolCall{Tool: def.Ref, Args: json.RawMessage(`{"path":"AGENTS.md"}`)},
	})
	if err != nil {
		return "", err
	}
	var page struct{ Content string }
	if err := json.Unmarshal(data, &page); err != nil {
		return "", core.ErrInvalid
	}
	text := page.Content
	if len(text) > MaxProjectInstructionBytes {
		n := MaxProjectInstructionBytes
		for !utf8.RuneStart(text[n]) {
			n--
		}
		text = text[:n]
	}
	return text, nil
}
