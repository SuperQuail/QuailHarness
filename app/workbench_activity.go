package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"
	"github.com/superquail/quailharness/app/internal/store/ent/event"
	"github.com/superquail/quailharness/app/internal/store/ent/record"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/core"
)

// Activity is a read-only projection of one call, public model summary or task.
// Never return execution frames, provider continuations or runner handles.
type Activity struct {
	Seq                                          int64
	Agent                                        *AgentActivity
	ParallelGroup                                string
	UntrackedService                             bool
	ReasoningKind                                string
	ID, RunID, TaskID, TurnID, Kind, Name, State string
	Summary, Error, JobID                        string
	ErrorReason, ErrorField                      string
	CheckpointSkipped                            int
	CheckpointFailed, CheckpointDisabled         bool
	SandboxHint                                  bool
	ExitCode                                     *int64
	Args, Result                                 json.RawMessage
	Truncated                                    bool
}

// AgentActivity is present only for a delegated worker. Manual progress
// tasks may have an agent as their parent but cannot be controlled as one.
type AgentActivity struct {
	ParentID, Note string
	Version, Calls int64
	SessionVersion int64
	CanContinue    bool
	Started        time.Time
	LastSeq        int64
	Messages       []AgentLine
	instanceID     string
}

type reasoningEvent struct {
	Text          string `json:"text"`
	ReasoningKind string `json:"reasoningKind,omitempty"`
}

type argumentIssue struct {
	Tool       string `json:"tool"`
	ReasonCode string `json:"reason_code"`
	Field      string `json:"field,omitempty"`
}

const (
	activityDetailBudget = 2 << 20
	activityCallLimit    = 256 << 10
)

type activityRun struct {
	SessionID, TaskID, State string
	WaitReason, QuestionID   string
	ChildConversation        bool
	events                   []Event
}

// SessionActivity preserves requested run order and first call occurrence.
// Keep all rows, preferring recent calls when budgeting detail. Querying an
// older run alone gives it the same budget as the current one.
func (s *Session) SessionActivity(ctx context.Context, runs []string) ([]Activity, error) {
	return s.sessionActivity(ctx, runs, false)
}

// The failure overlay only needs root receipts for exactly the requested
// runs. Child-only conversations must not consume its detail budget or move
// the end of the ordered batch.
func (s *Session) sessionActivity(ctx context.Context, runs []string, rootToolsOnly bool) ([]Activity, error) {
	var out []Activity
	err := s.e.store.View(ctx, func(r Reader) error {
		session, err := sessionView(r, s.ID)
		if err != nil {
			return err
		}
		seen := make(map[string]bool)
		var ids []string
		for _, id := range runs {
			if id != "" && !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
		var calls []int
		roots := make(map[string]string)
		questions := make(map[string]string)
		// Child-only follow-ups have no main transcript. Traverse their links
		// from the original delegation and verify session ownership per batch.
		for len(ids) > 0 {
			size := min(128, len(ids))
			batch := ids[:size]
			ids = ids[size:]
			index, err := activityIndex(r, s.ID, batch, "", 0)
			if err != nil {
				return err
			}
			for _, id := range batch {
				one := index[id]
				if one == nil {
					continue
				}
				roots[id] = one.TaskID
				if !rootToolsOnly && one.ChildConversation && one.State == "Running" && one.WaitReason == "input" && session.Busy == id && !s.e.historyOnly(session) {
					questions[id] = one.QuestionID
				}
				// Match live invalidation: keep receipts for tools that already
				// ran, but do not attach obsolete reasoning to the revised answer.
				superseded := make(map[string]bool)
				for _, ev := range one.events {
					if ev.Kind == "model.superseded" && ev.TaskID == one.TaskID {
						superseded[ev.TurnID] = true
					}
				}
				used := make(map[string]bool)
				workers := make(map[string]*AgentActivity)
				for _, ev := range one.events {
					if rootToolsOnly && (ev.TaskID != one.TaskID || !strings.HasPrefix(ev.Kind, "tool.") && ev.Kind != "model.invalid_arguments") {
						continue
					}
					item := Activity{Seq: ev.Seq, ID: ev.ID, RunID: id, TaskID: ev.TaskID, TurnID: ev.TurnID}
					if agent := workers[ev.TaskID]; agent != nil {
						switch ev.Kind {
						case "agent.message", "agent.progress", "agent.finished":
							if agent.instanceID != ev.InstanceID {
								continue
							}
							agent.LastSeq = ev.Seq
							if line, ok := agentLine(ev); ok && line.Sender != "user" {
								agent.Messages = append(agent.Messages, line)
							}
						case "model.reasoning", "model.step_text", "model.superseded":
							agent.LastSeq = ev.Seq
						}
					}
					switch {
					case (ev.Kind == "model.reasoning" || ev.Kind == "model.step_text") && ev.TaskID == one.TaskID && !superseded[ev.TurnID]:
						var summary reasoningEvent
						if json.Unmarshal(ev.Data, &summary) != nil || summary.Text == "" {
							continue
						}
						item.Kind, item.Summary = "summary", summary.Text
						item.ReasoningKind = summary.ReasoningKind
						if ev.Kind == "model.step_text" {
							item.Kind = "text"
						}
					case ev.Kind == "model.invalid_arguments" && !superseded[ev.TurnID]:
						var issue argumentIssue
						if json.Unmarshal(ev.Data, &issue) != nil || issue.Tool == "" {
							continue
						}
						item.Kind, item.Name, item.State = "tool", issue.Tool, "Failed"
						item.Error, item.ErrorReason, item.ErrorField = "invalid_arguments", issue.ReasonCode, issue.Field
					case ev.Kind == "agent.started" || ev.Kind == "task.created":
						if used["task:"+ev.TaskID] {
							continue
						}
						t, err := get[struct {
							ID, RunID, SessionID, Role, Goal, State string
							InstanceID, ParentID, Note              string
							Version                                 int64
							Started                                 time.Time
							Consumed                                core.Usage
							Cancel                                  bool
						}](r, "tasks", ev.TaskID)
						if errors.Is(err, core.ErrNotFound) {
							continue
						}
						if err != nil {
							return err
						}
						if t.RunID != id || t.SessionID != s.ID || t.ID != ev.TaskID {
							continue
						}
						used["task:"+t.ID] = true
						item.Kind, item.ID, item.Name, item.Summary, item.State = "task", t.ID, t.Role, t.Goal, t.State
						if ev.Kind == "agent.started" && t.InstanceID != "" && t.InstanceID == ev.InstanceID {
							item.Agent = &AgentActivity{ParentID: t.ParentID, Version: t.Version, Started: t.Started, Calls: t.Consumed.Calls, instanceID: t.InstanceID}
							workers[t.ID] = item.Agent
							item.State = visibleChildState(t.State, one.State, t.Cancel)
							if t.State == "Cancelled" {
								child, err := get[childRow](r, "instances", t.InstanceID)
								if err != nil && !errors.Is(err, core.ErrNotFound) {
									return err
								}
								if child.ID == t.InstanceID && child.TaskID == t.ID && child.RunID == id && child.ParentID == t.ParentID {
									if next := child.NextRunID; next != "" && !seen[next] && terminal(one.State) && validAgentLink(r, session, child) {
										ids = append(ids, next)
										seen[next] = true
									}
									if child.canContinue() && !s.e.historyOnly(session) && one.State != "Unknown" &&
										(terminal(one.State) && session.Busy == "" || one.State == "Running" && session.Busy == id) {
										item.Agent.CanContinue = true
										item.Agent.SessionVersion = session.Version
									}
								}
							}
							if !t.Cancel {
								item.Agent.Note = t.Note
							}
						}
					case strings.HasPrefix(ev.Kind, "tool."):
						var cid string
						if json.Unmarshal(ev.Data, &cid) != nil || cid == "" || used[cid] {
							continue
						}
						used[cid] = true
						// Fill only verified receipts below. Missing and mismatched
						// calls are removed without shifting the other positions.
						item.ID = cid
						calls = append(calls, len(out))
					default:
						continue
					}
					out = append(out, item)
				}
			}
		}
		slices.Reverse(calls)
		budget := activityDetailBudget
		// Only the selected, separately authorized conversation needs the
		// complete text. Share the overview budget with existing receipts.
		for i := len(out) - 1; i >= 0; i-- {
			agent := out[i].Agent
			if agent == nil {
				continue
			}
			for j := len(agent.Messages) - 1; j >= 0; j-- {
				line := &agent.Messages[j]
				if line.Sender == "failure" {
					continue
				}
				if len(line.Text) > min(activityCallLimit, budget) {
					line.Text = "…"
					out[i].Truncated = true
					continue
				}
				budget -= len(line.Text)
			}
		}
		for batch := range slices.Chunk(calls, 16) {
			keys := make([]string, len(batch))
			for i, pos := range batch {
				keys[i] = out[pos].ID
			}
			records, err := activityReceipts(r, keys, min(activityCallLimit, budget))
			if err != nil {
				return err
			}
			for _, pos := range batch {
				a := &out[pos]
				c, ok := records[a.ID]
				if !ok || c.RunID != a.RunID || c.TaskID != a.TaskID {
					continue
				}
				a.Kind, a.Name, a.State = "tool", c.Call.Tool.Name, c.Result.State
				if c.TurnID != "" {
					a.TurnID = c.TurnID
				}
				a.ParallelGroup = c.ParallelGroup
				if c.Queued && a.State == "Running" {
					a.State = "Queued"
				}
				if c.Result.Failure != nil {
					a.Error = c.Result.Failure.Code
					if key := c.Result.Failure.ReasonCode; publicToolReason(key) {
						a.ErrorReason = key
					}
					if a.Error == ReviewFailedCode {
						switch reason := c.Result.Failure.Reason; reason {
						case "timeout", "invalid_output", "unavailable", "cancelled", "stale", "input_budget",
							"inactive", "review_missing", "call_changed", "tool_changed", "arguments_changed",
							"policy_changed", "instruction_changed", "task_authorization_changed", "approval_model_changed",
							"target_changed", "workspace_changed":
							a.ErrorReason = reason
						}
					}
				}
				if a.Name == "ask_user" && a.State == "Pending" && questions[a.RunID] == a.ID && c.TaskID != roots[a.RunID] {
					// Keep replies and all other child tool data out of the main
					// timeline. Only the currently blocking prompt is actionable.
					var prompt struct {
						Question string   `json:"question"`
						Choices  []string `json:"choices,omitempty"`
					}
					if json.Unmarshal(c.Call.Args, &prompt) == nil && prompt.Question != "" {
						a.Args = raw(prompt)
					}
				}
				if c.TaskID == roots[a.RunID] {
					a.Truncated = c.Omitted != 0
					if len(c.Call.Args) <= budget {
						a.Args = c.Call.Args
						budget -= len(a.Args)
					} else {
						a.Truncated = true
					}
					if a.Name != "read_image" {
						if len(c.Result.Data) <= budget {
							a.Result = c.Result.Data
							budget -= len(a.Result)
						} else {
							a.Truncated = true
						}
					}
				}
				if a.Name != "exec_command" {
					continue
				}
				reply := c.Job
				if c.Omitted == 0 && json.Unmarshal(c.Result.Data, &reply) != nil {
					continue
				}
				a.ExitCode = reply.Exit
				a.setCheckpoint(reply.jobCheckpoint)
				a.setCommandError(reply.State, reply.TimedOut)
				if reply.ID == "" {
					continue
				}
				j, err := get[jobRow](r, "jobs", reply.ID)
				if err != nil && !errors.Is(err, core.ErrNotFound) {
					return err
				}
				if err == nil && j.CallID == a.ID {
					a.JobID, a.State, a.ExitCode = j.ID, j.State, j.ExitCode
					a.setCheckpoint(j.jobCheckpoint)
					a.setCommandError(j.State, j.TimedOut)
				}
			}
		}
		// A single eligible command reserves a group in case it is promoted
		// and joined by a later tool call. Only show groups with peers.
		counts := map[string]int{}
		for _, item := range out {
			if item.ParallelGroup != "" {
				counts[item.ParallelGroup]++
			}
		}
		for i := range out {
			if counts[out[i].ParallelGroup] < 2 {
				out[i].ParallelGroup = ""
			}
		}
		out = slices.DeleteFunc(out, func(a Activity) bool { return a.Kind == "" })
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// A normal get[runRow] hydrates input and output from the JSONL transcript.
// Only ownership and the main task ID are needed here. Filter by session
// before reading any events, including for runs inherited through a fork.
func activityIndex(r Reader, sid string, ids []string, taskID string, after int64) (map[string]*activityRun, error) {
	return readActivityIndex(r, sid, ids, taskID, after, false)
}

func readActivityIndex(r Reader, sid string, ids []string, taskID string, after int64, includeTools bool) (map[string]*activityRun, error) {
	index := make(map[string]*activityRun, len(ids))
	db, ok := r.(sqlReader)
	if !ok {
		for _, id := range ids {
			row, err := get[activityRun](r, "runs", id)
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if row.SessionID != sid {
				continue
			}
			row.events, err = rows[Event](r, "events:"+id)
			if err != nil {
				return nil, err
			}
			if taskID != "" {
				row.events = slices.DeleteFunc(row.events, func(ev Event) bool { return ev.TaskID != taskID || ev.Seq <= after })
			}
			index[id] = &row
		}
		return index, nil
	}
	ctx, c := db.tx.Ctx, db.tx.Client
	owned, err := db.sessionRunsByID(sid, ids).
		Select(run.FieldID, run.FieldState, run.FieldRuntimeState).All(ctx)
	if err != nil || len(owned) == 0 {
		return index, err
	}
	keys := make([]string, 0, len(owned))
	for _, row := range owned {
		var one activityRun
		if err := decodeState(row.RuntimeState, &one); err != nil {
			return nil, err
		}
		one.State = row.State
		index[row.ID] = &one
		keys = append(keys, row.ID)
	}
	query := c.Event.Query().Where(event.RunIDIn(keys...))
	if taskID != "" {
		kinds := event.KindIn("agent.message", "agent.progress", "model.reasoning", "model.step_text", "model.superseded")
		if includeTools {
			kinds = event.Or(kinds, event.KindHasPrefix("tool."))
		}
		query = query.Where(event.TaskIDEQ(taskID), event.SeqGT(after), kinds)
	} else {
		query = query.Where(event.Or(event.KindIn("model.reasoning", "model.step_text", "model.invalid_arguments", "model.superseded", "agent.started", "agent.message", "agent.progress", "agent.finished", "task.created"), event.KindHasPrefix("tool.")))
	}
	events, err := query.
		Select(event.FieldID, event.FieldSeq, event.FieldTaskID, event.FieldInstanceID, event.FieldRunID, event.FieldKind, event.FieldPayload).
		Order(event.ByRunID(), event.BySeq()).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range events {
		var ev Event
		if err := decodeState(row.Payload, &ev); err != nil {
			return nil, err
		}
		ev.ID, ev.Kind, ev.TaskID, ev.RunID = row.ID, row.Kind, stringValue(row.TaskID), row.RunID
		ev.Seq, ev.InstanceID = row.Seq, stringValue(row.InstanceID)
		one := index[row.RunID]
		one.events = append(one.events, ev)
	}
	return index, nil
}

func (a *Activity) setCheckpoint(c jobCheckpoint) {
	a.SandboxHint = c.SandboxHint != ""
	a.UntrackedService = c.UntrackedService
	a.CheckpointSkipped = max(0, c.Skipped)
	a.CheckpointDisabled = c.Disabled
	a.CheckpointFailed = c.Error == "checkpoint_failed"
}

// The receipt confirms dispatch. A separate process result determines
// whether the command succeeded, including jobs that finish after launch.
func (a *Activity) setCommandError(state string, timedOut bool) {
	if a.Error != "" {
		return
	}
	switch {
	case timedOut:
		a.Error = "command_timeout"
	case state == "Stopped" || state == "Cancelled":
		a.Error = "command_stopped"
	case state == "Failed" || a.ExitCode != nil && *a.ExitCode != 0:
		a.Error = "command_failed"
	}
}

type activityReceipt struct {
	ParallelGroup         string
	Queued                bool
	RunID, TaskID, TurnID string
	Call                  core.ToolCall
	Result                core.ToolResult
	Job                   jobReply
	Omitted               int
}

// Large tool results share a single record with their receipt. On local SQLite
// project the header in the database so multi-megabyte logs and images never
// reach the Go reader. Keep complete JSON or omit it, never expose a raw prefix
// that could bypass the host's field redaction.
func activityReceipts(r Reader, ids []string, limit int) (map[string]activityReceipt, error) {
	out := make(map[string]activityReceipt, len(ids))
	if db, ok := r.(sqlReader); ok && db.tx.Root != nil {
		var rows []struct {
			Key  string `sql:"record_key"`
			Body []byte `sql:"body"`
		}
		project := func(s *sql.Selector) string {
			data := s.C(record.FieldData)
			return sql.As(fmt.Sprintf(`CASE WHEN length(%[1]s) <= %[2]d THEN %[1]s ELSE json_object(
					'Omitted',1,'ParallelGroup',%[1]s->>'$.ParallelGroup','Queued',%[1]s->'$.Queued','RunID',%[1]s->>'$.RunID','TaskID',%[1]s->>'$.TaskID','TurnID',%[1]s->>'$.TurnID',
					'Call',json_object('Tool',%[1]s->'$.Call.Tool'),
					'Result',json_object('State',%[1]s->>'$.Result.State','Failure',json_object('Code',%[1]s->>'$.Result.Failure.Code',
						'ReasonCode',%[1]s->>'$.Result.Failure.ReasonCode')),
					'Job',CASE WHEN %[1]s->>'$.Call.Tool.Name' = 'exec_command'
						THEN json_object('job_id',%[1]s->>'$.Result.Data.job_id','exit_code',%[1]s->>'$.Result.Data.exit_code',
							'state',%[1]s->>'$.Result.Data.state','timed_out',%[1]s->'$.Result.Data.timed_out',
							'untracked_service',%[1]s->'$.Result.Data.untracked_service','checkpoint_skipped',%[1]s->>'$.Result.Data.checkpoint_skipped',
							'sandbox_hint',CASE WHEN length(%[1]s->>'$.Result.Data.sandbox_hint')>0 THEN 'yes' END,
							'checkpoint_disabled',%[1]s->'$.Result.Data.checkpoint_disabled',
							'checkpoint_error',%[1]s->>'$.Result.Data.checkpoint_error') END
				) END`, data, limit), "body")
		}
		err := db.tx.Client.Record.Query().Where(record.BucketEQ("tool_calls"), record.RecordKeyIn(ids...)).
			Select(record.FieldRecordKey).Aggregate(project).Scan(db.tx.Ctx, &rows)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			var c activityReceipt
			if err := json.Unmarshal(row.Body, &c); err != nil {
				return nil, err
			}
			out[row.Key] = c
		}
		return out, nil
	}
	for _, id := range ids {
		data, err := r.Get("tool_calls", id)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var c activityReceipt
		if err := json.Unmarshal(data, &c); err != nil {
			return nil, err
		}
		if len(data) > limit {
			if c.Call.Tool.Name == "exec_command" {
				_ = json.Unmarshal(c.Result.Data, &c.Job)
			}
			c.Omitted, c.Call.Args, c.Result.Data = 1, nil, nil
		}
		out[id] = c
	}
	return out, nil
}
