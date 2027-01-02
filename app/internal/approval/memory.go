package approval

import "slices"

// Memory is a bounded task-local index of consumed decisions. It is used
// only to contextualize another review and never satisfies an authorization.
type Memory struct {
	TaskID  string
	Entries []Entry
}
type Entry struct {
	Key      string
	Previous Precedent
}

type Precedent struct {
	Category       string `json:"category"`
	HumanConfirmed bool   `json:"humanConfirmed"`
	Count          int    `json:"count"`
}

func (m Memory) Find(b ApprovalBinding, sources string) *Precedent {
	if m.TaskID != b.TaskID || sources == "" {
		return nil
	}
	key := digest(raw([]any{b, sources}))
	for _, item := range m.Entries {
		if item.Key == key {
			return &item.Previous
		}
	}
	return nil
}

func (m *Memory) Remember(r ApprovalReview) {
	if r.EvidenceIncomplete || r.Source == "fallback" || r.ConsumedAt == nil || r.FailureReason != "" || r.SourcesDigest == "" || r.Decision != "allow" && r.Decision != "ask" {
		return
	}
	if m.TaskID != r.TaskID {
		*m = Memory{TaskID: r.TaskID}
	}
	key := digest(raw([]any{r.ApprovalBinding, r.SourcesDigest}))
	item := Entry{Key: key, Previous: Precedent{Category: r.Category, HumanConfirmed: r.Decision == "ask", Count: 1}}
	if old := m.Find(r.ApprovalBinding, r.SourcesDigest); old != nil {
		item.Previous.HumanConfirmed = item.Previous.HumanConfirmed || old.HumanConfirmed
		item.Previous.Count += old.Count
		m.Entries = slices.DeleteFunc(m.Entries, func(e Entry) bool { return e.Key == key })
	}
	m.Entries = append(m.Entries, item)
	if len(m.Entries) > 16 {
		m.Entries = m.Entries[1:]
	}
}
