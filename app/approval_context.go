package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// Use the full constraints and tool definition before any prompt clipping.
// Only a delegation can change meaning when a role or inherited tool set
// changes. Ordinary calls check availability of the requested tool alone.
func bindAuthority(b *ApprovalBinding, t taskRow, s sessionRow, def core.ToolDef, instructionDigest string) {
	b.InstructionVersion = t.InstructionVersion
	b.InstructionDigest = instructionDigest
	b.ToolDigest = digest(raw([]any{def.Ref, def.Description, digest(def.Schema)}))
	task := []any{
		t.SessionID, s.ID, s.Scope, s.AccessMode, s.ReferenceMode,
		t.ParentID, t.InstanceID, t.Attempt, t.Controller, t.Role, t.Prompt, t.Template,
		t.Goal, t.Criteria, t.Refs, t.InheritedReview,
	}
	if b.Tool.Name == "agent_spawn" {
		task = append(task, t.ModelID, t.Tools, s.Allowed, s.Roles)
	}
	b.TaskDigest = digest(raw(task))
}

type approvalUserInputRecord = approval.UserInput

type approvalSnapshot struct {
	approval.Proposal
	authorization toolAuthorization
}

// At main-turn finalization, transfer the consumed user instructions to
// the session log before deleting the frame. seq identifies their base turn.
func rememberApprovalUserInputs(tx Transaction, sessionID string, run runRow, consumed []string, seq int64) error {
	texts := approvalAppends(run.Timeline, consumed)
	if sessionID == "" || run.UserStopped || len(texts) == 0 && run.UserTextBytes == nil {
		return nil
	}
	bucket := "user_inputs:" + sessionID
	var log []approvalUserInputRecord
	data, err := tx.Get(bucket, "log")
	if err == nil {
		if err := json.Unmarshal(data, &log); err != nil {
			return err
		}
	} else if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	// A fork may outlive its source run. Carry the typed portion with the
	// branch so its transcript never supplies attachment text as authority.
	if run.UserTextBytes != nil {
		log = append(log, approvalUserInputRecord{RunID: run.ID, Seq: seq, Text: approval.TypedText(run.Input.Text, run.UserTextBytes)})
	}
	for _, text := range texts {
		log = append(log, approvalUserInputRecord{Text: text, Seq: seq})
	}
	return put(tx, bucket, "log", log)
}

// Read metadata only for this session. A successful turn can have its
// input stored in the transcript, while an uncommitted turn still owns it.
func (r sqlReader) approvalTurns(sid string) ([]approval.Turn, error) {
	rows, err := r.tx.Client.Run.Query().Where(run.SessionIDEQ(sid)).
		Select(run.FieldID, run.FieldState, run.FieldRuntimeState).Order(run.ByStartedAt(), run.ByID()).All(r.tx.Ctx)
	if err != nil {
		return nil, err
	}
	turns := make([]approval.Turn, len(rows))
	for i, row := range rows {
		if err := decodeState(row.RuntimeState, &turns[i]); err != nil {
			return nil, err
		}
		turns[i].ID, turns[i].SessionID, turns[i].State = row.ID, sid, row.State
	}
	return turns, nil
}

func approvalTurns(r Reader, sid string) ([]approval.Turn, error) {
	if scoped, ok := r.(interface {
		approvalTurns(string) ([]approval.Turn, error)
	}); ok {
		return scoped.approvalTurns(sid)
	}
	var turns []approval.Turn
	err := visitRows(r, "runs", func(_ string, v approval.Turn) error {
		if v.SessionID == sid {
			turns = append(turns, v)
		}
		return nil
	})
	slices.SortFunc(turns, func(a, b approval.Turn) int {
		if n := a.Started.Compare(b.Started); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return turns, err
}

func sessionAuthorization(r Reader, sid, current string, seq int64) (approval.TaskAuthorization, error) {
	log, err := get[[]approval.UserInput](r, "user_inputs:"+sid, "log")
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return approval.TaskAuthorization{}, err
	}
	turns, err := approvalTurns(r, sid)
	if err != nil {
		return approval.TaskAuthorization{}, err
	}
	messages, err := get[[]core.Message](r, "messages", sid)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return approval.TaskAuthorization{}, err
	}
	return approval.SessionInputs(current, seq, messages, turns, log, func(task string) ([]string, error) {
		frame, err := get[struct{ UserInputs []string }](r, "frames", task)
		if errors.Is(err, core.ErrNotFound) {
			return nil, nil
		}
		return frame.UserInputs, err
	})
}

// approvalSnapshotFrom builds the immutable evidence for one call from a
// reader snapshot. It only takes the fixed policy, workspace/mode/scope, the
// task goal and role, real user inputs, tool-call metadata (never tool output),
// the current tool definition and the complete arguments. Missing optional
// evidence is marked unavailable instead of being invented.
func (e *Engine) approvalSnapshotFrom(r Reader, t taskRow, call core.ToolCall, def core.ToolDef, hostModel ReviewerSelection, bindingOnly bool) (approvalSnapshot, error) {
	auth, err := e.toolAuthorization(r, t)
	if err != nil {
		return approvalSnapshot{}, err
	}
	mode := auth.mode
	args := slices.Clone(call.Args)
	if len(args) == 0 {
		args = raw(struct{}{})
	}
	// Hash the same JSON representation that the store writes for RawMessage.
	// Whitespace and escaped shell operators may change on a storage round trip.
	snap := approvalSnapshot{authorization: auth, Proposal: approval.Proposal{
		ApprovalBinding: ApprovalBinding{
			TaskID: t.ID, RunID: t.RunID, Scope: t.Scope, Mode: mode, Root: t.root(e.cfg.Root),
			Workspace: t.Workspace, Tool: call.Tool, ArgsDigest: digest(raw(args)),
			PolicyID: auth.policyID, PolicyRevision: auth.policyRevision, PolicyVersion: approval.PolicyVersion,
		},
		TaskVersion: t.Version}}
	ev := approval.Evidence{
		PolicyVersion: approval.PolicyVersion, Root: t.root(e.cfg.Root), Workspace: t.Workspace,
		Scope: t.Scope, Mode: mode, Args: args,
		Task:    approval.EvidenceTask{Goal: t.Goal, Criteria: slices.Clone(t.Criteria), Role: t.Role},
		Users:   approval.EvidenceUsers{Available: true, Items: []approval.EvidenceUser{}},
		History: approval.EvidenceHistory{Available: true, Items: []approval.EvidenceCall{}},
	}

	var session sessionRow
	var haveSession bool
	if t.SessionID != "" {
		current, sessionErr := get[sessionRow](r, "sessions", t.SessionID)
		switch {
		case sessionErr == nil:
			session, haveSession = current, true
			snap.SessionVersion = current.Version
		case errors.Is(sessionErr, core.ErrNotFound):
			approval.Note(&ev.Unavailable, "session")
		default:
			return approvalSnapshot{}, sessionErr
		}
	}
	if err := e.bindReviewer(r, session, hostModel, &snap.ApprovalBinding); err != nil {
		return approvalSnapshot{}, err
	}
	if def.Ref.Name == "exec_command" {
		var input struct{ Shell string }
		if err := json.Unmarshal(args, &input); err != nil {
			return approvalSnapshot{}, err
		}
		switch input.Shell {
		case "git-bash", "wsl", "pwsh", "powershell":
			def = core.CommandToolForShell(def, input.Shell)
		default:
			def = core.CommandToolForShell(def, "")
		}
	}
	if def.Ref.Name == "agent_spawn" && haveSession {
		// The evidence must show the same definition available() puts in the
		// model request: the session's role enum and role When descriptions.
		// With no roles there is no enum or When text; keep the static
		// definition rather than inventing a role list.
		def, err = e.spawnDefinition(def, mode)
		if err != nil {
			return approvalSnapshot{}, err
		}
		effective, offered, expandErr := effectiveAgentSpawnDefinition(def, session)
		if expandErr != nil {
			return approvalSnapshot{}, expandErr
		}
		if offered {
			def = effective
		}
	}

	frame, frameErr := get[executionFrame](r, "frames", t.ID)
	switch {
	case frameErr == nil && bindingOnly:
		// Tool history informs the reviewer but cannot grant authority.
	case frameErr == nil:
		ev.History = approval.History(frame.Messages, call, e.approvalReadTarget)
		ev.Progress = approval.VerifiedProgress(frame.Messages, frame.HistoryLen, t.RunID, call)
		if ev.History.Omitted > 0 {
			approval.Note(&ev.Truncated, "history")
		}
	case errors.Is(frameErr, core.ErrNotFound):
		ev.History.Available = false
		ev.History.Items = nil
		approval.Note(&ev.Unavailable, "tool_history")
	default:
		return approvalSnapshot{}, frameErr
	}

	var authorization approval.TaskAuthorization
	if t.SessionID != "" {
		authorization, err = sessionAuthorization(r, t.SessionID, t.RunID, session.Seq)
		if err != nil {
			return approvalSnapshot{}, err
		}
	}
	run, runErr := get[runRow](r, "runs", t.RunID)
	switch {
	case runErr == nil:
		if !run.UserStopped && run.Input.Role == "user" && run.Input.Text != "" {
			input := approval.TypedText(run.Input.Text, run.UserTextBytes)
			if ev.Task.Goal == run.Input.Text {
				ev.Task.Goal = input
			}
			authorization.Active = append(authorization.Active, input)
		}
	case errors.Is(runErr, core.ErrNotFound):
		ev.Users.Available = false
		approval.Note(&ev.Unavailable, "run_input")
	default:
		return approvalSnapshot{}, runErr
	}
	// Inbox inputs without timeline entries are local to the addressed
	// task. Never treat model messages or child reports as user instructions.
	consumed := slices.Clone(frame.UserInputs)
	for _, m := range t.Inbox {
		if text, ok := approval.InboxText(m); ok {
			consumed = append(consumed, text)
		}
	}
	if !run.UserStopped {
		authorization.Active = append(authorization.Active, approvalAppends(run.Timeline, consumed)...)
	}
	var instructionDigest string
	ev.Users, instructionDigest = authorization.Project()
	if !bindingOnly && t.InstanceID == "" {
		ev.PreviousProgress = authorization.ResumedProgress()
	}
	ev.Users.Available = runErr == nil
	if ev.Users.Omitted > 0 {
		approval.Note(&ev.Truncated, "users")
	}
	ev.Revision = t.InstructionVersion
	bindAuthority(&snap.ApprovalBinding, t, session, def, instructionDigest)
	switch call.Tool.Name {
	case "job_output", "job_input", "job_stop":
		ev.Job, snap.JobGeneration, err = e.approvalJob(r, t, call)
		if err != nil {
			return approvalSnapshot{}, err
		}
		if ev.Job == nil {
			approval.Note(&ev.Unavailable, "job")
		}
	}
	if bindingOnly {
		return snap, nil
	}
	if op := approval.Classify(call.Tool.Name, call.Args); op.Category != approval.Unknown || call.Tool.Name == "exec_command" {
		ev.Operation = &op
	}
	snap.Prompt, err = approval.Build(ev, def)
	return snap, err
}

// Only a built-in local workspace read can contribute a path hint. Never
// expose external file grants, custom tool arguments or remote paths.
func (e *Engine) approvalReadTarget(part core.Part) string {
	if _, ok := e.cfg.Runner.(*local.Runner); !ok || e.handlers[part.Tool] != nil {
		return ""
	}
	call := core.ToolCall{Tool: part.Tool, Args: []byte(part.Text)}
	if !core.AutomaticRead(call) {
		return ""
	}
	var in struct{ Path string }
	if json.Unmarshal(call.Args, &in) != nil {
		return ""
	}
	return historicalPath(in.Path)
}

// Only expose metadata of a launch the caller could already inspect.
// Never forward a previous command line, output, or process reference.
func (e *Engine) approvalJob(r Reader, t taskRow, call core.ToolCall) (*approval.EvidenceJob, string, error) {
	var req jobRequest
	if decode(call.Args, &req) != nil || req.ID == "" {
		return nil, "", nil
	}
	j, err := get[jobRow](r, "jobs", req.ID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil || j.ID != req.ID {
		return nil, "", err
	}
	if visible, err := e.mayUseJob(r, t, j); err != nil || !visible {
		return nil, "", err
	}
	launch, err := get[callRow](r, "tool_calls", j.CallID)
	if err != nil {
		return nil, "", err
	}
	return &approval.EvidenceJob{
		SameTask: launch.TaskID == t.ID && launch.RunID == t.RunID, Reviewed: j.Reviewed && launch.ReviewID != "",
		Interactive: j.TTY, Remote: j.Remote, State: j.State, ExitCode: j.ExitCode,
		LaunchCategory: approval.Category(launch.Call.Tool.Name, launch.Call.Args),
	}, jobGeneration(j), nil
}

func (e *Engine) approvalSnapshotNow(ctx context.Context, t taskRow, call core.ToolCall, def core.ToolDef) (approvalSnapshot, error) {
	return e.snapshotForReview(ctx, t, call, def, false)
}

func (e *Engine) snapshotForReview(ctx context.Context, t taskRow, call core.ToolCall, def core.ToolDef, bindingOnly bool) (approvalSnapshot, error) {
	var snap approvalSnapshot
	hostModel := e.approvalHostModel()
	err := e.store.View(ctx, func(r Reader) error {
		current, err := get[taskRow](r, "tasks", t.ID)
		if err != nil {
			return err
		}
		snap, err = e.approvalSnapshotFrom(r, current, call, def, hostModel, bindingOnly)
		return err
	})
	return snap, err
}

func approvalAppends(items []timelineAppend, consumed []string) []string {
	inputs := make([]approval.Append, len(items))
	for i, item := range items {
		inputs[i] = approval.Append{Text: item.Text, UserTextBytes: item.UserTextBytes}
	}
	return approval.Appends(inputs, consumed)
}

// A restriction can only narrow the deterministic paths. On a continuation
// consult the whole user-only history, including corrections omitted from the
// model's bounded view. A stopped turn never supplies an active instruction.
func (e *Engine) restrictedReview(ctx context.Context, t taskRow, match func(string) bool) (bool, error) {
	var restricted bool
	err := e.store.View(ctx, func(r Reader) error {
		run, err := get[runRow](r, "runs", t.RunID)
		if err != nil {
			return err
		}
		input := approval.TypedText(run.Input.Text, run.UserTextBytes)
		restricted = run.UserStopped || match(input) || t.Goal != run.Input.Text && match(t.Goal) || slices.ContainsFunc(t.Criteria, match) || slices.ContainsFunc(approvalAppends(run.Timeline, nil), match)
		if restricted {
			return nil
		}
		for _, m := range t.Inbox {
			if text, ok := approval.InboxText(m); ok && match(text) {
				restricted = true
				return nil
			}
		}
		if t.InstructionVersion > 0 {
			f, err := get[struct{ UserInputs []string }](r, "frames", t.ID)
			if err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
			if slices.ContainsFunc(approvalAppends(run.Timeline, f.UserInputs), match) {
				restricted = true
				return nil
			}
		}
		if t.SessionID == "" || !approval.Continues(input) {
			return nil
		}
		session, err := get[sessionRow](r, "sessions", t.SessionID)
		if err != nil {
			return err
		}
		auth, err := sessionAuthorization(r, t.SessionID, t.RunID, session.Seq)
		if err != nil {
			return err
		}
		restricted = slices.ContainsFunc(auth.Prior, func(in approval.UserInput) bool { return match(in.Text) })
		return nil
	})
	return restricted, err
}

// Evidence reads must pass the same local automatic-read restrictions as a
// normal read. No remote runner, unregistered tool, custom handler or host
// confirmation can be reached recursively by the reviewer.
func (e *Engine) approvalSources(ctx context.Context, t taskRow, call core.ToolCall, mode core.AccessMode) approval.Sources {
	op := approval.Classify(call.Tool.Name, call.Args)
	if len(op.Probes) == 0 {
		return approval.Sources{}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	restricted, err := e.restrictedReview(ctx, t, approval.ReadNeedsReview)
	return approval.Collect(ctx, op, func(ctx context.Context, path string) (approval.Page, error) {
		if restricted || err != nil {
			return approval.Page{}, core.ErrDenied
		}
		return e.readApprovalFile(ctx, t, mode, path)
	})
}

func (e *Engine) approvalReadContext(ctx context.Context, t taskRow, mode core.AccessMode, tool, path string) (*local.Runner, core.ToolContext, error) {
	runner, ok := e.cfg.Runner.(*local.Runner)
	def, known := core.BuiltinTool(tool)
	if !ok || !known || !hasRef(t.Tools, def.Ref) || e.handlers[def.Ref] != nil || e.needsLoad(def.Ref) && !hasRef(t.Loaded, def.Ref) {
		return nil, core.ToolContext{}, core.ErrDenied
	}
	file := core.ToolCall{Tool: def.Ref, Args: raw(map[string]string{"path": path})}
	if !core.AutomaticRead(file) {
		return nil, core.ToolContext{}, core.ErrDenied
	}
	tc := t.toolContext(e.cfg.Root, mode, file, "")
	d, err := t.authorize(ctx, tc, runner, e.cfg.Policy)
	if err != nil || d.Verdict != core.VerdictReview {
		return nil, core.ToolContext{}, core.ErrDenied
	}
	tc.AutomaticRead = true
	return runner, tc, nil
}

func (e *Engine) readApprovalFile(ctx context.Context, t taskRow, mode core.AccessMode, path string) (approval.Page, error) {
	runner, tc, err := e.approvalReadContext(ctx, t, mode, "read_file", path)
	if err != nil {
		return approval.Page{}, err
	}
	data, err := runner.Run(ctx, tc)
	if err != nil {
		return approval.Page{}, err
	}
	var page approval.Page
	if err := json.Unmarshal(data, &page); err != nil {
		return approval.Page{}, err
	}
	return page, nil
}
