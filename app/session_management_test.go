package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

// blockedRun leaves a session with a run that waits for the test model, so the
// session is genuinely occupied until the test answers.
func blockedRun(t *testing.T, ctx context.Context, e *Engine, calls agentTestModel, title string) (*Session, Run, agentTestCall) {
	t.Helper()
	s := mustCreate(t, e, SessionConfig{Title: title})
	run, err := s.Send(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	return s, run, calls.next(t, ctx, false)
}

// storeDigest fingerprints the whole in-memory store, so a test can prove a call
// wrote nothing at all.
func storeDigest(t *testing.T, e *Engine) string {
	t.Helper()
	st, ok := e.store.(*recordStore)
	if !ok || st.memory == nil {
		t.Fatal("expected an in-memory store")
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	buckets := make([]string, 0, len(st.memory))
	for bucket := range st.memory {
		buckets = append(buckets, bucket)
	}
	sort.Strings(buckets)
	var b strings.Builder
	for _, bucket := range buckets {
		keys := make([]string, 0, len(st.memory[bucket]))
		for key := range st.memory[bucket] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(&b, "%s\x00%s\x00%s\n", bucket, key, st.memory[bucket][key])
		}
	}
	return digest([]byte(b.String()))
}

// currentVersion reads the control version a delete must expect.
func currentVersion(t *testing.T, ctx context.Context, e *Engine, id string) int64 {
	t.Helper()
	s, err := e.Sessions().Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return s.Version
}

// previewItems indexes a preview by session ID.
func previewItems(t *testing.T, p DeletePreview) map[string]DeleteItem {
	t.Helper()
	if p.Token == "" {
		t.Fatal("preview without a token")
	}
	out := make(map[string]DeleteItem, len(p.Items))
	for _, item := range p.Items {
		out[item.ID] = item
	}
	return out
}

// previewReason reports the eligibility reason a preview gives one session.
func previewReason(t *testing.T, ctx context.Context, e *Engine, id string) string {
	t.Helper()
	preview, err := e.PreviewDelete(ctx, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Items) != 1 || preview.Items[0].ID != id {
		t.Fatalf("unexpected preview items: %+v", preview.Items)
	}
	if preview.Items[0].Eligible != (preview.Items[0].Reason == "") {
		t.Fatalf("eligibility and reason disagree: %+v", preview.Items[0])
	}
	return preview.Items[0].Reason
}

// setRunState rewrites one finished run's state, which is how a test reproduces
// a cancel-pending or unverified run without racing a live worker.
func setRunState(t *testing.T, ctx context.Context, e *Engine, runID, state, reason string) {
	t.Helper()
	if err := e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", runID)
		if err != nil {
			return err
		}
		r.State, r.WaitReason = state, reason
		return put(tx, "runs", runID, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewDeleteKeepsFixedScopeAndEmptySessions(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate)})
	idle := mustCreate(t, e, SessionConfig{Title: "空闲会话"})
	other := mustCreate(t, e, SessionConfig{Title: "另一个"})
	busy, run, call := blockedRun(t, ctx, e, calls, "运行中")

	preview, err := e.PreviewDelete(ctx, []string{idle.ID, busy.ID, other.ID, "gone-session", idle.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Items) != 4 {
		t.Fatalf("duplicate IDs must collapse: %+v", preview.Items)
	}
	items := previewItems(t, preview)
	if got := items[idle.ID]; !got.Eligible || got.Reason != "" || got.Title != "空闲会话" || got.Version != idle.Version {
		t.Fatalf("empty session: %+v", got)
	}
	if got := items[busy.ID]; got.Eligible || got.Reason != "running" || got.Title != "运行中" {
		t.Fatalf("running session: %+v", got)
	}
	if got := items["gone-session"]; got.Eligible || got.Reason != "missing" {
		t.Fatalf("unknown session: %+v", got)
	}
	if got := items[other.ID]; !got.Eligible || got.Title != "另一个" {
		t.Fatalf("second idle session: %+v", got)
	}

	// ActiveRun answers "is this still running" for a host or the Bot.
	if got, err := e.ActiveRun(ctx, busy.ID); err != nil || got.ID != run.ID || got.State != "Running" || got.SessionID != busy.ID {
		t.Fatalf("active run: %+v %v", got, err)
	}
	if got, err := e.ActiveRun(ctx, idle.ID); !errors.Is(err, core.ErrNotFound) || got.ID != "" {
		t.Fatalf("idle session has no active run: %+v %v", got, err)
	}
	if got, err := e.ActiveRun(ctx, "gone-session"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing session: %+v %v", got, err)
	}

	// Confirming a subset removes only those sessions.
	result, err := e.ConfirmDelete(ctx, preview.Token, []string{other.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deleted) != 1 || result.Deleted[0] != other.ID || len(result.Skipped) != 0 {
		t.Fatalf("subset: %+v", result)
	}
	if _, err := e.Sessions().Get(ctx, other.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("selected session survived: %v", err)
	}
	if _, err := e.Sessions().Get(ctx, idle.ID); err != nil {
		t.Fatalf("unselected session removed: %v", err)
	}

	// Replaying the same confirmation returns the original receipt and writes
	// nothing, so a retry never deletes twice.
	digestBefore := storeDigest(t, e)
	replay, err := e.ConfirmDelete(ctx, preview.Token, []string{other.ID})
	if err != nil || len(replay.Deleted) != 1 || replay.Deleted[0] != other.ID || len(replay.Skipped) != 0 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("replay wrote to the store")
	}

	// One confirmation fixes the ticked set: the same set replays, a different
	// one is refused unwritten, so a second submission cannot grow into the
	// sessions the user left unticked.
	digestBefore = storeDigest(t, e)
	if _, err := e.ConfirmDelete(ctx, preview.Token, []string{other.ID, idle.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("widened resubmission: %v", err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("denied resubmission wrote to the store")
	}
	// The remaining previewed items are still deletable, they just need their
	// own confirmation.
	restPreview, err := e.PreviewDelete(ctx, []string{idle.ID, busy.ID, "gone-session"})
	if err != nil {
		t.Fatal(err)
	}
	rest, err := e.ConfirmDelete(ctx, restPreview.Token, []string{idle.ID, busy.ID, "gone-session"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rest.Deleted) != 1 || rest.Deleted[0] != idle.ID {
		t.Fatalf("remaining items: %+v", rest)
	}
	if rest.Skipped[busy.ID] != "running" || rest.Skipped["gone-session"] != "missing" {
		t.Fatalf("skipped reasons: %+v", rest.Skipped)
	}
	if _, err := e.Sessions().Get(ctx, busy.ID); err != nil {
		t.Fatalf("running session removed: %v", err)
	}
	call.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
}

func TestConfirmDeleteSkipsStaleItemsAndDeniesWidening(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	changed := mustCreate(t, e, SessionConfig{Title: "会被更新"})
	removed := mustCreate(t, e, SessionConfig{Title: "会被别处删除"})
	fresh := mustCreate(t, e, SessionConfig{Title: "空闲"})
	outside := mustCreate(t, e, SessionConfig{Title: "未选中"})
	born := mustCreate(t, e, SessionConfig{ID: "recycled", Title: "重建前"})

	preview, err := e.PreviewDelete(ctx, []string{changed.ID, removed.ID, fresh.ID, born.ID})
	if err != nil {
		t.Fatal(err)
	}
	// A stale page cannot widen the batch beyond the fixed preview.
	digestBefore := storeDigest(t, e)
	if _, err := e.ConfirmDelete(ctx, preview.Token, []string{outside.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("widened selection: %v", err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("denied confirmation wrote to the store")
	}
	if _, err := e.ConfirmDelete(ctx, "no-such-token", []string{fresh.ID}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}

	// An empty selection is a cancel and writes nothing.
	digestBefore = storeDigest(t, e)
	result, err := e.ConfirmDelete(ctx, preview.Token, nil)
	if err != nil || len(result.Deleted) != 0 || len(result.Skipped) != 0 {
		t.Fatalf("cancel: %+v %v", result, err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("cancel wrote to the store")
	}

	// Between preview and confirmation one session is edited, one is removed by
	// another client and one is deleted and recreated under the same ID.
	if _, err := e.Sessions().Delete(ctx, removed.ID, Expect(removed.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err := changed.SetApprovalModel(ctx, "", Expect(changed.Version)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Sessions().Delete(ctx, born.ID, Expect(born.Version)); err != nil {
		t.Fatal(err)
	}
	reborn := mustCreate(t, e, SessionConfig{ID: born.ID, Title: "重建后"})

	result, err = e.ConfirmDelete(ctx, preview.Token, []string{changed.ID, removed.ID, born.ID, fresh.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Deleted) != 1 || result.Deleted[0] != fresh.ID {
		t.Fatalf("stale item deleted: %+v", result)
	}
	if result.Skipped[changed.ID] != "changed" || result.Skipped[removed.ID] != "missing" || result.Skipped[born.ID] != "recreated" {
		t.Fatalf("skip reasons: %+v", result.Skipped)
	}
	// A session recreated with the same ID survives, and the skipped ones stay.
	if got, err := e.Sessions().Get(ctx, reborn.ID); err != nil || got.Title != "重建后" {
		t.Fatalf("recreated session: %+v %v", got, err)
	}
	for _, id := range []string{changed.ID, outside.ID} {
		if _, err := e.Sessions().Get(ctx, id); err != nil {
			t.Fatalf("session %s removed: %v", id, err)
		}
	}
	// Replaying the confirmed set keeps the recorded outcomes, while a narrowed
	// selection is a different decision and is refused unwritten.
	digestBefore = storeDigest(t, e)
	if _, err := e.ConfirmDelete(ctx, preview.Token, []string{changed.ID, born.ID, fresh.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("narrowed resubmission: %v", err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("denied resubmission wrote to the store")
	}
	again, err := e.ConfirmDelete(ctx, preview.Token, []string{changed.ID, removed.ID, born.ID, fresh.ID})
	if err != nil || len(again.Deleted) != 1 || again.Deleted[0] != fresh.ID || again.Skipped[changed.ID] != "changed" {
		t.Fatalf("replay after skips: %+v %v", again, err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("replay after skips wrote to the store")
	}
}

func TestSessionWorkBlocksDeletionUntilEveryPieceFinished(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate)})
	s, run, call := blockedRun(t, ctx, e, calls, "忙碌")

	// A session with an active run is refused by the preview, the batch API and
	// the single-session API alike.
	if reason := previewReason(t, ctx, e, s.ID); reason != "running" {
		t.Fatalf("running session: %q", reason)
	}
	preview, err := e.PreviewDelete(ctx, []string{s.ID})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.ConfirmDelete(ctx, preview.Token, []string{s.ID}); err != nil || len(result.Deleted) != 0 || result.Skipped[s.ID] != "running" {
		t.Fatalf("confirm of a running session: %+v %v", result, err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(currentVersion(t, ctx, e, s.ID))); !errors.Is(err, core.ErrBusy) {
		t.Fatalf("single delete of a running session: %v", err)
	}
	call.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}

	// An unconfirmed stop, a decision the user still owes and an
	// unverified outcome each keep the session, and the single-session API
	// applies the same rule.
	for _, tc := range []struct{ state, reason, want string }{
		{"CancelRequested", "", "cancel-unconfirmed"},
		{"Committing", "", "running"},
		{"Unknown", "", "unknown-outcome"},
		{"Running", "approval", "pending-approval"},
		{"Running", "input", "pending-input"},
	} {
		setRunState(t, ctx, e, run.ID, tc.state, tc.reason)
		if reason := previewReason(t, ctx, e, s.ID); reason != tc.want {
			t.Fatalf("state %s/%s: %q, want %q", tc.state, tc.reason, reason, tc.want)
		}
		if _, err := e.Sessions().Delete(ctx, s.ID, Expect(currentVersion(t, ctx, e, s.ID))); !errors.Is(err, core.ErrBusy) {
			t.Fatalf("single delete in state %s/%s: %v", tc.state, tc.reason, err)
		}
	}
	setRunState(t, ctx, e, run.ID, "Succeeded", "")
	if reason := previewReason(t, ctx, e, s.ID); reason != "" {
		t.Fatalf("finished run still blocks: %q", reason)
	}

	// A finished run with a still running background job keeps its session.
	jobs, jobRun, jobCall := blockedRun(t, ctx, e, calls, "后台作业")
	jobCall.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, jobRun.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	setJob := func(state string) {
		if err := e.update(ctx, func(tx Transaction) error {
			c := callRow{TaskID: jobRun.TaskID, RunID: jobRun.ID}
			c.Result.CallID, c.Result.State = "call-1", "Succeeded"
			if err := put(tx, "tool_calls", c.Result.CallID, c); err != nil {
				return err
			}
			return put(tx, "jobs", "job-1", jobRow{ID: "job-1", CallID: "call-1", NodeID: "local", State: state})
		}); err != nil {
			t.Fatal(err)
		}
	}
	setJob("Running")
	if reason := previewReason(t, ctx, e, jobs.ID); reason != "background-job" {
		t.Fatalf("background job: %q", reason)
	}
	if _, err := e.Sessions().Delete(ctx, jobs.ID, Expect(currentVersion(t, ctx, e, jobs.ID))); !errors.Is(err, core.ErrBusy) {
		t.Fatalf("single delete with a running job: %v", err)
	}
	// An unverified job outcome blocks as well, while a finished one does not.
	setJob("Unknown")
	if reason := previewReason(t, ctx, e, jobs.ID); reason != "background-job" {
		t.Fatalf("unknown job: %q", reason)
	}
	setJob("Exited")
	if reason := previewReason(t, ctx, e, jobs.ID); reason != "" {
		t.Fatalf("finished job still blocks: %q", reason)
	}
	if _, err := e.Sessions().Delete(ctx, jobs.ID, Expect(currentVersion(t, ctx, e, jobs.ID))); err != nil {
		t.Fatalf("single delete with a finished job: %v", err)
	}

	// A session with no work left is finally removable through a confirmation.
	preview, err = e.PreviewDelete(ctx, []string{s.ID})
	if err != nil || !preview.Items[0].Eligible {
		t.Fatalf("idle session preview: %+v %v", preview, err)
	}
	result, err := e.ConfirmDelete(ctx, preview.Token, []string{s.ID})
	if err != nil || len(result.Deleted) != 1 || result.Deleted[0] != s.ID {
		t.Fatalf("idle session confirm: %+v %v", result, err)
	}
}

func TestSessionWorkBlocksPendingDecisionAndActiveChild(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Title: "等待决定"})
	done, err := s.Chat(ctx, "hello")
	if err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	run, err := e.Runs().Status(ctx, done.RunID)
	if err != nil {
		t.Fatal(err)
	}
	// A pending approval and an active subtask both keep the session even when
	// the finished run row no longer reports itself as running.
	if err := e.update(ctx, func(tx Transaction) error {
		ap := approvalRow{Approval: Approval{ID: "ap-1", TaskID: run.TaskID}, RunID: run.ID, State: "Pending"}
		if err := put(tx, "approvals", "ap-1", ap); err != nil {
			return err
		}
		return put(tx, "instances", "child-1", childRow{Child: Child{ID: "child-1", TaskID: "child-task", State: "Running"}, ParentID: run.TaskID, RunID: run.ID})
	}); err != nil {
		t.Fatal(err)
	}
	if reason := previewReason(t, ctx, e, s.ID); reason != "pending-approval" {
		t.Fatalf("pending approval: %q", reason)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(currentVersion(t, ctx, e, s.ID))); !errors.Is(err, core.ErrBusy) {
		t.Fatalf("single delete with a pending approval: %v", err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		return tx.Delete("approvals", "ap-1")
	}); err != nil {
		t.Fatal(err)
	}
	if reason := previewReason(t, ctx, e, s.ID); reason != "active-child" {
		t.Fatalf("active child: %q", reason)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(currentVersion(t, ctx, e, s.ID))); !errors.Is(err, core.ErrBusy) {
		t.Fatalf("single delete with an active child: %v", err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		return put(tx, "instances", "child-1", childRow{Child: Child{ID: "child-1", TaskID: "child-task", State: "Succeeded"}, ParentID: run.TaskID, RunID: run.ID})
	}); err != nil {
		t.Fatal(err)
	}
	if reason := previewReason(t, ctx, e, s.ID); reason != "" {
		t.Fatalf("finished subtask still blocks: %q", reason)
	}
}

func TestPreviewDeleteKeepsForkAndSharedArtifacts(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	parent := mustCreate(t, e, SessionConfig{Title: "父会话"})
	done, err := parent.Chat(ctx, "first")
	if err != nil || done.State != "Succeeded" {
		t.Fatal(done, err)
	}
	run, err := e.Runs().Status(ctx, done.RunID)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := e.Publish(ctx, run.TaskID, "shared.txt", []byte("shared"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := parent.Messages(ctx, Page{})
	if err != nil || len(history.Items) == 0 {
		t.Fatal(history, err)
	}
	// Attach the shared artifact to the parent transcript, so the fork below
	// inherits a reference to the same bytes.
	if err := e.update(ctx, func(tx Transaction) error {
		msgs, err := get[[]core.Message](tx, "messages", parent.ID)
		if err != nil {
			return err
		}
		msgs[0].Parts = append(msgs[0].Parts, core.Part{Kind: "image", Ref: artifact.Ref})
		return put(tx, "messages", parent.ID, msgs)
	}); err != nil {
		t.Fatal(err)
	}
	branch, err := parent.Fork(ctx, history.Items[0].ForkPoint, Key("branch"))
	if err != nil {
		t.Fatal(err)
	}
	preview, err := e.PreviewDelete(ctx, []string{parent.ID, branch.ID})
	if err != nil || !preview.Items[0].Eligible || !preview.Items[1].Eligible {
		t.Fatalf("fork preview: %+v %v", preview, err)
	}
	result, err := e.ConfirmDelete(ctx, preview.Token, []string{parent.ID})
	if err != nil || len(result.Deleted) != 1 || result.Deleted[0] != parent.ID {
		t.Fatalf("parent delete: %+v %v", result, err)
	}
	if _, err := e.Sessions().Get(ctx, parent.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("parent survived: %v", err)
	}
	if _, err := e.Sessions().Get(ctx, branch.ID); err != nil {
		t.Fatalf("fork removed with its parent: %v", err)
	}
	if got, err := branch.Messages(ctx, Page{}); err != nil || len(got.Items) == 0 {
		t.Fatalf("fork history: %+v %v", got, err)
	}
	if data, err := e.Artifacts().Read(ctx, artifact.Ref); err != nil || string(data) != "shared" {
		t.Fatalf("shared bytes removed with the parent: %q %v", data, err)
	}
	// The confirmation above covered the parent only, so the fork needs its own
	// decision instead of the old token.
	if _, err := e.ConfirmDelete(ctx, preview.Token, []string{branch.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("fork deleted with the parent's confirmation: %v", err)
	}
	if _, err := e.Sessions().Get(ctx, branch.ID); err != nil {
		t.Fatalf("fork removed by a different selection: %v", err)
	}
	forkPreview, err := e.PreviewDelete(ctx, []string{branch.ID})
	if err != nil || len(forkPreview.Items) != 1 || !forkPreview.Items[0].Eligible {
		t.Fatalf("fork preview: %+v %v", forkPreview, err)
	}
	// Removing the last authorized transcript finally drops the bytes.
	result, err = e.ConfirmDelete(ctx, forkPreview.Token, []string{branch.ID})
	if err != nil || len(result.Deleted) != 1 || result.Deleted[0] != branch.ID {
		t.Fatalf("fork delete: %+v %v", result, err)
	}
	if _, err := e.Artifacts().Read(ctx, artifact.Ref); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unreferenced bytes retained: %v", err)
	}
}

func TestConfirmDeleteSurvivesReopenForAnotherProcess(t *testing.T) {
	ctx := integrationContext(t)
	dir := t.TempDir()
	cfg := Config{DataDir: dir, ModelID: "mock/demo"}
	e := mustOpen(t, cfg)
	first := mustCreate(t, e, SessionConfig{Title: "1"})
	second := mustCreate(t, e, SessionConfig{Title: "2"})
	preview, err := e.PreviewDelete(ctx, []string{first.ID, second.ID})
	if err != nil || len(preview.Items) != 2 {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	// A different process sharing the data directory can confirm the same batch.
	e = mustOpen(t, cfg)
	result, err := e.ConfirmDelete(ctx, preview.Token, []string{first.ID})
	if err != nil || len(result.Deleted) != 1 || result.Deleted[0] != first.ID {
		t.Fatalf("reopened confirm: %+v %v", result, err)
	}
	if _, err := e.Sessions().Get(ctx, second.ID); err != nil {
		t.Fatalf("unselected session removed: %v", err)
	}
	// The replay is durable as well, and never deletes a session created later
	// under a removed ID.
	reborn := mustCreate(t, e, SessionConfig{ID: first.ID, Title: "重建"})
	again, err := e.ConfirmDelete(ctx, preview.Token, []string{first.ID})
	if err != nil || len(again.Deleted) != 1 || again.Deleted[0] != first.ID {
		t.Fatalf("durable replay: %+v %v", again, err)
	}
	if _, err := e.Sessions().Get(ctx, reborn.ID); err != nil {
		t.Fatalf("replay removed a recreated session: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	if _, err := e.Sessions().Get(ctx, reborn.ID); err != nil {
		t.Fatalf("recreated session lost: %v", err)
	}
	if _, err := e.Sessions().Get(ctx, second.ID); err != nil {
		t.Fatalf("remaining session lost: %v", err)
	}
}

func TestLatestRunsReportsActiveElseMostRecentRun(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate)})
	never := mustCreate(t, e, SessionConfig{Title: "从未运行"})
	finished := mustCreate(t, e, SessionConfig{Title: "已结束"})
	run, err := finished.Send(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, false).answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, run.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	busy, active, call := blockedRun(t, ctx, e, calls, "进行中")

	latest, err := e.LatestRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := latest[never.ID]; ok {
		t.Fatalf("session without a run reported: %+v", latest[never.ID])
	}
	if got := latest[finished.ID]; got.ID != run.ID || got.State != "Succeeded" || got.SessionID != finished.ID {
		t.Fatalf("finished session: %+v", got)
	}
	if got := latest[busy.ID]; got.ID != active.ID || got.State != "Running" {
		t.Fatalf("active session: %+v", got)
	}
	// The active run agrees with ActiveRun for every session in the map.
	for id, want := range latest {
		got, err := e.ActiveRun(ctx, id)
		if want.State == "Succeeded" {
			if !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("finished session reported as active: %+v %v", got, err)
			}
			continue
		}
		if err != nil || got.ID != want.ID {
			t.Fatalf("active run for %s: %+v %v", id, got, err)
		}
	}
	// A later finished run replaces the older one, while an active run still wins.
	call.answer <- core.Reply{Text: "done"}
	if res, err := e.Runs().Wait(ctx, active.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	second, err := finished.Send(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	calls.next(t, ctx, false).answer <- core.Reply{Text: "again"}
	if res, err := e.Runs().Wait(ctx, second.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	latest, err = e.LatestRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := latest[finished.ID]; got.ID != second.ID {
		t.Fatalf("newest finished run: %+v", got)
	}
	if got := latest[busy.ID]; got.ID != active.ID {
		t.Fatalf("older finished run: %+v", got)
	}
}

func TestPreviewDeleteRejectsInvalidSelectionAndKeepsScope(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	if _, err := e.PreviewDelete(ctx, []string{""}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty ID: %v", err)
	}
	if _, err := e.ConfirmDelete(ctx, "", nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("empty token: %v", err)
	}
	if _, err := e.ConfirmDelete(ctx, "token", []string{" "}); !errors.Is(err, core.ErrInvalid) {
		t.Fatalf("blank ID: %v", err)
	}
	// An empty selection previews and confirms without touching anything.
	preview, err := e.PreviewDelete(ctx, nil)
	if err != nil || preview.Token == "" || len(preview.Items) != 0 {
		t.Fatalf("empty preview: %+v %v", preview, err)
	}
	digestBefore := storeDigest(t, e)
	result, err := e.ConfirmDelete(ctx, preview.Token, nil)
	if err != nil || len(result.Deleted) != 0 || len(result.Skipped) != 0 {
		t.Fatalf("empty confirm: %+v %v", result, err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("empty confirm wrote to the store")
	}
	// A batch from one preview cannot confirm a session chosen elsewhere, even
	// when that session is idle.
	first := mustCreate(t, e, SessionConfig{Title: "1"})
	second := mustCreate(t, e, SessionConfig{Title: "2"})
	preview, err = e.PreviewDelete(ctx, []string{first.ID})
	if err != nil {
		t.Fatal(err)
	}
	digestBefore = storeDigest(t, e)
	if _, err := e.ConfirmDelete(ctx, preview.Token, []string{first.ID, second.ID}); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("foreign session accepted: %v", err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("denied confirmation wrote to the store")
	}
	for _, id := range []string{first.ID, second.ID} {
		if _, err := e.Sessions().Get(ctx, id); err != nil {
			t.Fatalf("denied confirmation removed %s: %v", id, err)
		}
	}
}

// expirePreview backdates a stored batch past its TTL, which is how a test
// reproduces a confirmation sent from a window left open overnight.
func expirePreview(t *testing.T, ctx context.Context, e *Engine, token string) {
	t.Helper()
	if err := e.update(ctx, func(tx Transaction) error {
		row, err := get[deletePreviewRow](tx, previewBucket, token)
		if err != nil {
			return err
		}
		row.Created = now().Add(-deletePreviewTTL - time.Hour)
		return put(tx, previewBucket, token, row)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmDeleteRejectsExpiredPreview(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	stale := mustCreate(t, e, SessionConfig{Title: "过期"})
	fresh := mustCreate(t, e, SessionConfig{Title: "有效"})
	preview, err := e.PreviewDelete(ctx, []string{stale.ID})
	if err != nil || preview.Token == "" {
		t.Fatalf("preview: %+v %v", preview, err)
	}

	// A batch nobody confirmed is refused once it expired, without waiting for
	// the next preview to clean it up, and nothing is deleted or written.
	expirePreview(t, ctx, e, preview.Token)
	digestBefore := storeDigest(t, e)
	if _, err := e.ConfirmDelete(ctx, preview.Token, []string{stale.ID}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("expired confirmation: %v", err)
	}
	if _, err := e.ConfirmDelete(ctx, preview.Token, nil); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("expired cancel: %v", err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("expired confirmation wrote to the store")
	}
	if _, err := e.Sessions().Get(ctx, stale.ID); err != nil {
		t.Fatalf("expired confirmation removed the session: %v", err)
	}

	// A batch that was already confirmed keeps its receipt: the replay returns
	// the original result and never deletes twice.
	usable, err := e.PreviewDelete(ctx, []string{fresh.ID})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.ConfirmDelete(ctx, usable.Token, []string{fresh.ID}); err != nil || len(result.Deleted) != 1 || result.Deleted[0] != fresh.ID {
		t.Fatalf("fresh confirmation: %+v %v", result, err)
	}
	expirePreview(t, ctx, e, usable.Token)
	digestBefore = storeDigest(t, e)
	replay, err := e.ConfirmDelete(ctx, usable.Token, []string{fresh.ID})
	if err != nil || len(replay.Deleted) != 1 || replay.Deleted[0] != fresh.ID || len(replay.Skipped) != 0 {
		t.Fatalf("replay of an expired receipt: %+v %v", replay, err)
	}
	if digestBefore != storeDigest(t, e) {
		t.Fatal("replay of an expired receipt wrote to the store")
	}

	// The next preview still sweeps expired batches out of the store.
	next, err := e.PreviewDelete(ctx, []string{stale.ID})
	if err != nil || len(next.Items) != 1 || next.Items[0].Reason != "" {
		t.Fatalf("next preview: %+v %v", next, err)
	}
	if err := e.store.View(ctx, func(r Reader) error {
		for _, token := range []string{preview.Token, usable.Token} {
			if _, err := get[deletePreviewRow](r, previewBucket, token); !errors.Is(err, core.ErrNotFound) {
				return fmt.Errorf("expired preview %s retained: %v", token, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConfirmDeleteSelectionCannotWidenAcrossProcesses(t *testing.T) {
	ctx := integrationContext(t)
	dir := t.TempDir()
	cfg := Config{DataDir: dir, ModelID: "mock/demo"}
	e := mustOpen(t, cfg)
	first := mustCreate(t, e, SessionConfig{Title: "1"})
	second := mustCreate(t, e, SessionConfig{Title: "2"})
	third := mustCreate(t, e, SessionConfig{Title: "3"})
	preview, err := e.PreviewDelete(ctx, []string{first.ID, second.ID, third.ID})
	if err != nil || len(preview.Items) != 3 {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	// One process confirms two of the three ticked sessions.
	e = mustOpen(t, cfg)
	result, err := e.ConfirmDelete(ctx, preview.Token, []string{first.ID, second.ID})
	if err != nil || len(result.Deleted) != 2 || len(result.Skipped) != 0 {
		t.Fatalf("confirmed subset: %+v %v", result, err)
	}
	if _, err := e.Sessions().Get(ctx, third.ID); err != nil {
		t.Fatalf("unticked session removed: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	// Another process cannot reuse the token for the session the user left
	// unticked, and cannot narrow the recorded set either.
	e = mustOpen(t, cfg)
	for _, ids := range [][]string{{first.ID, second.ID, third.ID}, {third.ID}, {first.ID}} {
		if _, err := e.ConfirmDelete(ctx, preview.Token, ids); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("selection %v after confirmation: %v", ids, err)
		}
	}
	if _, err := e.Sessions().Get(ctx, third.ID); err != nil {
		t.Fatalf("denied confirmation removed the unticked session: %v", err)
	}

	// Replaying the confirmed set in another order returns the durable receipt
	// and deletes nothing more.
	again, err := e.ConfirmDelete(ctx, preview.Token, []string{second.ID, first.ID})
	if err != nil || len(again.Deleted) != 2 || len(again.Skipped) != 0 {
		t.Fatalf("replay: %+v %v", again, err)
	}
	if again.Deleted[0] != first.ID || again.Deleted[1] != second.ID {
		t.Fatalf("replay order: %+v", again.Deleted)
	}
	// A session created later under a removed ID is never taken by the replay.
	reborn := mustCreate(t, e, SessionConfig{ID: first.ID, Title: "重建"})
	if replay, err := e.ConfirmDelete(ctx, preview.Token, []string{first.ID, second.ID}); err != nil || len(replay.Deleted) != 2 {
		t.Fatalf("replay with a recreated ID: %+v %v", replay, err)
	}
	if got, err := e.Sessions().Get(ctx, reborn.ID); err != nil || got.Title != "重建" {
		t.Fatalf("replay removed a recreated session: %+v %v", got, err)
	}
}
