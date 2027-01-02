package approval

import (
	"encoding/json"
	"slices"
	"strconv"
)

// Inspection is a closed list of already collected, redacted details. Zero
// remaining means the model must decide with what it has. No lookup by path.
type Inspection struct {
	Available  []string `json:"available,omitempty"`
	Remaining  int      `json:"remaining"`
	Correction string   `json:"correction,omitempty"`
}

func inspectionRequest(text string) bool {
	var req struct{ Decision string }
	return json.Unmarshal([]byte(text), &req) == nil && req.Decision == "inspect"
}

// Enrich returns false when optional evidence could not be delivered. In
// that case never use the review to establish a precedent.
func (p *Prompt) Enrich(sources Sources, previous *Precedent) bool {
	if len(sources.Items) == 0 && previous == nil {
		return true
	}
	var ev Evidence
	if json.Unmarshal(p.Evidence, &ev) != nil {
		return false
	}
	ev.Previous = previous
	details := make(map[string]Detail)
	for _, item := range sources.Items {
		if preview, cut := Clip(item.Text, previewBytes); cut && !item.Unavailable {
			if item.preview != "" {
				preview = item.preview
			}
			item.ID = "E" + strconv.Itoa(len(details)+1)
			details[item.ID] = item
			ev.Inspection.Available = append(ev.Inspection.Available, item.ID)
			item.Text, item.Truncated = preview, true
		}
		ev.Related = append(ev.Related, item)
	}
	ev.Inspection.Remaining = min(MaxInspections, len(details))
	next, err := encode(ev)
	if err != nil {
		return false
	}
	next.details = details
	*p = next
	return true
}

func (p Prompt) offered(id string) bool {
	_, ok := p.details[id]
	return ok
}

func (p *Prompt) expand(id string) bool {
	var ev Evidence
	if !p.offered(id) || json.Unmarshal(p.Evidence, &ev) != nil || ev.Inspection.Remaining == 0 {
		return false
	}
	index := slices.Index(ev.Inspection.Available, id)
	if index < 0 {
		return false
	}
	for i, item := range ev.Related {
		if item.ID == id {
			ev.Related[i] = p.details[id]
		}
	}
	ev.Inspection.Available = slices.Delete(ev.Inspection.Available, index, index+1)
	ev.Inspection.Remaining--
	if ev.Inspection.Remaining == 0 {
		ev.Inspection.Available = nil
	}
	next, err := encode(ev)
	if err != nil {
		return false
	}
	if ev.Inspection.Remaining > 0 {
		next.details = make(map[string]Detail, len(ev.Inspection.Available))
		for _, k := range ev.Inspection.Available {
			next.details[k] = p.details[k]
		}
	}
	*p = next
	return true
}

func (p *Prompt) closeInspection() {
	var ev Evidence
	if json.Unmarshal(p.Evidence, &ev) != nil {
		return
	}
	ev.Inspection = Inspection{Correction: "Inspection unavailable. Return allow, ask or deny using only the evidence shown."}
	if next, err := encode(ev); err == nil {
		*p = next
		return
	}
	// The original request was already at the byte limit. Closing the list
	// still fits, even when adding an explicit correction does not.
	ev.Inspection = Inspection{}
	if next, err := encode(ev); err == nil {
		*p = next
	}
}
