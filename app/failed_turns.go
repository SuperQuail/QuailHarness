package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/core"
)

// The accepted input survives an unfinished turn even when there is no final
// assistant message. Its position is immediately before the next committed
// run, or at the end. Keep this projection out of message revisions, fork
// points and compaction digests.
type failedTurn struct {
	before, taskID, reason string
	state                  string
	input                  core.Message
	followups              []string
}

func (e *Engine) failedTurns(ctx context.Context, sid string) ([]failedTurn, error) {
	return e.uncommittedTurns(ctx, sid, nil, false)
}

// Stopped and unknown turns supply only user-authored input and verified tool
// statuses. Never replay commands, raw outputs or provider diagnostics.
func (e *Engine) modelUncommittedTurns(ctx context.Context, sid string) ([]failedTurn, error) {
	return e.uncommittedTurns(ctx, sid, nil, true)
}

// uncommittedTurns reads run overlays. Model and DisplayConversation callers
// (display == nil) keep strict run-record decoding. DisplayTimeline (display !=
// nil) tolerates an individual unreadable overlay row rather than hiding the
// verified transcript.
func (e *Engine) uncommittedTurns(ctx context.Context, sid string, display *timelineSnapshot, model bool) ([]failedTurn, error) {
	var failed []failedTurn
	err := e.store.View(ctx, func(r Reader) error {
		var err error
		failed, err = readTurns(ctx, r, sid, display, model, nil)
		return err
	})
	return failed, err
}

type turnEntry struct {
	Run
	Started        time.Time
	Key            string
	Timeline       []timelineAppend
	Input          core.Message
	UserTextBytes  *int
	FailedInputs   []string
	UserStopped    bool
	ModelResponded bool
	Result         struct{ Reason string }
}

// A window supplies its own verified committed rows in the caller's snapshot.
type turnWindow struct {
	busy string
	ids  []string
}

func readTurns(ctx context.Context, r Reader, sid string, display *timelineSnapshot, model bool, window *turnWindow) ([]failedTurn, error) {
	var failed []failedTurn
	err := func() error {
		var busy string
		if window != nil {
			busy = window.busy
		} else if display != nil {
			session, err := sessionView(r, sid)
			if err != nil {
				return err
			}
			busy = session.Busy
			if session.InternalHistory {
				// Read both sides of a successful commit from the same snapshot.
				display.messages, err = get[[]core.Message](r, "messages", sid)
				if err != nil && !errors.Is(err, core.ErrNotFound) {
					return err
				}
			} else {
				display.external = true
			}
		}
		var pending int
		visit := func(id, state string, data turnEntry) {
			input := data.Input
			if input.Role != "user" || input.RunID != id {
				return // manual compaction or an unrelated record
			}
			if display != nil {
				display.runs[id] = timelineRun{
					RequestKey: workbenchKey(data.Key), Appends: data.Timeline, State: state, Cursor: data.Cursor,
					ModelResponded: data.ModelResponded,
				}
				if len(data.Timeline) > 0 {
					data.FailedInputs = nil // already represented by the ordered appends
				}
			}
			switch state {
			case "Failed", "Unknown":
				// Unknown contributes to DisplayTimeline and the safe model
				// overlay, never DisplayHistory.
				if state == "Failed" || display != nil || model {
					failed = append(failed, failedTurn{state: state, input: input, taskID: data.TaskID, followups: data.FailedInputs, reason: data.Result.Reason})
				}
			case "Cancelled":
				if display != nil {
					failed = append(failed, failedTurn{state: state, input: input})
				} else if model && data.UserStopped && !data.ChildConversation {
					// The timeline contains accepted appends in order, including
					// ones not yet consumed when the worker stopped. Exclude
					// inbox notifications, attachments and the cancellation reason.
					input.Text = approval.TypedText(input.Text, data.UserTextBytes)
					turn := failedTurn{state: state, input: input, taskID: data.TaskID}
					for _, item := range data.Timeline {
						text := approval.TypedText(item.Text, item.UserTextBytes)
						if text == "" {
							text = "[Previous attachment omitted]"
						}
						turn.followups = append(turn.followups, text)
					}
					failed = append(failed, turn)
				}
			default:
				if display != nil && id == busy && !terminal(state) {
					failed = append(failed, failedTurn{state: state, input: input})
				}
			case "Succeeded", "Partial":
				for ; pending < len(failed); pending++ {
					failed[pending].before = id
				}
			}
		}
		if db, ok := r.(sqlReader); ok {
			// Most sessions have no failures. Avoid decoding the run log on
			// every model or DisplayHistory read.
			q := db.tx.Client.Run.Query().Where(run.SessionIDEQ(sid))
			fields := []string{run.FieldID, run.FieldState, run.FieldRuntimeState}
			if display == nil {
				states := []string{"Failed"}
				if model {
					states = append(states, "Unknown", "Cancelled")
				}
				if anyFailed, err := q.Clone().Where(run.StateIn(states...)).Exist(ctx); err != nil || !anyFailed {
					return err
				}
				q.Where(run.StateIn(append(slices.Clone(states), "Succeeded", "Partial")...))
			} else {
				fields = append(fields, run.FieldRequestKey)
			}
			if window != nil {
				if len(window.ids) == 0 {
					return nil
				}
				// Very long uncommitted runs can exceed SQLite's variable limit.
				if len(window.ids) <= 30000 {
					q = db.sessionRunsByID(sid, window.ids)
				}
			}
			// Successful runs store references. Do not hydrate their JSONL bodies.
			rows, err := q.Select(fields...).Order(run.ByStartedAt(), run.ByID()).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				var data turnEntry
				if err := decodeState(row.RuntimeState, &data); err != nil {
					if display == nil {
						return err // model and DisplayConversation paths stay strict
					}
					// One unreadable display overlay must not hide verified
					// transcript messages. Keep its column anchor so earlier
					// uncommitted inputs do not move to the end of the chat.
					if row.State == "Succeeded" || row.State == "Partial" {
						for ; pending < len(failed); pending++ {
							failed[pending].before = row.ID
						}
					}
					continue
				}
				data.Key = stringValue(row.RequestKey)
				visit(row.ID, row.State, data)
			}
			return nil
		}
		rawRows, err := r.List("runs")
		if err != nil {
			return err
		}
		var entries []turnEntry
		for _, rawRow := range rawRows {
			var v turnEntry
			if err := json.Unmarshal(rawRow, &v); err != nil {
				if display == nil {
					return err // model and DisplayConversation paths stay strict
				}
				continue
			}
			if v.SessionID == sid {
				entries = append(entries, v)
			}
		}
		slices.SortFunc(entries, func(a, b turnEntry) int {
			if c := a.Started.Compare(b.Started); c != 0 {
				return c
			}
			return strings.Compare(a.ID, b.ID)
		})
		for _, v := range entries {
			visit(v.ID, v.State, v)
		}
		return nil
	}()
	return failed, err
}

// A non-empty anchor that is no longer visible (for example, folded into a
// summary) must never cause an old failure to move to the end of the chat.
func interleaveFailedTurns(messages []core.Message, failed []failedTurn, progress map[string]string) []core.Message {
	if len(failed) == 0 {
		return messages
	}
	at := make(map[string][]failedTurn)
	for _, f := range failed {
		at[f.before] = append(at[f.before], f)
	}
	out := make([]core.Message, 0, len(messages)+len(failed))
	insert := func(before string) {
		for _, f := range at[before] {
			out = append(out, f.input)
			for _, text := range f.followups {
				out = append(out, core.Message{Role: "user", RunID: f.input.RunID, Text: text})
			}
			if progress != nil {
				var text string
				switch f.state {
				case "Cancelled":
					text = "[User stopped this run. No grants. Verify effects. Do not replay actions." + progress[f.input.RunID] + "]"
				case "Unknown":
					// Unknown external effects must never be presented as facts.
					text = "[Run outcome unknown. Verify effects before proceeding. Do not repeat actions." + progress[f.input.RunID] + "]"
				default:
					note := "[Run failed." + progress[f.input.RunID]
					if before == "" && f.input.RunID == failed[len(failed)-1].input.RunID {
						note += " No grants. Verify work. Follow the current request. Do not repeat denied actions."
					}
					text = note + "]"
				}
				out = append(out, core.Message{Role: "assistant", Text: text})
			}
		}
		delete(at, before)
	}
	for _, m := range messages {
		if m.Role == "user" && m.RunID != "" {
			insert(m.RunID)
		}
		out = append(out, m)
	}
	insert("")
	return out
}

// The display keeps complete inputs. Only the uninterrupted suffix of unfinished
// user turns can contribute progress. A summary or fork cannot reopen it.
func (e *Engine) withFailureHistory(ctx context.Context, sid string, view []core.Message) ([]core.Message, error) {
	failed, err := e.modelUncommittedTurns(ctx, sid)
	if err != nil || len(failed) == 0 {
		return view, err
	}
	committed := make(map[string]bool, len(view))
	for _, m := range view {
		if m.Role == "user" && m.RunID != "" {
			committed[m.RunID] = true
		}
	}
	failed = slices.DeleteFunc(failed, func(f failedTurn) bool { return committed[f.input.RunID] })
	if len(failed) == 0 {
		return view, nil
	}
	first := len(failed)
	for first > 0 && failed[first-1].before == "" {
		first--
	}
	s := &Session{e: e, SessionInfo: SessionInfo{ID: sid}}
	progress, err := s.failureProgress(ctx, failed[first:])
	if err != nil {
		return nil, err
	}
	limit := min(16384, core.ContextLimit(e.cfg.Model, e.cfg.ContextWindow)/4)
	return interleaveFailedTurns(view, boundedFailures(failed, first, progress, limit), progress), nil
}

// Reserve a share for the original request, the latest failure and turns with
// evidence before spending the remaining budget on intervening user inputs.
func boundedFailures(failed []failedTurn, first int, progress map[string]string, remaining int) []failedTurn {
	priority := func(i int) bool {
		return i == first || i == len(failed)-1 || progress[failed[i].input.RunID] != ""
	}
	var reserved int
	for i := range failed {
		if priority(i) {
			reserved++
		}
	}
	keep := make([]bool, len(failed))
	for _, important := range []bool{true, false} {
		for i := len(failed) - 1; i >= 0 && remaining >= 128; i-- {
			if keep[i] || priority(i) != important {
				continue
			}
			f := &failed[i]
			budget := remaining
			if important {
				budget = min(remaining, max(128, remaining/reserved))
				reserved--
			} else if i > first && len(f.followups) == 0 && f.input.Text == failed[i+1].input.Text {
				// Collapse repeated no-progress prompts in the model view only.
				continue
			}
			keep[i] = true
			// Never re-upload an attachment implicitly. Charge the complete
			// marker and evidence to the same budget as the input.
			f.input.Parts = nil
			if f.input.Text == "" {
				f.input.Text = "[Previous attachment omitted]"
			}
			id := f.input.RunID
			room := budget - 96
			// Reserve space for both the original request and its latest
			// correction before adding progress. Never truncate a path into
			// a different, plausible filename.
			var lastCost int
			if n := len(f.followups); n != 0 {
				lastCost = len(f.followups[n-1]) + 4
			}
			minText := min(room, min(32, len(f.input.Text))+min(32, lastCost))
			for len(progress[id]) > room-minText {
				cut := strings.LastIndex(progress[id], ", ")
				progress[id] = progress[id][:max(0, cut)]
			}
			room -= len(progress[id])
			f.input.Text, _ = approval.Clip(f.input.Text, room-min(room/2, lastCost))
			room -= len(f.input.Text)
			// Select a suffix from newest to oldest, then deliver it in order.
			start := len(f.followups)
			for start > 0 && room > 4 {
				start--
				f.followups[start], _ = approval.Clip(f.followups[start], room-4)
				room -= len(f.followups[start]) + 4
			}
			f.followups = f.followups[start:]
			remaining -= budget - room
		}
	}
	out := failed[:0]
	for i, f := range failed {
		if keep[i] {
			out = append(out, f)
		}
	}
	return out
}

// Only a small subset of workspace filenames is suitable for a historical
// hint. Never render arbitrary paths, commands, patches or returned data.
var progressPath = regexp.MustCompile(`^[\pL\pN_][\pL\pN_.-]*(/[\pL\pN_][\pL\pN_.-]*)*$`)
var privatePath = regexp.MustCompile(`(?i)secret|passw(or)?d|credential|token|private|api[_-]?key|id_rsa|id_ed25519|\.(pem|key|pfx|p12)$|[a-z0-9]{32,}`)

func historicalPath(p string) string {
	if len(p) > 160 || !ValidFileHint(p) {
		return ""
	}
	p = path.Clean(strings.ReplaceAll(p, `\`, "/"))
	if !progressPath.MatchString(p) || privatePath.MatchString(p) {
		return ""
	}
	return p
}

func failedWritePaths(a Activity) ([]string, bool) {
	switch a.Name {
	case "write_file", "edit_file", "edit_notebook", "delete_path", "move_path", "apply_patch":
	default:
		return nil, false
	}
	var in struct {
		Path, From, To string
		Baselines      map[string]json.RawMessage
	}
	if json.Unmarshal(a.Args, &in) != nil {
		return nil, true // the activity detail budget may omit large arguments
	}
	paths := []string{in.Path}
	switch a.Name {
	case "move_path":
		paths = []string{in.From, in.To}
	case "apply_patch":
		paths = slices.Sorted(maps.Keys(in.Baselines))
	}
	var safe []string
	for _, p := range paths {
		if hint := historicalPath(p); hint != "" {
			safe = append(safe, hint)
		}
	}
	if a.Name == "move_path" {
		if len(safe) != 2 {
			return nil, true
		}
		return []string{safe[0] + " -> " + safe[1]}, true
	}
	return safe, true
}

const maxFailureSteps = 12

// Use the root task's confirmed actions, never model proposals, arbitrary
// summaries, command output, provider diagnostics or child task activity.
func failureSteps(f failedTurn, activity []Activity, names map[string]bool) (steps []string, worked, wrote bool) {
	var uncertain, writes, work, other []string
	add := func(group *[]string, text string) {
		if len(*group) < maxFailureSteps && !slices.Contains(*group, text) {
			*group = append(*group, text)
		}
	}
	for _, a := range slices.Backward(activity) {
		if a.Kind != "tool" || a.RunID != f.input.RunID || a.TaskID != f.taskID || f.taskID == "" || !names[a.Name] {
			continue
		}
		if a.State == "Unknown" {
			// The effect is still unresolved. Never infer it succeeded or
			// recreate the original command from an interrupted batch.
			add(&uncertain, a.Name+"=Unknown")
			continue
		}
		if a.Name == "exec_command" && jobFinished(a.State) {
			switch a.Error {
			case "command_timeout", "command_stopped", "command_failed":
				detail := a.Error
				if a.ExitCode != nil {
					detail += " exit_code=" + strconv.FormatInt(*a.ExitCode, 10)
				}
				add(&other, "exec_command=Failed ("+detail+")")
				continue
			}
		}
		switch a.State {
		case "Denied", "Failed", "Cancelled", "Stopped":
			step := a.Name + "=" + a.State
			if publicToolReason(a.ErrorReason) {
				step += " (" + a.ErrorReason + ")"
			} else if _, ok := toolFailures[a.Error]; ok {
				step += " (" + a.Error + ")"
			}
			add(&other, step)
			continue
		case "Succeeded", "Exited":
			if a.Error != "" || a.State == "Exited" && a.Name != "exec_command" {
				continue
			}
			if a.Name == "exec_command" {
				// A settled dispatch alone does not prove the command succeeded.
				if a.ExitCode == nil {
					continue
				}
				if *a.ExitCode != 0 {
					add(&other, "exec_command=Failed")
					continue
				}
			}
		default:
			continue
		}
		step := a.Name + "=Succeeded"
		paths, write := failedWritePaths(a)
		if !write {
			add(&work, step)
		} else if len(paths) == 0 || f.state == "Unknown" {
			add(&writes, step)
		} else {
			for _, p := range paths {
				add(&writes, step+" "+p)
			}
		}
	}
	return slices.Concat(uncertain, writes, work, other), len(work)+len(writes) > 0, len(writes) > 0
}

// Read verified activity in small batches, newest first. Stop once we have
// the most recent write, retaining any newer work and latest failed attempt.
func (s *Session) failureProgress(ctx context.Context, failed []failedTurn) (map[string]string, error) {
	progress := map[string]string{}
	if len(failed) == 0 {
		return progress, nil
	}
	names := make(map[string]bool, len(s.e.defs))
	for ref := range s.e.defs {
		if core.ValidToolName(ref.Name) && !privatePath.MatchString(ref.Name) {
			names[ref.Name] = true
		}
	}
	selected := map[string][]string{}
	var haveWork bool
scan:
	for end := len(failed); end > 0; {
		start := max(0, end-16)
		var ids []string
		for _, f := range failed[start:end] {
			ids = append(ids, f.input.RunID)
		}
		activity, err := s.sessionActivity(ctx, ids, true)
		if err != nil {
			return nil, err
		}
		// Root receipts preserve the requested run order.
		for _, f := range slices.Backward(failed[start:end]) {
			id := f.input.RunID
			pos := len(activity)
			for pos > 0 && activity[pos-1].RunID == id {
				pos--
			}
			steps, worked, wrote := failureSteps(f, activity[pos:], names)
			activity = activity[:pos]
			if len(steps) > 0 && (wrote || worked && !haveWork || len(selected) == 0) {
				selected[id] = steps
				haveWork = haveWork || worked
			}
			if wrote {
				break scan
			}
		}
		end = start
	}
	// Share the original twelve slots, reserving one for each newer turn.
	remaining := maxFailureSteps
	for _, f := range failed {
		id := f.input.RunID
		if steps := selected[id]; len(steps) > 0 {
			delete(selected, id)
			n := min(len(steps), remaining-len(selected))
			progress[id] = " " + strings.Join(steps[:n], ", ") + "."
			remaining -= n
		}
	}
	return progress, nil
}
