package app

import (
	"bytes"
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// Reconstruct only whitelisted fields, even for reconciled receipts. A host
// error string must never be a model-facing reason or suggestion.
func fileReceiptFeedback(call core.ProposedCall, result core.ToolResult) (core.ToolOutput, bool) {
	if result.Failure.Code == "denied" {
		if call.Tool.Name == "apply_patch" && result.Failure.ReasonCode == "unsupported_patch_op" {
			return core.FileToolFeedback(call, &core.FileToolError{Cause: core.ErrDenied, Code: result.Failure.ReasonCode})
		}
		return core.FileToolFeedback(call, core.ErrDenied)
	}
	var stored struct {
		Error string `json:"error"`
		core.FileToolError
	}
	if result.State != "Failed" || json.Unmarshal(result.Data, &stored) != nil || stored.Error == "" {
		return core.ToolOutput{}, false
	}
	stored.Code = stored.Error
	return core.FileToolFeedback(call, &stored.FileToolError)
}

// Only settled model calls with a readable payload can supply a locator.
// Never expose a host action, raw failure or recursive result_read receipt.
func readableToolReceipt(t taskRow, c callRow, id string) bool {
	return c.Result.CallID == id && c.Result.State == "Succeeded" && c.Result.Failure == nil &&
		c.ModelCallID != "" && c.TurnID != "" && c.Ordinal > 0 && !c.HostSpawn &&
		c.Call.Tool.Name != "result_read" && hasRef(t.Tools, c.Call.Tool) && c.Workspace == t.Workspace &&
		utf8.Valid(c.Result.Data) && json.Valid(c.Result.Data)
}

func (e *Engine) toolOutputLocator(ctx context.Context, t taskRow, f *executionFrame, outputs []core.ToolOutput) func(int) string {
	if !containsTool(t.Tools, "result_read") {
		return nil
	}
	return func(i int) string {
		p := f.Plan.Calls[i]
		if p.Tool.Name == "result_read" || outputs[i].CallID != p.CallID {
			return ""
		}
		id, ok, err := (toolsService{e}).priorToolCall(ctx, t.ID, f.Plan.HostCall(p), []Option{Key(f.TurnID + "/" + p.CallID)})
		if err != nil || !ok {
			return ""
		}
		c, err := read[callRow](ctx, e, "tool_calls", id)
		if err != nil || !readableToolReceipt(t, c, id) || c.TurnID != f.TurnID || c.ModelCallID != p.CallID ||
			c.TaskID != t.ID || c.RunID != t.RunID || c.Ordinal != i+1 || c.Call.Tool != p.Tool || !bytes.Equal(c.Result.Data, outputs[i].Data) {
			return ""
		}
		return id
	}
}

// Only a durable model call selects the model-facing byte stream. Host calls
// and Tools().Result keep the exact original receipt.
type modelResultRead struct{}

func (e *Engine) readToolResult(ctx context.Context, t taskRow, args json.RawMessage) (json.RawMessage, error) {
	var in struct {
		ID            string `json:"result_id"`
		Offset, Limit int
	}
	if json.Unmarshal(args, &in) != nil || len(in.ID) != 32 || in.Offset < 0 || in.Limit < 0 || in.Limit > 8192 {
		return nil, core.ErrInvalid
	}
	if in.Limit == 0 {
		in.Limit = 4096
	}
	if in.Limit < 4 {
		return nil, core.ErrInvalid
	}
	var data []byte
	err := e.store.View(ctx, func(r Reader) error {
		c, err := get[callRow](r, "tool_calls", in.ID)
		if err != nil || !containsTool(t.Tools, "result_read") || !readableToolReceipt(t, c, in.ID) {
			return core.ErrDenied
		}
		if c.TaskID != t.ID {
			// Restrict cross-run reads to completed main tasks in the same session
			// and model route, excluding external grants and deferred capabilities.
			from, err := get[taskRow](r, "tasks", c.TaskID)
			if err != nil || t.SessionID == "" || t.SessionID != from.SessionID || from.RunID != c.RunID || from.ID != c.TaskID || from.ModelID != t.ModelID || from.Mode != t.Mode || from.ParentID != "" || from.InstanceID != "" || t.ParentID != "" || t.InstanceID != "" || (from.State != "Succeeded" && from.State != "Partial") || c.CommandBinding.File.Path != "" || e.needsLoad(c.Call.Tool) {
				return core.ErrDenied
			}
		} else if c.RunID != t.RunID {
			return core.ErrDenied
		}
		data = c.Result.Data
		if ctx.Value(modelResultRead{}) == true {
			// Calculate every offset on the same complete, version-free JSON.
			// A result_read page never contributes to the task's read set.
			data = core.ModelToolData(c.Call.Tool.Name, data)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if in.Offset >= len(data) || !utf8.RuneStart(data[in.Offset]) {
		return nil, core.ErrInvalid
	}
	end := min(in.Offset+in.Limit, len(data))
	for end < len(data) && !utf8.RuneStart(data[end]) {
		end--
	}
	result := map[string]any{"bytes": len(data), "offset": in.Offset, "text": string(data[in.Offset:end])}
	if end < len(data) {
		result["next_offset"] = end
	}
	return raw(result), nil
}
