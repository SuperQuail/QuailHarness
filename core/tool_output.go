package core

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// PreviewToolOutputs bounds the model-visible bodies of one complete reply.
// Short results release their unused share. Refill the original slots so that
// call IDs and failures stay in declaration order across execution groups.
// reference supplies a host-authorized handle only for a clipped result.
// A nil result for a nonempty batch means even a minimal receipt did not fit.
// Stop before dispatch (Reply.Continue also rejects the missing results).
func PreviewToolOutputs(outputs []ToolOutput, window int, reference func(int) string) []ToolOutput {
	return projectToolOutputs(outputs, window, reference, false)
}

func projectToolOutputs(outputs []ToolOutput, window int, reference func(int) string, history bool) []ToolOutput {
	if len(outputs) == 0 {
		return outputs
	}
	if window <= 0 {
		window = DefaultContextWindow
	}
	batch := min(16_000, window/10)
	if batch < len(outputs) {
		return nil
	}
	result := slices.Clone(outputs)
	cost := make([]int, len(outputs))
	order := make([]int, len(outputs))
	for i, out := range outputs {
		order[i] = i
		if !utf8.Valid(out.Data) || !json.Valid(out.Data) {
			result[i].Failed = true
			result[i].Data = json.RawMessage(`{"error":"invalid_tool_output"}`)
		}
		cost[i] = outputCost(result[i].Data)
	}
	slices.SortStableFunc(order, func(a, b int) int { return cost[a] - cost[b] })
	for k, i := range order {
		share := min(8_000, batch/(len(order)-k))
		if cost[i] > share {
			var id string
			if reference != nil && slices.Equal(result[i].Data, outputs[i].Data) {
				id = reference(i)
			}
			result[i].Data = outputPreview(result[i].Data, share, id, history)
			cost[i] = outputCost(result[i].Data)
			if len(result[i].Data) == 0 || cost[i] > share {
				return nil
			}
		} else {
			result[i].Data = slices.Clone(result[i].Data)
		}
		batch -= cost[i]
	}
	return result
}

func outputCost(data []byte) int { return textTokens(string(data)) }

// Excerpts are strings inside a fresh JSON value, never fragments of JSON
// masquerading as a successful complete result. Account for re-escaping.
func outputPreview(data []byte, budget int, id string, history bool) json.RawMessage {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if id == "" && fields["offset"] != nil && fields["bytes"] != nil && fields["text"] != nil {
		if page, ok := previewResultPage(fields, budget); ok {
			return page
		}
	}
	first, last, size, limit := data, data, len(data), len(data)/2
	// Refit an existing preview from its actual excerpts, not from the JSON
	// wrapper. Only a previous model view can carry a host-issued ID forward.
	if history && string(fields["truncated"]) == "true" {
		var previous struct {
			ID         string `json:"result_id"`
			Bytes      int
			Head, Tail string
		}
		if json.Unmarshal(data, &previous) == nil {
			id = previous.ID
			if previous.Bytes > len(previous.Head)+len(previous.Tail) {
				size = previous.Bytes
				first, last = []byte(previous.Head), []byte(previous.Tail)
				limit = min(len(first), len(last))
			}
		}
	}
	if !utf8.ValidString(id) || textTokens(id) > budget {
		id = ""
	}
	if fields["range_tag"] != nil && fields["start_byte"] != nil && fields["end_byte"] != nil && fields["total_bytes"] != nil && fields["content"] != nil && fields["path"] != nil {
		return previewFileRead(data, budget, id)
	}
	if fields["artifact_id"] != nil && fields["content"] != nil {
		if page := previewArtifact(data, budget, id); page != nil {
			return page
		}
		// A generic excerpt is not a delivered line range.
		delete(fields, "next_start")
		delete(fields, "end")
	}
	info := map[string]any{"truncated": true}
	add := func(key string, value any) {
		info[key] = value
		if outputCost(raw(info)) > budget {
			delete(info, key)
		}
	}
	addScalars := func(keys ...string) {
		for _, key := range keys {
			if v := fields[key]; len(v) > 0 && len(v) <= 128 && v[0] != '{' && v[0] != '[' {
				add(key, v)
			}
		}
	}
	addScalars("exit_code", "state")
	// output_ref alone denotes the first chunk of a split command log. Keep
	// the ordered list atomically, before optional metadata and excerpts.
	var firstRef string
	if v := fields["output_ref"]; v != nil {
		_ = json.Unmarshal(v, &firstRef)
	}
	omitted := string(fields["output_refs_omitted"]) == "true"
	if list := fields["output_refs"]; list != nil && !omitted {
		var refs []string
		if json.Unmarshal(list, &refs) == nil && len(refs) > 0 && (firstRef == "" || firstRef == refs[0]) &&
			!slices.ContainsFunc(refs, func(ref string) bool { return strings.TrimSpace(ref) == "" }) {
			firstRef = refs[0]
			add("output_refs", refs)
		}
		omitted = info["output_refs"] == nil
	}
	if omitted {
		add("output_refs_omitted", true)
		if info["output_refs_omitted"] == nil {
			return nil
		}
	}
	if id != "" {
		add("result_id", id)
	}
	if strings.TrimSpace(firstRef) != "" {
		add("output_ref", firstRef)
	}
	if omitted && info["result_id"] == nil && info["output_ref"] == nil {
		return nil
	}
	addScalars("output_error", "error", "status", "artifact_id", "version", "next_start", "job_id",
		"timed_out", "exit_reason", "reason_code", "phase", "retry", "started", "tool", "partial_line", "line_bytes", "start", "end", "total")
	add("bytes", size)
	if fields["error"] != nil {
		// Curated diagnostic guidance may exceed the normal identifier cap.
		// Keep it ahead of excerpts or generic instructions for paging.
		for _, key := range []string{"reason", "next"} {
			if v := fields[key]; len(v) > 0 && len(v) <= 1024 && v[0] == '"' {
				add(key, v)
			}
		}
	}
	if info["next"] == nil && info["result_id"] != nil {
		add("next", "Use result_read with result_id and byte offset.")
	} else if info["next"] == nil && fields["error"] == nil {
		add("next", "Use a narrower read or consult the original receipt.")
	}
	if v := fields["sandbox_hint"]; len(v) > 0 && len(v) <= 512 && v[0] == '"' {
		add("sandbox_hint", v)
	}
	// The serialized receipt often repeats stdout after stderr, so the
	// generic edges can both miss the only actionable error. Reserve room
	// for it after the exit status and locators, including on history refits.
	var stderr string
	if json.Unmarshal(fields["stderr"], &stderr) == nil && stderr != "" {
		remaining := budget - outputCost(raw(info))
		if excerpt := previewStderr(stderr, remaining*2/3, string(fields["stderr_truncated"]) == "true"); excerpt != nil {
			for k, v := range excerpt {
				info[k] = v
			}
		}
	}
	return fitToolPreview(budget, limit, func(n int) json.RawMessage {
		if n > 0 {
			a, b := n, len(last)-n
			for a > 0 && a < len(first) && !utf8.RuneStart(first[a]) {
				a--
			}
			for b < len(last) && !utf8.RuneStart(last[b]) {
				b++
			}
			info["head"], info["tail"] = string(first[:a]), string(last[b:])
		}
		return raw(info)
	})
}

func previewStderr(text string, budget int, alreadyTruncated bool) map[string]any {
	if budget < 10 {
		return nil
	}
	fields := map[string]any{"stderr": text}
	if alreadyTruncated {
		fields["stderr_truncated"] = true
	}
	if len(text) <= budget*4 && outputCost(raw(fields)) <= budget {
		return fields
	}
	fields["stderr_truncated"] = true
	var best string
	fitToolPreview(budget, len(text)/2, func(n int) json.RawMessage {
		first, last := n, len(text)-n
		for first > 0 && !utf8.RuneStart(text[first]) {
			first--
		}
		for last < len(text) && !utf8.RuneStart(text[last]) {
			last++
		}
		chunk := text[:first] + "\n...\n" + text[last:]
		fields["stderr"] = chunk
		data := raw(fields)
		if first > 0 && last < len(text) && outputCost(data) <= budget {
			best = chunk
		}
		return data
	})
	if best == "" {
		return nil
	}
	fields["stderr"] = best
	return fields
}

// Prefer the requested artifact text to duplicate names and digests. Deliver
// whole lines where possible. A prefix of an oversized first line cannot
// advance a line cursor, and must stay partial on a subsequent refit.
func previewArtifact(data []byte, budget int, id string) json.RawMessage {
	var a struct {
		ID                string `json:"artifact_id"`
		Version           int64
		Ref, Content      string
		Start, End, Total int
		Partial           bool `json:"partial_line"`
	}
	if json.Unmarshal(data, &a) != nil || a.ID == "" || a.Start < 1 || a.End < a.Start || a.Total < a.End {
		return nil
	}
	page := map[string]any{"artifact_id": a.ID, "version": a.Version, "start": a.Start, "total": a.Total, "truncated": true}
	if id != "" {
		page["result_id"] = id
	}
	if a.Ref != "" {
		page["ref"] = a.Ref
	}
	encode := func(n int) json.RawMessage {
		end, partial := a.End, a.Partial
		if n < len(a.Content) {
			if complete := strings.LastIndexByte(a.Content[:n], '\n') + 1; complete > 0 {
				n = complete
				end = a.Start + strings.Count(a.Content[:n], "\n") - 1
			} else {
				n = utf8Prefix(a.Content, n)
				end, partial = a.Start, true
			}
		}
		if n == 0 && a.Content != "" {
			return nil
		}
		page["content"], page["end"] = a.Content[:n], end
		delete(page, "partial_line")
		delete(page, "next_start")
		if partial {
			page["partial_line"] = true
		} else if end < a.Total {
			page["next_start"] = end + 1
		}
		return raw(page)
	}
	if body := fitToolPreview(budget, len(a.Content), encode); body != nil || a.Ref == "" {
		return body
	}
	// The (artifact_id, version) pair already identifies the same artifact.
	delete(page, "ref")
	return fitToolPreview(budget, len(a.Content), encode)
}

func utf8Prefix(text string, n int) int {
	for n > 0 && n < len(text) && !utf8.RuneStart(text[n]) {
		n--
	}
	return n
}

// A result_read page must remain a contiguous slice of the original JSON.
// Recognize only the complete range envelope, including a final page with
// no next_offset. If even one rune cannot fit, do not report any progress.
func previewResultPage(fields map[string]json.RawMessage, budget int) (json.RawMessage, bool) {
	var offset, total, next int
	var text string
	if json.Unmarshal(fields["offset"], &offset) != nil || json.Unmarshal(fields["bytes"], &total) != nil ||
		json.Unmarshal(fields["text"], &text) != nil || offset < 0 || offset >= total || len(text) == 0 || len(text) > total-offset {
		return nil, false
	}
	if offset+len(text) < total {
		if len(fields) != 4 || json.Unmarshal(fields["next_offset"], &next) != nil || next != offset+len(text) {
			return nil, false
		}
	} else if len(fields) != 3 {
		return nil, false
	}
	return fitToolPreview(budget, len(text), func(n int) json.RawMessage {
		n = utf8Prefix(text, n)
		if n == 0 {
			return nil
		}
		page := map[string]any{"offset": offset, "bytes": total, "text": text[:n]}
		if offset+n < total {
			page["next_offset"] = offset + n
		}
		return raw(page)
	}), true
}

// Grow probes gradually, then bisect on byte positions. Only the actual
// encoded JSON determines whether a candidate fits.
func fitToolPreview(budget, limit int, encode func(int) json.RawMessage) json.RawMessage {
	if budget <= 0 {
		return nil
	}
	best := encode(0)
	for lo, hi := 0, limit; lo < hi; {
		n := min(lo+(hi-lo+1)/2, max(budget, 2*lo))
		candidate := encode(n)
		if outputCost(candidate) <= budget {
			lo, best = n, candidate
		} else {
			hi = n - 1
		}
	}
	return best
}

// Apply the same deterministic projection when starting a new standalone
// turn from raw history or rebuilding that view after a checkpoint.
func previewHistory(messages []Message, window int) error {
	for i := 0; i < len(messages); {
		if messages[i].Role != "tool" {
			i++
			continue
		}
		from := i
		for i < len(messages) && messages[i].Role == "tool" {
			i++
		}
		if from == 0 || !closedToolBatch(messages[from-1], messages[from:i]) {
			continue
		}
		batch := make([]ToolOutput, i-from)
		for j, m := range messages[from:i] {
			p := m.Parts[0]
			data := json.RawMessage(p.Text)
			// Generic head/tail excerpts can quote metadata inside strings.
			// Keep read_file intact until the contiguous page has its cursor.
			if !p.Failed && p.Tool.Name != "read_file" {
				data = ModelToolData(p.Tool.Name, data)
			}
			batch[j] = ToolOutput{CallID: p.CallID, Data: data, Failed: p.Failed}
		}
		projected := projectToolOutputs(batch, window, nil, true)
		if len(projected) != len(batch) {
			return ErrLimit
		}
		for j, out := range projected {
			m := &messages[from+j]
			m.Text = string(out.Data)
			m.Parts = slices.Clone(m.Parts)
			m.Parts[0].Text, m.Parts[0].Failed = m.Text, out.Failed
		}
	}
	// Standalone compaction also consumes this detached history directly.
	ProjectFileMessages(messages)
	return nil
}
