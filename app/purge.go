package app

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/superquail/quailharness/app/internal/store/ent/message"
	"github.com/superquail/quailharness/app/internal/store/ent/session"
	"github.com/superquail/quailharness/core"
)

// Every session row carries a random creation marker. It is written by the
// create and fork transactions and removed with the session, so a preview can
// tell a session that was deleted and recreated with the same ID apart from the
// one the user saw. Buckets here hold plain records: hosts that inject their own
// Store need no schema change.
const incarnationBucket = "session_incarnations"

// Reasons a session is still occupied, most specific first. Identifiers are
// stable; a host maps them to localized text without parsing store data. "busy"
// is the fallback for a session row that names an occupying run whose own row is
// gone, so the specific reasons come first.
var workReasons = []string{
	"unverified", "running", "cancel-unconfirmed",
	"pending-approval", "pending-input", "unknown-outcome",
	"active-child", "background-job", "busy",
}

// Only the index and occupancy fields participate in deletion. In particular,
// the ability to bind a session's frozen tools and roles is irrelevant.
type deletionHeader struct {
	ID, Title, Scope, Busy string
	Version                int64
	InternalHistory        *bool
	unverified             bool
}

func deletionSession(tx Reader, id string) (deletionHeader, error) {
	var row deletionHeader
	if db, ok := tx.(sqlTx); ok {
		headers, err := db.sessionHeaders(db.tx.Client.Session.Query().Where(session.IDEQ(id)))
		if err != nil {
			return row, err
		}
		if len(headers) == 0 {
			return row, core.ErrNotFound
		}
		h := headers[0]
		row.unverified = json.Unmarshal(h.Runtime, &row) != nil
		// Only indexed columns establish identity, even on a partial decode.
		row.ID, row.Title, row.Scope, row.Version = h.ID, h.Title, h.Scope, h.Version
	} else {
		data, err := tx.Get("sessions", id)
		if err != nil {
			return row, err
		}
		row.unverified = json.Unmarshal(data, &row) != nil
	}
	row.unverified = row.unverified || row.ID != id || row.Version < 1 || row.InternalHistory == nil
	return row, nil
}

// An incompatible SQL run must block its own session without preventing
// deletion of unrelated sessions in the same transaction.
func visitDeleteRuns(tx Reader, visit func(string, runRow, bool) error) error {
	if _, ok := tx.(sqlTx); !ok {
		return visitRows(tx, "runs", func(id string, r runRow) error { return visit(id, r, false) })
	}
	var visitErr error
	err := visitRunIndex(tx, func(r runRow, bad bool) {
		if visitErr == nil {
			visitErr = visit(r.ID, r, bad)
		}
	})
	if err != nil {
		return err
	}
	return visitErr
}

// workReason picks the single reason a host displays from everything found.
func workReason(found map[string]bool) string {
	for _, reason := range workReasons {
		if found[reason] {
			return reason
		}
	}
	return ""
}

// activeRunReason classifies a run that still owns execution, an unconfirmed
// stop or an unverified outcome. It returns "" once the run finished and its
// result was verified.
func activeRunReason(r runRow) string {
	switch r.State {
	case "", "Succeeded", "Partial", "Failed", "Cancelled":
		return ""
	case "Unknown":
		return "unknown-outcome"
	case "CancelRequested":
		return "cancel-unconfirmed"
	}
	// Running, Committing and any future in-flight state. A run that waits for
	// a decision is blocked on a person, not on the model.
	switch r.WaitReason {
	case "approval":
		return "pending-approval"
	case "input":
		return "pending-input"
	}
	return "running"
}

// sessionWork reports why a session must not be deleted, or "" when it is idle.
// Callers run it inside the write transaction that would remove the session, so
// the occupancy check and the cleanup share one snapshot. Only work of this
// session counts: an open window or a busy sibling in the same directory does
// not occupy it. A finished run keeps its rows until deletion and is ignored,
// while a background job that is still running belongs to the session that
// started it.
func sessionWork(tx Reader, row deletionHeader) (string, error) {
	reasons, err := sessionWorkReasons(tx, map[string]deletionHeader{row.ID: row})
	if err != nil {
		return "", err
	}
	return workReason(reasons[row.ID].reasons), nil
}

// sessionWorkReasons classifies occupancy and binds the execution identities in
// the same snapshot. A terminal run alone is insufficient: an approved tool can
// still be returning its receipt, including a newly promoted background job.
func sessionWorkReasons(tx Reader, targets map[string]deletionHeader) (map[string]*deleteWork, error) {
	found := make(map[string]*deleteWork, len(targets))
	for id, row := range targets {
		w := &deleteWork{reasons: map[string]bool{}, tasks: map[string]taskRow{}, children: map[string]bool{}}
		w.bind("session", id, row.Scope)
		if row.unverified {
			w.invalid, w.reasons["unverified"] = true, true
		}
		if row.Busy != "" {
			w.reasons["busy"] = true
		}
		found[id] = w
	}
	// Never follow contradictory links into a different session's work.
	owner := func(a, b string) string {
		if a == "" {
			return b
		}
		if b != "" && a != b {
			for _, id := range []string{a, b} {
				if w := found[id]; w != nil {
					w.invalid, w.reasons["busy"] = true, true
				}
			}
		}
		return a
	}
	runSession := map[string]string{}
	if err := visitDeleteRuns(tx, func(key string, r runRow, bad bool) error {
		runSession[key] = r.SessionID
		if w := found[r.SessionID]; w != nil {
			if bad || r.ID != key || r.TaskID == "" || r.State == "" || r.Version < 1 && !terminal(r.State) || r.Cursor < 0 {
				w.invalid, w.reasons["unverified"] = true, true
				return nil
			}
			w.bind("run", key, r.ID, r.TaskID, r.Started)
			if reason := activeRunReason(r); reason != "" {
				w.reasons[reason] = true
				// A terminal Unknown still occupies the session for deletion, but
				// must never replace a later run as the cancellation target.
				if r.ID != key {
					w.invalid = true
				}
				if !terminal(r.State) {
					if targets[r.SessionID].Busy != key || w.run.ID != "" {
						w.invalid = true
					}
					w.run = r
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	taskSession := map[string]string{}
	if err := visitRows(tx, "tasks", func(key string, t taskRow) error {
		sid := owner(t.SessionID, runSession[t.RunID])
		taskSession[key] = sid
		if w := found[sid]; w != nil {
			w.bind("task", key, t.ID, t.RunID, t.SessionID, t.ParentID, t.InstanceID, t.Attempt, t.InstructionVersion, t.Scope, t.Workspace)
			if t.Role != "" && !terminal(t.State) {
				w.tasks[key] = t
				w.control("task", key, t.State, t.WaitReason, t.Version, t.Cancel, t.CheckpointID)
				if t.ID != key || t.RunID != w.run.ID || t.SessionID != sid || t.Scope != targets[sid].Scope {
					w.invalid, w.reasons["busy"] = true, true
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := visitRows(tx, "instances", func(key string, c childRow) error {
		sid := owner(taskSession[c.TaskID], runSession[c.RunID])
		if w := found[sid]; w != nil {
			w.bind("child", key, c.ID, c.TaskID, c.ParentID, c.RunID)
			if c.State != "" && !terminal(c.State) {
				w.reasons["active-child"] = true
				w.control("child", key, c.State)
				t := w.tasks[c.TaskID]
				if key != c.ID || t.InstanceID != key || t.RunID != c.RunID || t.ParentID != c.ParentID || !slices.Contains(w.tasks[c.ParentID].Children, key) {
					w.invalid = true
				} else if c.State == "Running" && t.State == "Running" && t.WaitReason == "" && !t.Cancel && w.run.State != "CancelRequested" {
					w.children[t.ID] = true
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := visitRows(tx, "approvals", func(key string, a approvalRow) error {
		if a.State == "Pending" {
			sid := owner(runSession[a.RunID], taskSession[a.TaskID])
			if w := found[sid]; w != nil {
				w.reasons["pending-approval"] = true
				w.control("approval", key, a.TaskID, a.CallID)
				delete(w.children, a.TaskID)
				if key != a.ID || w.tasks[a.TaskID].RunID != a.RunID || a.RunID != w.run.ID {
					w.invalid = true
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	callSession := map[string]string{}
	if err := visitRows(tx, "tool_calls", func(key string, c callRow) error {
		sid := owner(runSession[c.RunID], taskSession[c.TaskID])
		callSession[key] = sid
		if w := found[sid]; w != nil {
			w.bind("call", key, c.Result.CallID, c.TaskID, c.RunID)
			if c.Result.State == "Running" || c.Result.State == "Pending" || c.EffectState == "Dispatched" {
				w.reasons["busy"] = true
				w.calls = append(w.calls, key)
				w.control("call", key, c.Result.State, c.EffectState, c.Queued)
				if c.Result.State == "Pending" {
					delete(w.children, c.TaskID)
				} else if t := w.tasks[c.TaskID]; t.InstanceID != "" && !t.Cancel && w.run.State != "CancelRequested" && !c.Queued {
					w.running = true
				}
				if c.Result.CallID != key || c.RunID != w.run.ID || w.tasks[c.TaskID].RunID != c.RunID {
					w.invalid = true
				}
			}
			if c.Effect && c.Result.State == "Unknown" {
				// A cancelled root may still have an unverified external effect.
				w.reasons["unknown-outcome"] = true
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := visitRows(tx, "jobs", func(key string, j jobRow) error {
		if w := found[callSession[j.CallID]]; w != nil {
			w.bind("job", key, jobGeneration(j), j.Managed)
			if j.State != "" && !jobFinished(j.State) {
				w.reasons["background-job"] = true
				if j.ID != key {
					w.invalid = true
				}
				if j.State == "Unknown" {
					w.unknownJob = true
				} else {
					w.jobs = append(w.jobs, j)
					w.control("job", key, j.State)
					w.running = w.running || j.State == "Running"
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return found, nil
}

// purgeSession runs in the session.delete transaction. Follow persisted owner
// IDs, never a scope or a substring of an input, since sessions can share both.
// External HistoryStore retention is controlled by the host.
func purgeSession(tx Transaction, id string) error {
	owned := map[string]bool{}
	if db, ok := tx.(sqlTx); ok {
		// Message IDs already include the session. Deleting a transcript
		// must not require decoding its former content or attachment format.
		keys, err := db.tx.Client.Message.Query().Where(message.SessionIDEQ(id)).IDs(db.tx.Ctx)
		if err != nil {
			return err
		}
		for _, key := range keys {
			owned[key] = true
		}
	} else if xs, err := get[[]core.Message](tx, "messages", id); err == nil {
		for _, m := range xs {
			owned[messageKey(id, m)] = true
		}
	} else if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	for _, bucket := range []string{"revisions:" + id, "context_points:" + id, "user_inputs:" + id} {
		keys, err := tx.List(bucket)
		if err != nil {
			return err
		}
		for k := range keys {
			if err = tx.Delete(bucket, k); err != nil {
				return err
			}
		}
	}
	if err := visitRows(tx, "sources", func(key string, g SourceGrant) error {
		if g.SessionID == id || g.SourceSessionID == id {
			owned[key] = true
			return tx.Delete("sources", key)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, bucket := range []string{"messages", "context_heads", turnHandoffBucket, fileGrantsBucket, lastRunBucket} {
		if err := tx.Delete(bucket, id); err != nil {
			return err
		}
	}
	// The creation marker goes with its session, so a later session created
	// under the same ID can never inherit an earlier delete preview.
	if err := tx.Delete(incarnationBucket, id); err != nil {
		return err
	}

	err := visitDeleteRuns(tx, func(key string, r runRow, bad bool) error {
		if r.SessionID != id {
			return nil
		}
		if bad {
			return core.ErrConflict
		}
		owned[key] = true
		for _, bucket := range []string{"runs", "acks", "run_owners", chatReplayBucket(id)} {
			if err := tx.Delete(bucket, key); err != nil {
				return err
			}
		}
		events := "events:" + key
		return visitRows(tx, events, func(k string, v Event) error {
			if v.TurnID != "" {
				if err := tx.Delete("context_snapshots", v.TurnID); err != nil {
					return err
				}
			}
			if v.Kind == "agent.message" || v.Kind == "agent.progress" {
				var m core.Message
				if err := json.Unmarshal(v.Data, &m); err != nil {
					return err
				}
				if m.ID != "" {
					owned[m.ID] = true
				}
			}
			return tx.Delete(events, k)
		})
	})
	if err != nil {
		return err
	}

	// Process tasks first because attempts, leases, checkpoints, transfers,
	// grants, jobs, and usage_records relate via TaskID/RunID/CallID/ApprovalID.
	type link struct {
		SessionID, RunID, TaskID, CallID, ApprovalID, AttemptID string
		RunIDSnake                                              string `json:"run_id"`
		AttemptIDSnake                                          string `json:"attempt_id"`
	}
	for _, bucket := range []string{
		"tasks", "instances", "attempts", "leases", "checkpoints", "transfers",
		"tool_calls", "approval_reviews", "approval_memory", "approvals", "grants", "jobs", "usage_records", "memory", "forgotten_memory",
	} {
		err := visitRows(tx, bucket, func(key string, row link) error {
			if row.SessionID != id &&
				!owned[row.RunID] && !owned[row.RunIDSnake] &&
				!owned[row.TaskID] && !owned[row.CallID] &&
				!owned[row.ApprovalID] && !owned[row.AttemptID] && !owned[row.AttemptIDSnake] {
				return nil
			}
			if bucket == "tasks" {
				for _, b := range []string{"frames", contextUsageBucket, todoPlanBucket} {
					if err := tx.Delete(b, key); err != nil {
						return err
					}
				}
			}
			owned[key] = true
			return tx.Delete(bucket, key)
		})
		if err != nil {
			return err
		}
	}
	if err := purgeArtifacts(tx, id); err != nil {
		return err
	}
	return visitRows(tx, "requests", func(key string, op operation) error {
		var match bool
		switch op.Kind {
		case "session.rename":
			var value Receipt
			if err := json.Unmarshal(op.Value, &value); err != nil {
				return err
			}
			match = value.ID == id
		case "session.create", "session.fork", "skill.load", "tool.call", "memory.save":
			var value string
			if err := json.Unmarshal(op.Value, &value); err != nil {
				return err
			}
			if strings.HasPrefix(op.Kind, "session.") {
				match = value == id
			} else {
				match = owned[value]
			}
		case "source.grant", "source.revoke", "message.edit", "context.compact", "run.send", "run.append", "run.cancel", "usage.set", "models.switch",
			"task.create", "task.update", "task.retry", "task.finish", "agent.send", "agent.continue", "agent.interrupt", "agent.spawn", "agent.report",
			"agent.handoff", "agent.accept", "tool.load", "approval.resolve", "memory.forget":
			var v struct{ ID, SessionID, TaskID, RunID, CallID string }
			if err := json.Unmarshal(op.Value, &v); err != nil {
				return err
			}
			match = v.SessionID == id || owned[v.ID] || owned[v.TaskID] || owned[v.RunID] || owned[v.CallID]
		}
		if match {
			return tx.Delete("requests", key)
		}
		return nil
	})
}

// A fork owns a separate transcript but can still point at the same immutable
// bytes. Retain such bytes until the last authorized transcript is removed.
func purgeArtifacts(tx Transaction, sessionID string) error {
	var references map[string][]string
	return visitRows(tx, "artifacts", func(id string, a artifactRow) error {
		if a.SessionID != sessionID && !slices.Contains(a.RetainedBy, sessionID) {
			return nil
		}
		if references == nil {
			references = make(map[string][]string)
			err := visitRows(tx, "messages", func(sid string, history []core.Message) error {
				for _, msg := range history {
					for _, p := range msg.Parts {
						if p.Kind == "image" && p.Ref != "" && !slices.Contains(references[p.Ref], sid) {
							references[p.Ref] = append(references[p.Ref], sid)
						}
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			// Compaction archives are referenced by a chain of boundaries rather
			// than by a message part. Keep every archive in the full chain of
			// every surviving branch, not only its active head.
			if err := visitRows(tx, "context_heads", func(sid string, _ historyBoundary) error {
				marks, err := compactionChain(tx, sid)
				if err != nil {
					return err
				}
				for _, mark := range marks {
					if mark.ArchiveRef == "" {
						continue
					}
					refs, err := archiveReferences(tx, mark.ArchiveRef)
					if err != nil {
						return err
					}
					for _, ref := range refs {
						if !slices.Contains(references[ref], sid) {
							references[ref] = append(references[ref], sid)
						}
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		a.RetainedBy = append(slices.Clone(references[a.Ref]), references[id]...)
		if len(a.RetainedBy) > 0 {
			a.TaskID, a.SessionID = "", ""
			return put(tx, "artifacts", id, a)
		}
		if err := tx.Delete("artifact_data", id); err != nil {
			return err
		}
		return tx.Delete("artifacts", id)
	})
}

func visitRows[T any](r Reader, bucket string, visit func(string, T) error) error {
	values, err := r.List(bucket)
	if err != nil {
		return err
	}
	for key, value := range values {
		var row T
		if err := json.Unmarshal(value, &row); err != nil {
			return err
		}
		if err := visit(key, row); err != nil {
			return err
		}
	}
	return nil
}
