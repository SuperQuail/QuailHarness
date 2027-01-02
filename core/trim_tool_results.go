package core

// TrimToolResultsForPressure reduces old successful tool outputs, oldest first,
// until below threshold. tokens is the caller's calibrated input estimate and
// threshold already accounts for the output reserve. The bool reports a change
// to the request view, never to the caller's history.
func TrimToolResultsForPressure(req Request, threshold, tokens int) (Request, bool) {
	if threshold <= 0 || tokens < threshold || !req.canTrimToolResults() {
		return req, false
	}

	// Keep the latest complete batch, even when followed by other messages.
	// Do not let an orphaned or partial batch displace that protection.
	active := activeResultReads(req.Messages)
	changed := false
	var start, end int
	for i := 0; i < len(req.Messages); {
		if req.Messages[i].Role != "tool" {
			i++
			continue
		}
		first := i
		for i < len(req.Messages) && req.Messages[i].Role == "tool" {
			i++
		}
		if first == 0 || !closedToolBatch(req.Messages[first-1], req.Messages[first:i]) {
			continue
		}
		if start > 0 && !settledBatch(req.Messages[start-1:end], active) {
			start, end = first, i
			continue
		}
		for j := start; j < end; j++ {
			part := req.Messages[j].Parts[0]
			if part.Failed {
				continue
			}
			before := textTokens(part.Text)
			if before < 1024 {
				continue
			}
			// Reuse the history projector for the smaller excerpt so that IDs,
			// status and byte cursors still describe the visible data.
			const excerptTokens = 512
			preview := projectToolOutputs([]ToolOutput{{CallID: part.CallID, Data: []byte(part.Text)}}, excerptTokens*10, nil, true)
			if len(preview) != 1 || preview[0].Failed {
				continue
			}
			text := string(preview[0].Data)
			saved := before - textTokens(text)
			if saved <= 0 {
				continue
			}
			if !changed {
				req = CloneRequest(req)
				changed = true
			}
			req.Messages[j].Text = text
			req.Messages[j].Parts[0].Text = text
			// Only the result body changes. Its message, ID and tool overhead
			// cancel out; do not rescan the whole request per candidate.
			tokens -= saved
			if tokens < threshold {
				return req, true
			}
		}
		start, end = first, i
	}
	return req, changed
}

// Chat Completions and Ollama bind plain thinking to the assistant at a
// fixed index. Editing only a tool body preserves that binding. Fail closed
// for unknown, signed, encrypted or malformed protocol checkpoints.
func (r Request) canTrimToolResults() bool {
	if r.protocol == nil {
		return true
	}
	if len(r.protocol.Signed) == 0 {
		return false
	}
	last := -1
	for _, t := range r.protocol.Signed {
		if t.Index <= last || t.Thinking == nil || len(t.Signatures) != 0 || len(t.Thoughts) != 0 || len(t.Blocks) != 0 || len(t.Responses) != 0 {
			return false
		}
		last = t.Index
	}
	return r.validProtocol(r.protocol.Owner)
}

// Reply.Continue emits one result per call, in declaration order. Match
// the entire exchange before changing anything in a parallel batch.
func closedToolBatch(assistant Message, outputs []Message) bool {
	if assistant.Role != "assistant" {
		return false
	}
	seen := make(map[string]bool, len(outputs))
	for _, p := range assistant.Parts {
		if p.Kind != "tool_call" {
			continue
		}
		if p.CallID == "" || seen[p.CallID] || len(outputs) == 0 || len(outputs[0].Parts) != 1 {
			return false
		}
		result := outputs[0].Parts[0]
		if result.Kind != "tool_result" || result.CallID != p.CallID || result.Tool != p.Tool {
			return false
		}
		seen[p.CallID] = true
		outputs = outputs[1:]
	}
	return len(outputs) == 0
}
