package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/bot"
	"github.com/superquail/quailharness/core"
)

func items(in []bot.Item) []object {
	out := make([]object, 0, len(in))
	for _, i := range in {
		out = append(out, object{"id": i.ID, "number": i.Number, "workspaceID": i.WorkspaceID, "sessionID": i.SessionID, "runID": i.RunID, "taskID": i.TaskID, "title": i.Title, "state": i.State, "waitReason": i.WaitReason, "owner": i.Owner, "version": i.Version})
	}
	return out
}
func all[T any](load func(app.Page) (app.PageOf[T], error)) ([]T, error) {
	var out []T
	for p := (app.Page{Limit: 200}); ; {
		page, err := load(p)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Next == "" {
			return out, nil
		}
		p.After = page.Next
	}
}
func sessions(ctx context.Context, e *app.Engine) ([]app.SessionInfo, error) {
	return all(func(p app.Page) (app.PageOf[app.SessionInfo], error) { return e.Sessions().List(ctx, "", p) })
}

// Restrict ownership checks to the explicitly acquired workspace.
type stateEngines struct{}

// Only report a fixed, user-facing category. Engine errors may contain
// provider diagnostics, paths or other details not meant for the client.
func workspaceIssue(err error) string {
	switch {
	case errors.Is(err, app.ErrToolSchemaConflict):
		return "工具版本冲突"
	case errors.Is(err, os.ErrNotExist):
		return "找不到工作区文件或目录"
	case errors.Is(err, os.ErrPermission):
		return "工作区访问权限不足"
	default:
		return "工作区加载失败"
	}
}

// Read the revision before the catalog. A concurrent change can be delivered
// twice, but cannot fall between this snapshot and the first subscription.
func (h *host) bootstrap(ctx context.Context) (object, error) {
	revision := h.revision.Load()
	ps, err := h.manager.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	ws, err := h.manager.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	models := h.models()
	projects, spaces := make([]object, 0, len(ps)), make([]object, 0, len(ws))
	for _, p := range ps {
		projects = append(projects, object{"id": p.ID, "name": p.Name, "defaultWorkspaceID": p.DefaultWorkspaceID, "version": p.Version})
	}
	for _, w := range ws {
		space := object{"id": w.ID, "name": w.Name, "root": w.Root, "host": w.Host, "projectID": w.ProjectID, "nodeID": w.NodeID, "repositoryID": w.RepositoryID, "version": w.Version}
		if w.Host != "" {
			h.sshSpace(w.ID, space)
		}
		spaces = append(spaces, space)
	}
	return object{"projects": projects, "workspaces": spaces, "revision": revision, "model": models.label(models.selected),
		"directoryPicker": h.pickDirectory != nil, "sshEnabled": h.sshEnabled(), "sshConfigurable": h.sshConfigurable(), "sshBundled": h.sshRunners != nil,
		"cloneEnabled": h.allowsWrite(), "botStreaming": true}, nil
}

// Consult only already-live engines. Recovery can make a local engine live
// without going through h.engine. In that case ask for the exact read-only
// summary, and require a verified run before reporting a state.
func (h *host) readBotRun(ctx context.Context, it bot.Item) (app.Run, error) {
	if v, ok := h.online.Load(it.WorkspaceID); ok {
		if h.manager != nil {
			if _, err := h.available(ctx, it.WorkspaceID); err != nil {
				return app.Run{}, err
			}
		}
		e, ok := v.(*app.Engine)
		if !ok || e == nil {
			return app.Run{}, core.ErrDenied
		}
		r, err := e.Runs().Status(ctx, it.RunID)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return app.Run{}, err
		}
		s, sessionErr := e.Sessions().Get(ctx, it.SessionID)
		if errors.Is(err, core.ErrNotFound) && errors.Is(sessionErr, core.ErrNotFound) {
			return app.Run{}, core.ErrNotFound
		}
		if err == nil && sessionErr == nil && s.Scope == it.ProjectID && r.SessionID == s.ID && it.TaskID == r.TaskID {
			h.trackRun(it.WorkspaceID, r)
			return r, nil
		}
	} else if h.boot != nil {
		if _, recovered := h.boot.recovered.Load(it.WorkspaceID); recovered {
			s, err := h.manager.SessionSummary(ctx, it.WorkspaceID, it.SessionID)
			if err == nil && s.Verified && s.Scope == it.ProjectID {
				return s.Run, nil
			}
		}
	}
	return app.Run{}, core.ErrUnsupported
}

func (h *host) botSnapshot(ctx context.Context, q request) (object, error) {
	snap, err := h.bot.Snapshot(ctx, app.Page{Limit: q.Limit, After: q.Before}, q.RunID)
	if err != nil {
		return nil, err
	}
	lines := make([]object, 0, 2*len(snap.Turns))
	for _, turn := range snap.Turns {
		ids := []string{}
		for _, i := range turn.Reply.Items {
			ids = append(ids, i.ID)
		}
		for _, input := range turn.Inputs() {
			lines = append(lines, object{"role": "user", "text": input, "turnID": turn.Request.Key, "itemIDs": []string{}})
		}
		if turn.Reply.Text != "" {
			lines = append(lines, object{"role": "assistant", "text": turn.Reply.Text, "itemIDs": ids, "turnID": turn.Request.Key, "reasoningSummary": turn.Reply.ReasoningSummary, "reasoningKind": turn.Reply.ReasoningKind})
		}
	}
	rows := items(snap.Items)
	for i, it := range snap.Items {
		if it.RunID != "" {
			rows[i]["verified"] = it.State != "Unverified"
		}
	}
	out := object{"botMessages": lines, "items": rows}
	if snap.Active != nil {
		out["botRun"] = snap.Active
	}
	if snap.Next != "" {
		out["next"] = snap.Next
	}
	if q.RunID != "" {
		out["completed"] = snap.Completed
	}
	return out, ctx.Err()
}

// Keep uploaded content in the model transcript. The UI only needs the same
// names and user text it rendered optimistically while the run was in flight.
func displayMessage(m core.Message) string {
	if m.Role == "user" && len(m.Parts) == 0 {
		// A text-only projection cannot reliably recover the individual
		// attachment labels. Do not expose the appended file data.
		if text, _, ok := strings.Cut(m.Text, uploadNotice); ok {
			return strings.TrimSpace(text + "\n附件")
		}
	}
	if m.Role != "user" || len(m.Parts) < 2 {
		return m.Text
	}
	delimiter := uploadDelimiter(m.Parts)
	if delimiter == len(m.Parts) {
		return m.Text
	}
	var names []string
	for _, p := range m.Parts[delimiter+1:] {
		if p.Kind != "text" {
			continue
		}
		header, _, _ := strings.Cut(strings.TrimPrefix(p.Text, "\n"), "\n")
		if !strings.HasPrefix(header, "[File ") && !strings.HasPrefix(header, "[Image ") {
			continue
		}
		_, rest, _ := strings.Cut(header, " ")
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			continue
		}
		if name, err := strconv.Unquote(quoted); err == nil && validUploadName(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return m.Text
	}
	var text strings.Builder
	for _, part := range m.Parts[:delimiter] {
		text.WriteString(part.Text)
	}
	text.WriteString(strings.TrimSuffix(m.Parts[delimiter].Text, uploadNotice))
	if text.Len() > 0 {
		text.WriteByte('\n')
	}
	return text.String() + "附件 · " + strings.Join(names, "、")
}

func messages(ctx context.Context, e *app.Engine, id string) (object, error) {
	s, err := e.Sessions().Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return displaySession(ctx, e, s, request{SessionID: id}, nil)
}

// Input identity survives the transition from an in-flight run to a committed
// transcript. Appends have no message ID. Their event sequence is immutable,
// even for identical text. Never use the request key or body as an identifier.
func timelineLineID(workspaceID, sessionID string, m core.Message, seq int64) string {
	id := m.ID
	if m.Role == "user" && m.RunID != "" {
		id = ""
	} else if id == "" {
		seq = m.Seq
	}
	identity, _ := json.Marshal([]string{workspaceID, sessionID, m.Role, m.RunID, id, strconv.FormatInt(seq, 10)})
	digest := sha256.Sum256(identity)
	return base64.RawURLEncoding.EncodeToString(digest[:16])
}

func displaySession(ctx context.Context, e *app.Engine, s *app.Session, q request, h *host) (object, error) {
	var models modelCatalog
	if h != nil {
		models = h.models()
	}
	latest := q.Before == ""
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 200 {
		return nil, core.ErrInvalid
	}
	// The head is bound to the verified page, including the session version.
	// Never combine a terminal status with an earlier transcript.
	page, err := s.DisplayTimelinePage(ctx, q.Before, limit)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, core.ErrDenied) {
		return nil, core.ErrDenied
	}
	if errors.Is(err, core.ErrCursorExpired) || !latest && (errors.Is(err, core.ErrConflict) || errors.Is(err, core.ErrInvalid) || errors.Is(err, core.ErrNotFound)) {
		return nil, core.ErrCursorExpired
	}
	out := object{"latest": latest, "state": "", "runID": "",
		"session": models.sessionRow(q.WorkspaceID, s.SessionInfo, app.Run{}, false)}
	if err != nil {
		// A missing or unverifiable transcript is not an empty conversation.
		out["loadFailed"], out["messages"] = true, []object{}
		return out, nil
	}
	if page.Previous != "" {
		out["previous"] = page.Previous
	}
	ms, positions, failures := page.Messages, page.Positions, page.Failures
	// A verified transcript alone cannot authorize controls or image access.
	historyOnly := page.HistoryOnly || s.HistoryOnly || latest && page.Snapshot == nil
	var r app.Run
	if latest && !historyOnly {
		r = page.Snapshot.Run
		if h != nil && s.Scope != q.WorkspaceID {
			if err := h.checkDispatch(ctx, q.WorkspaceID, page.Snapshot.Session, r); err != nil {
				return nil, err
			}
		}
	}
	var active string
	if activeRun(r) {
		if h != nil && !historyOnly {
			h.trackRun(q.WorkspaceID, r)
		}
		active = r.ID
	}
	activity, activityErr := transcriptActivity(ctx, s, ms, active)
	if errors.Is(activityErr, core.ErrDenied) {
		return nil, core.ErrDenied
	}
	lastReply := -1
	if page.HasLaterReply {
		lastReply = len(ms)
	} else {
		for i := len(ms) - 1; i >= 0; i-- {
			if positions[i].ModelResponded {
				lastReply = i
				break
			}
		}
	}
	var latestFailure string
	lines := make([]object, 0, len(ms)+len(failures))
	for i, m := range ms {
		if m.Role == "user" || m.Role == "assistant" {
			line := messageLine(m, historyOnly)
			line["lineID"] = timelineLineID(q.WorkspaceID, s.ID, m, positions[i].Seq)
			if pos, ok := positions[i]; ok {
				line["seq"] = pos.Seq
				if pos.RequestKey != "" {
					line["requestKey"] = pos.RequestKey
				}
			}
			lines = append(lines, line)
		}
		if result, ok := failures[m.RunID]; ok && (i+1 == len(ms) || ms[i+1].RunID != m.RunID) {
			if result.State == "Failed" && i < lastReply && modelFailureNotice(result.Reason) {
				continue // Hide only the old notice. The input and activity stay in place.
			}
			line := object{"role": "failure", "text": "", "runID": m.RunID,
				"lineID": timelineLineID(q.WorkspaceID, s.ID, core.Message{Role: "failure", RunID: m.RunID}, 0)}
			if result.State == "Unknown" {
				// An interrupted dispatch is not proof that the tool failed.
				line["text"] = "结果未知，请先核实已执行的操作。"
			} else if proposal, ok := failedToolProposal(result); ok {
				proposal["seq"] = positions[i].FailureSeq
				activity = append(activity, proposal)
			} else {
				reason := runFailureReason(result)
				line["text"] = reason
				if m.RunID == r.ID && r.State == "Failed" {
					latestFailure = reason
				}
			}
			lines = append(lines, line)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	out["messages"], out["activity"] = lines, activity
	if historyOnly || activityErr != nil {
		info := s.SessionInfo
		info.HistoryOnly = true
		out["historyOnly"] = true
		out["session"] = models.sessionRow(q.WorkspaceID, info, app.Run{}, latest)
		if latest {
			out["sessionVersion"] = s.Version
		}
		return out, nil
	}
	if !latest {
		return out, nil
	}
	snap := page.Snapshot
	out["runID"], out["taskID"], out["version"], out["state"], out["cursor"] = r.ID, r.TaskID, r.Version, r.State, r.Cursor
	out["contextUsage"], out["todoPlan"] = snap.ContextUsage, snap.TodoPlan
	out["waitReason"], out["approvalID"], out["sessionVersion"] = r.WaitReason, r.ApprovalID, snap.Session.Version
	out["childConversation"] = r.ChildConversation
	out["session"] = models.sessionRow(q.WorkspaceID, snap.Session, r, true)
	if latestFailure != "" {
		out["failureReason"] = latestFailure
	} else if _, recorded := failures[r.ID]; !recorded && r.State == "Failed" {
		result, err := e.Runs().Result(ctx, r.ID)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			out["failureReason"] = "无法读取本次运行的错误记录"
		} else if proposal, ok := failedToolProposal(result); ok {
			proposal["seq"] = r.Cursor
			out["activity"] = append(activity, proposal)
		} else {
			out["failureReason"] = runFailureReason(result)
		}
	}
	return out, nil
}
func (h *host) candidates(ctx context.Context, scopes []bot.DeleteScope) []target {
	out := []target{}
	seen := map[target]bool{}
	for _, d := range scopes {
		w, err := h.available(ctx, d.WorkspaceID)
		if err != nil || w.ProjectID != d.ProjectID {
			continue
		}
		e, err := h.engine(ctx, w.ID)
		if err != nil {
			continue
		}
		ss, err := sessions(ctx, e)
		if err != nil {
			continue
		}
		var runs map[string]app.Run
		if d.FinishedOnly {
			runs, err = e.LatestRuns(ctx)
			if err != nil {
				continue
			}
		}
		for _, s := range ss {
			t := target{w.ID, s.ID}
			if seen[t] || len(d.SessionIDs) > 0 && !slices.Contains(d.SessionIDs, s.ID) {
				continue
			}
			if s.Scope != w.ID {
				if _, err := h.activitySession(ctx, e, request{WorkspaceID: w.ID, SessionID: s.ID}); err != nil {
					continue
				}
			}
			if d.FinishedOnly {
				r := runs[s.ID]
				if !slices.Contains([]string{"Succeeded", "Failed", "Cancelled", "Partial"}, r.State) {
					continue
				}
			}
			out = append(out, t)
			seen[t] = true
		}
	}
	return out
}
