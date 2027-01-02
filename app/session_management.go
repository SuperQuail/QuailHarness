package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/core"
)

// Bucket for fixed delete batches. A token record is the only thing a
// confirmation trusts, and it is shared through the Store, so a batch prepared
// by one process can be confirmed by another.
const previewBucket = "delete_previews"

// deleteOutcomeDeleted marks an item a confirmation removed. Any other recorded
// outcome is the reason it was skipped.
const deleteOutcomeDeleted = "deleted"

// deletePreviewTTL bounds how long an unused or already used batch is kept.
// Older tokens report core.ErrNotFound instead of deleting anything.
const deletePreviewTTL = 24 * time.Hour

// DeleteItem is one session inside a fixed delete preview. Only Eligible items
// can be deleted by ordinary confirmation. Reason names any occupying work.
type DeleteItem struct {
	// Running marks executing work that needs a stop prompt before deletion.
	Running bool
	// CanStop selects ConfirmDeleteStopping, including for pending decisions.
	CanStop bool
	// CanDiscard requires the discard option for previously unconfirmed results.
	CanDiscard bool
	ID         string
	Scope      string
	Title      string
	Reason     string
	Version    int64
	Eligible   bool
}

// DeletePreview is one fixed batch a trusted user can confirm once. The token
// binds the selected session IDs, their versions and their creation markers; it
// is not derivable from a filter and must never reach the model. Items hold
// ineligible sessions as well, so a host can show which ones were skipped.
type DeletePreview struct {
	Token string
	Items []DeleteItem
}

// DeleteResult reports the outcome of one confirmation, in request order.
// Deleted lists the sessions this call removed. Skipped maps every other
// requested session to a stable reason.
type DeleteResult struct {
	Deleted []string
	Skipped map[string]string
}

// deletePreviewItem is the stored form of one preview item.
type deletePreviewItem struct {
	Stop        *deleteStop `json:",omitempty"`
	Unconfirmed string      `json:",omitempty"`
	ID          string
	Scope       string
	Title       string
	Reason      string
	Version     int64
	Incarnation string
	Eligible    bool
}

// deletePreviewRow is the token record. Selection is the set of IDs the user
// confirmed; once it is recorded, only a replay of that same set is accepted, so
// a second submission cannot grow into sessions the user did not tick. Decided
// keeps the outcome of every item a confirmation already processed, which is
// what makes a repeated submission return the original result instead of
// deleting a second time.
type deletePreviewRow struct {
	Stop               bool `json:",omitempty"`
	DiscardUnconfirmed bool `json:",omitempty"`
	Created            time.Time
	Items              []deletePreviewItem
	Selection          []string
	Decided            map[string]string
}

// runKey orders two runs of one session: an active run beats a finished one, the
// run the session row points at beats other active runs, and the most recently
// started run wins otherwise.
type runKey struct {
	rank    int
	started time.Time
	id      string
}

func (k runKey) after(other runKey) bool {
	if k.rank != other.rank {
		return k.rank > other.rank
	}
	if !k.started.Equal(other.started) {
		return k.started.After(other.started)
	}
	return k.id > other.id
}

func runKeyOf(run runRow, busy string) runKey {
	rank := 0
	if !terminal(run.State) && activeRunReason(run) != "" {
		rank = 2
		if run.ID == busy {
			rank = 3
		}
	}
	return runKey{rank: rank, started: run.Started, id: run.ID}
}

// ActiveRun returns the run that currently occupies the session. A session
// without active work reports core.ErrNotFound, including one that no longer
// exists; storage failures are returned unchanged. Hosts and the Bot use it to
// answer "is this still running" and to avoid deleting a busy session.
func (e *Engine) ActiveRun(ctx context.Context, sessionID string) (Run, error) {
	if strings.TrimSpace(sessionID) == "" {
		return Run{}, core.ErrInvalid
	}
	var best runRow
	var bestKey runKey
	var found bool
	err := e.store.View(ctx, func(r Reader) error {
		row, err := get[sessionRow](r, "sessions", sessionID)
		if err != nil {
			return err
		}
		if row.Busy != "" {
			busy, err := get[runRow](r, "runs", row.Busy)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
			if err == nil && activeRunReason(busy) != "" {
				best, bestKey, found = busy, runKeyOf(busy, row.Busy), true
				return nil
			}
		}
		return visitRows(r, "runs", func(key string, run runRow) error {
			if run.SessionID != sessionID {
				return nil
			}
			k := runKeyOf(run, row.Busy)
			if k.rank > 0 && (!found || k.after(bestKey)) {
				best, bestKey, found = run, k, true
			}
			return nil
		})
	})
	if err != nil {
		return Run{}, err
	}
	if !found {
		return Run{}, core.ErrNotFound
	}
	return best.Run, nil
}

// LatestRuns returns one run per session in a single pass over the stored runs:
// the active run when the session has one, otherwise the most recently started
// run, including a finished one. Hosts show progress and the last result for a
// whole session list without a lookup per row, and a session that never ran is
// absent. The active run agrees with ActiveRun.
func (e *Engine) LatestRuns(ctx context.Context) (map[string]Run, error) {
	out := map[string]Run{}
	keys := map[string]runKey{}
	err := e.store.View(ctx, func(r Reader) error {
		busy, err := busySessions(r)
		if err != nil {
			return err
		}
		return visitRunIndex(r, func(run runRow, bad bool) {
			if run.SessionID == "" {
				return
			}
			k := runKeyOf(run, busy[run.SessionID])
			if best, ok := keys[run.SessionID]; ok && !k.after(best) {
				return
			}
			if bad {
				run.WaitReason, run.ApprovalID = "", ""
			}
			out[run.SessionID], keys[run.SessionID] = run.Run, k
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PreviewDelete fixes one delete batch for a trusted user to confirm. ids is an
// explicit selection, never a filter, so a submission cannot widen into more
// targets. The returned token covers exactly these sessions with the version and
// creation marker each one had while the preview was taken. An empty selection
// yields a preview without items instead of an error.
func (e *Engine) PreviewDelete(ctx context.Context, ids []string) (DeletePreview, error) {
	if e.ctx.Err() != nil {
		return DeletePreview{}, context.Canceled
	}
	selection, err := deleteSelection(ids)
	if err != nil {
		return DeletePreview{}, err
	}
	departed, err := e.departedDeleteOwners(ctx)
	if err != nil {
		return DeletePreview{}, err
	}
	token := uid()
	row := deletePreviewRow{Created: now()}
	items := make([]DeleteItem, 0, len(selection))
	err = e.update(ctx, func(tx Transaction) error {
		sessions := map[string]deletionHeader{}
		for _, id := range selection {
			x, err := deletionSession(tx, id)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			sessions[id] = x
		}
		work, err := sessionWorkReasons(tx, sessions)
		if err != nil {
			return err
		}
		if err := e.planDeletes(tx, sessions, work, departed); err != nil {
			return err
		}
		incarnations, err := sessionIncarnations(tx, sessions)
		if err != nil {
			return err
		}
		for _, id := range selection {
			x, ok := sessions[id]
			if !ok {
				// Another client removed it before the preview. Keep it visible
				// in the fixed list so a confirmation can report it.
				row.Items = append(row.Items, deletePreviewItem{ID: id, Reason: "missing"})
				items = append(items, DeleteItem{ID: id, Reason: "missing"})
				continue
			}
			w := work[id]
			reason := workReason(w.reasons)
			if incarnations[id] == "" {
				reason, w.stop, w.unconfirmed = "unverified", nil, ""
			}
			row.Items = append(row.Items, deletePreviewItem{
				ID: id, Scope: x.Scope, Title: x.Title, Reason: reason, Version: x.Version, Eligible: reason == "",
				Incarnation: incarnations[id], Stop: w.stop, Unconfirmed: w.unconfirmed,
			})
			items = append(items, DeleteItem{
				ID: id, Scope: x.Scope, Title: x.Title, Reason: reason, Version: x.Version, Eligible: reason == "",
				Running: w.running, CanDiscard: w.unconfirmed != "", CanStop: w.stop != nil,
			})
		}
		if err := prunePreviews(tx, row.Created); err != nil {
			return err
		}
		return put(tx, previewBucket, token, row)
	})
	if err != nil {
		return DeletePreview{}, err
	}
	return DeletePreview{Token: token, Items: items}, nil
}

// ConfirmDelete removes the selected sessions from a fixed preview. A trusted
// user confirms; a model reply, an automatic approval or a script flag cannot
// stand in for that decision, so the token must come from a preview the user
// saw. ids must be a subset of the previewed IDs, in any order; IDs outside the
// preview are denied and nothing is written. An empty selection cancels and
// writes nothing. Each item is re-checked inside the confirming transaction for
// its version, its creation marker and all of its work, and an item that changed
// in between is skipped while the rest proceed. The first confirmation also
// fixes which sessions that decision covers: submitting the same selection again
// returns the recorded result and never deletes twice, while a different
// selection, including a larger one, is denied so a late submission cannot
// delete sessions the user did not tick. A batch that expired before anyone
// confirmed it reports core.ErrNotFound instead of deleting anything.
func (e *Engine) ConfirmDelete(ctx context.Context, token string, ids []string) (DeleteResult, error) {
	return e.confirmDelete(ctx, token, ids, false, false)
}

// ConfirmDeleteIncludingUnconfirmed also allows a trusted user to discard
// CanDiscard records whose owners have left. Items marked CanStop still need
// ConfirmDeleteStopping. This never terminates jobs or authorizes a retry.
func (e *Engine) ConfirmDeleteIncludingUnconfirmed(ctx context.Context, token string, ids []string) (DeleteResult, error) {
	return e.confirmDelete(ctx, token, ids, false, true)
}

// ConfirmDeleteStopping settles CanStop items selected by a trusted user.
// Hosts must confirm stopping Running items before calling it. Items also
// marked CanDiscard require discard=true for the exact previewed outcomes.
// A new or unverified outcome during cancellation always requires a new preview.
func (e *Engine) ConfirmDeleteStopping(ctx context.Context, token string, ids []string, discard bool) (DeleteResult, error) {
	return e.confirmDelete(ctx, token, ids, true, discard)
}

func (item deletePreviewItem) authorized(stop, discard bool) bool {
	if item.Stop != nil {
		return stop && (item.Unconfirmed == "" || discard)
	}
	return item.Eligible || discard && item.Unconfirmed != ""
}

func (e *Engine) confirmDelete(ctx context.Context, token string, ids []string, stop, discard bool) (DeleteResult, error) {
	if strings.TrimSpace(token) == "" {
		return DeleteResult{}, core.ErrInvalid
	}
	if e.ctx.Err() != nil {
		return DeleteResult{}, context.Canceled
	}
	selection, err := deleteSelection(ids)
	if err != nil {
		return DeleteResult{}, err
	}
	if len(selection) == 0 {
		// Cancelling or confirming nothing asks for no change, so this path
		// reads the token and writes nothing. An expired batch is refused here
		// too, so a stale window learns that it has to start over.
		err := e.store.View(ctx, func(r Reader) error {
			row, err := get[deletePreviewRow](r, previewBucket, token)
			if err != nil {
				return err
			}
			return previewExpired(row, now())
		})
		if err != nil {
			return DeleteResult{}, err
		}
		return DeleteResult{Deleted: []string{}, Skipped: map[string]string{}}, nil
	}
	var departed map[string]bool
	if stop || discard {
		departed, err = e.departedDeleteOwners(ctx)
		if err != nil {
			return DeleteResult{}, err
		}
	}
	var row deletePreviewRow
	var first, finishing bool
	var pending []deletePreviewItem
	decide := func(tx Transaction) error {
		var err error
		row, err = get[deletePreviewRow](tx, previewBucket, token)
		if err != nil {
			return err
		}
		if err := previewExpired(row, now()); err != nil {
			return err
		}
		if len(row.Selection) > 0 && (stop != row.Stop || discard != row.DiscardUnconfirmed || !sameDeleteSelection(row.Selection, selection)) {
			// The user ticked this batch once. A replay of exactly those IDs
			// falls through to the recorded outcome, while any other selection
			// is refused before anything is written.
			return fmt.Errorf("%w: a confirmation already covered a different selection", core.ErrDenied)
		}
		items := make(map[string]deletePreviewItem, len(row.Items))
		for _, item := range row.Items {
			items[item.ID] = item
		}
		for _, id := range selection {
			if _, ok := items[id]; !ok {
				return fmt.Errorf("%w: session %s is not part of this preview", core.ErrDenied, id)
			}
		}
		if len(row.Selection) > 0 && !finishing {
			// A concurrent confirmation can join the wait, never dispatch twice.
			for _, id := range row.Selection {
				if _, done := row.Decided[id]; !done {
					pending = append(pending, items[id])
				}
			}
			return nil
		}
		sessions := map[string]deletionHeader{}
		for _, id := range selection {
			if _, done := row.Decided[id]; done {
				continue
			}
			if !items[id].authorized(stop, discard) {
				// The preview already refused this session. It stays refused so
				// a submission can never grow into targets the user never saw.
				continue
			}
			x, err := deletionSession(tx, id)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			sessions[id] = x
		}
		work, err := sessionWorkReasons(tx, sessions)
		if err != nil {
			return err
		}
		if stop && !finishing || discard {
			if err := e.planDeletes(tx, sessions, work, departed); err != nil {
				return err
			}
		}
		incarnations, err := sessionIncarnations(tx, sessions)
		if err != nil {
			return err
		}
		if row.Decided == nil {
			row.Decided = map[string]string{}
		}
		if len(row.Selection) == 0 {
			// This is the decision the user made; later submissions may only
			// repeat it.
			first = true
			row.Selection = slices.Clone(selection)
			row.Stop, row.DiscardUnconfirmed = stop, discard
		}
		for _, id := range selection {
			if _, done := row.Decided[id]; done {
				continue
			}
			item := items[id]
			outcome := ""
			switch x, ok := sessions[id]; {
			case !item.authorized(stop, discard):
				if outcome = item.Reason; outcome == "" {
					outcome = "ineligible"
				}
			case !ok:
				outcome = "missing"
			case x.Version != item.Version || x.Scope != item.Scope:
				outcome = "changed"
			case item.Incarnation == "" || incarnations[id] != item.Incarnation:
				// The session the user saw is gone and another one now uses
				// the same ID, so this item no longer describes a real session.
				outcome = "recreated"
			case work[id].reasons["unverified"]:
				outcome = "unverified"
			case item.Stop != nil && !finishing:
				if !item.Stop.matches(work[id].stop) || item.Unconfirmed != work[id].unconfirmed {
					outcome = "changed"
					break
				}
				if run := work[id].run; run.ID != "" && run.State != "CancelRequested" {
					if err := requestRunCancel(tx, &run, deleteStopReason); err != nil {
						return err
					}
				}
				pending = append(pending, item)
				continue
			case item.Stop != nil && work[id].snapshot() != item.Stop.Snapshot:
				outcome = "changed"
			case item.Unconfirmed != "":
				// Only the exact prior outcomes may remain after cancellation.
				if work[id].stop == nil && work[id].unconfirmed == item.Unconfirmed {
					outcome = deleteOutcomeDeleted
				} else {
					outcome = "changed"
				}
			case workReason(work[id].reasons) != "":
				outcome = workReason(work[id].reasons)
			default:
				outcome = deleteOutcomeDeleted
			}
			if outcome == deleteOutcomeDeleted {
				if err := purgeSession(tx, id); err != nil {
					return err
				}
				if err := tx.Delete("sessions", id); err != nil {
					return err
				}
			}
			row.Decided[id] = outcome
		}
		return put(tx, previewBucket, token, row)
	}
	if err := e.update(ctx, decide); err != nil {
		return DeleteResult{}, err
	}
	if len(pending) != 0 {
		// Workers and runners need the store to settle. Only after they have
		// returned can the confirming transaction check for replacement work.
		if err := e.waitDeleteStops(ctx, token, pending, first); err != nil {
			return DeleteResult{}, err
		}
		finishing = true
		if err := e.update(ctx, decide); err != nil {
			return DeleteResult{}, err
		}
	}
	// Always return the order recorded by the first confirmation.
	result := DeleteResult{Deleted: []string{}, Skipped: map[string]string{}}
	for _, id := range row.Selection {
		if outcome := row.Decided[id]; outcome == deleteOutcomeDeleted {
			result.Deleted = append(result.Deleted, id)
		} else {
			result.Skipped[id] = outcome
		}
	}
	return result, nil
}

// deleteSelection validates an explicit selection and drops duplicates while
// keeping the caller's order.
func deleteSelection(ids []string) ([]string, error) {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return nil, core.ErrInvalid
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

// sameDeleteSelection compares two validated selections as sets, because a host
// may retry the ticked IDs in any order.
func sameDeleteSelection(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	ticked := make(map[string]bool, len(a))
	for _, id := range a {
		ticked[id] = true
	}
	for _, id := range b {
		if !ticked[id] {
			return false
		}
	}
	return true
}

// previewExpired refuses a batch that outlived its TTL without ever being used,
// so a stale window cannot delete anything even before the next preview cleans
// it up. A batch that was already confirmed keeps its recorded receipt: replaying
// it returns the original result and deletes nothing.
func previewExpired(row deletePreviewRow, at time.Time) error {
	if len(row.Decided) > 0 || at.Sub(row.Created) <= deletePreviewTTL {
		return nil
	}
	return fmt.Errorf("%w: delete preview expired", core.ErrNotFound)
}

// An absent creation marker cannot prove continuity across a confirmation.
func sessionIncarnations(tx Reader, sessions map[string]deletionHeader) (map[string]string, error) {
	out := make(map[string]string, len(sessions))
	for id := range sessions {
		incarnation, err := get[string](tx, incarnationBucket, id)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return nil, err
		}
		out[id] = incarnation
	}
	return out, nil
}

// prunePreviews drops expired batches. An expired token reports ErrNotFound, so
// a stale page cannot delete anything.
func prunePreviews(tx Transaction, now time.Time) error {
	return visitRows(tx, previewBucket, func(token string, row deletePreviewRow) error {
		if now.Sub(row.Created) <= deletePreviewTTL {
			return nil
		}
		return tx.Delete(previewBucket, token)
	})
}
