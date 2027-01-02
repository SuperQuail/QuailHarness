package app

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
)

// Display data only. Never feed these records back into the execution frame.
type timelineAppend struct {
	UserTextBytes *int `json:",omitempty"`
	Seq           int64
	Text          string
	MessageID     string      `json:",omitempty"`
	Parts         []core.Part `json:",omitempty"`
	RequestKey    string      `json:",omitempty"`
}

var requestUUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func workbenchKey(key string) string {
	if id, ok := strings.CutPrefix(key, "workbench/"); ok && requestUUID.MatchString(id) {
		return id
	}
	return ""
}

type timelineSnapshot struct {
	messages []core.Message
	runs     map[string]timelineRun
	external bool
}

type timelineRun struct {
	RequestKey     string
	Appends        []timelineAppend
	State          string
	Cursor         int64
	ModelResponded bool
}

// TimelinePosition uses run event numbers, independent of transcript revisions.
type TimelinePosition struct {
	Seq, FailureSeq int64
	RequestKey      string
	ModelResponded  bool // The main task has accepted a model response in this run.
}

// DisplayTimeline returns positions keyed by visible message index. Only a
// visible user input can expose its run's appends, including after a fork.
func (s *Session) DisplayTimeline(ctx context.Context) ([]core.Message, map[int]TimelinePosition, map[string]RunResult, bool, error) {
	s.mu.Lock()
	historyOnly := s.HistoryOnly
	s.mu.Unlock()
	runs := make(map[string]timelineRun)
	snapshot := timelineSnapshot{runs: runs}
	pending, err := s.e.uncommittedTurns(ctx, s.ID, &snapshot, false)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, nil, false, ctx.Err()
		}
		// Committed bodies stay verified by committedHistory. An overlay read
		// failure alone must not discard them; a text-only fallback never
		// returns uncommitted rows here.
		messages, only, committedErr := s.committedHistory(ctx)
		if committedErr != nil {
			return nil, nil, nil, false, committedErr
		}
		return messages, nil, nil, only, nil
	}
	messages := snapshot.messages
	if snapshot.external {
		messages, historyOnly, err = s.committedHistory(ctx)
		if err != nil || historyOnly {
			return messages, nil, nil, historyOnly, err
		}
		// An external history provider may already have committed the turn.
		committed := make(map[string]bool)
		for _, m := range messages {
			if m.Role == "user" {
				committed[m.RunID] = true
			}
		}
		pending = slices.DeleteFunc(pending, func(f failedTurn) bool { return committed[f.input.RunID] })
	}
	out, positions, failures := renderTimeline(messages, pending, runs)
	return out, positions, failures, historyOnly, nil
}

// Both views expand appends only after their original visible user input.
func renderTimeline(messages []core.Message, pending []failedTurn, runs map[string]timelineRun) ([]core.Message, map[int]TimelinePosition, map[string]RunResult) {
	failures := make(map[string]RunResult)
	for _, f := range pending {
		if f.state == "Failed" || f.state == "Unknown" {
			failures[f.input.RunID] = RunResult{RunID: f.input.RunID, State: f.state, Reason: f.reason}
		}
	}
	visible := interleaveFailedTurns(messages, pending, nil)
	out := make([]core.Message, 0, len(visible))
	positions := make(map[int]TimelinePosition)
	for _, m := range visible {
		out = append(out, m)
		r, ok := runs[m.RunID]
		if !ok || m.Role != "user" {
			continue
		}
		delete(runs, m.RunID)
		pos := TimelinePosition{RequestKey: r.RequestKey, ModelResponded: r.ModelResponded}
		if r.State == "Failed" || r.State == "Unknown" {
			pos.FailureSeq = r.Cursor
		}
		positions[len(out)-1] = pos
		for _, a := range r.Appends {
			if a.Seq <= pos.Seq || a.Seq > r.Cursor {
				continue // an invalid append alone must not blank verified history
			}
			pos.Seq, pos.RequestKey = a.Seq, ""
			if requestUUID.MatchString(a.RequestKey) {
				pos.RequestKey = a.RequestKey
			}
			positions[len(out)] = pos
			out = append(out, core.Message{ID: a.MessageID, Role: "user", RunID: m.RunID, Text: a.Text, Parts: a.Parts})
		}
	}
	return out, positions, failures
}
