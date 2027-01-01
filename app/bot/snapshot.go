package bot

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// Snapshot is a display-only read of one committed thread. Items are the
// authorized dispatch records, not live run states or authorization to act.
type Snapshot struct {
	Turns     []Turn
	Items     []Item
	Active    *Preview
	Next      string
	Completed bool
}

// VisibleItems returns the current bindings without opening any workspace.
// Use List or Control when a decision requires authoritative run state.
func (s *Service) VisibleItems(ctx context.Context) ([]Item, error) {
	h, targets, err := s.readThread(ctx)
	if err != nil {
		return nil, err
	}
	return h.visibleItems(targets), ctx.Err()
}

func (s *Service) readThread(ctx context.Context) (thread, []Target, error) {
	h, err := s.load(ctx)
	if err != nil {
		return thread{}, nil, err
	}
	targets, err := s.cfg.Targets(ctx)
	return h, targets, err
}

func (h *thread) visibleItems(targets []Target) []Item {
	byID := make(map[string]Target, len(targets))
	for _, t := range targets {
		id := t.ID
		if _, duplicate := byID[id]; duplicate {
			t = Target{} // same ambiguity rule as target()
		}
		byID[id] = t
	}
	items := make([]Item, len(h.Entries))
	for i, e := range h.Entries {
		if e.authorizedTarget(byID[e.Item.WorkspaceID], "view") {
			items[i] = e.Item
		} else {
			items[i] = Item{ID: e.Item.ID, Number: e.Item.Number, State: "Restricted"}
		}
	}
	return items
}

func (s *Service) displayItem(ctx context.Context, it Item) Item {
	if it.RunID == "" {
		return it
	}
	it.State, it.WaitReason = "Unverified", ""
	if s.cfg.ReadRun == nil || ctx.Err() != nil {
		return it
	}
	r, err := s.cfg.ReadRun(ctx, it)
	if err == nil && r.ID == it.RunID && r.SessionID == it.SessionID && r.TaskID == it.TaskID {
		it.State, it.WaitReason = r.State, r.WaitReason
	} else if errors.Is(err, core.ErrNotFound) {
		it.State, it.WaitReason = "Deleted", "会话已删除"
	}
	return it
}

func (s *Service) displayItems(ctx context.Context, h *thread, targets []Target) []Item {
	items := h.visibleItems(targets)
	for i, it := range items {
		items[i] = s.displayItem(ctx, it)
	}
	return items
}

// Snapshot reads turns, dispatches and the active draft together. The cursor
// counts from the start of the append-only turn log, so a concurrent append
// cannot move the older page. A reconnect receipt is independent of the page.
func (s *Service) Snapshot(ctx context.Context, page app.Page, runID string) (Snapshot, error) {
	if page.Limit == 0 {
		page.Limit = 50
	}
	if page.Limit < 1 || page.Limit > 200 {
		return Snapshot{}, core.ErrInvalid
	}
	h, targets, err := s.readThread(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	end := len(h.Turns)
	if page.After != "" {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(page.After)
		if err != nil {
			return Snapshot{}, core.ErrInvalid
		}
		end, err = strconv.Atoi(string(raw))
		if err != nil || end < 1 || end > len(h.Turns) {
			return Snapshot{}, core.ErrInvalid
		}
	}
	start := max(0, end-page.Limit)
	out := Snapshot{Turns: h.Turns[start:end:end], Items: s.displayItems(ctx, &h, targets)}
	if start > 0 {
		out.Next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(start)))
	}
	if h.Active != nil {
		p := h.Active.snapshot()
		out.Active = &p
	}
	if runID != "" {
		for i := len(h.Turns) - 1; i >= 0; i-- {
			if h.Turns[i].Request.Key == runID {
				// A pending dispatch has not yet committed a receipt.
				out.Completed = h.Turns[i].Stopped || h.Turns[i].Reply.Text != ""
				break
			}
		}
	}
	// Reuse the binding verdict above for every historical occurrence.
	visible := func(item Item) bool {
		if item.Number <= 0 || item.Number > len(out.Items) {
			return false
		}
		bound := out.Items[item.Number-1]
		return bound.State != "Restricted" && bound.ID == item.ID && bound.WorkspaceID == item.WorkspaceID && bound.ProjectID == item.ProjectID
	}
	for i := range out.Turns {
		filterReply(&out.Turns[i].Reply, targets, visible)
	}
	return out, ctx.Err()
}
