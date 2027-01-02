package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func localReviewTask(t *testing.T, root string, model *approvalScriptModel) (*Engine, string, string) {
	t.Helper()
	fastApprovalReview(t)
	var trusted []string
	for _, tool := range []string{"node", "git", "go"} {
		if bin, err := exec.LookPath(tool); err == nil {
			trusted = append(trusted, filepath.Dir(bin))
		}
	}
	r, err := local.New(local.Config{Root: root, TrustedPath: trusted})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	cfg := Config{Root: root, Runner: r, ModelID: "main", Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{}, nil }), Models: ModelMap{"approval-model": model}, Mode: core.AutoApprove,
		Toolset: toolset.Of(toolset.Commands, toolset.Jobs, toolset.Files)}
	e := mustOpen(t, cfg)
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	var refs []core.ToolRef
	for _, n := range cfg.Toolset.Names() {
		refs = append(refs, approvalToolRef(t, n))
	}
	run, id := approvalReviewRun(t, e, s, core.AutoApprove, "Update the tests and verify the change.", nil, refs...)
	return e, run, id
}

func TestLocalApprovalRules(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows command rules")
	}
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, "readme.txt"), []byte("ordinary file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "public"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "public", "info.txt"), []byte("ordinary"), 0600); err != nil {
		t.Fatal(err)
	}
	model := &approvalScriptModel{}
	e, run, task := localReviewTask(t, root, model)
	ctx := t.Context()
	for _, args := range []map[string]any{
		{"shell": "powershell", "command": "Get-Location"},
		{"shell": "powershell", "command": "Get-ChildItem -LiteralPath public"},
		{"shell": "powershell", "command": "Get-Content -LiteralPath readme.txt"},
		{"argv": []string{"git", "status", "--short"}},
		{"shell": "powershell", "command": "git diff --stat"},
		{"argv": []string{"go", "version"}},
	} {
		call := resourceCall("exec_command", args)
		checkToolVerdict(t, e, task, call, "allow")
		result, err := e.Tools().Call(ctx, task, call)
		if err != nil || result.State != "Succeeded" || !strings.Contains(string(result.Data), `"exit_code":0`) {
			t.Fatalf("%v: %+v %s %v", args, result, result.Data, err)
		}
	}
	if model.count() != 0 {
		t.Fatal("unexpected reviewer calls", model.count())
	}
	rows, err := e.ApprovalReviews(ctx, run, Page{})
	if err != nil || len(rows.Items) != 6 {
		t.Fatal(rows, err)
	}
	for _, rv := range rows.Items {
		if rv.Source != "rule" || rv.Attempts != 0 || rv.ConsumedAt == nil || rv.Risk != "low" {
			t.Fatal(rv)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "public", ".env"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"shell": "powershell", "command": "Get-ChildItem -LiteralPath public"},
		{"shell": "powershell", "command": "Get-ChildItem -Recurse"},
		{"shell": "powershell", "command": "Get-Date; Get-Location"},
		{"shell": "powershell", "command": "Get-Content .env"},
		{"shell": "powershell", "command": "Get-Item ../readme.txt"},
		{"shell": "powershell", "command": "Test-Path ./missing.txt"},
		{"shell": "powershell", "command": "git status | Out-File status.txt"},
		{"argv": []string{"git", "diff", "--output=patch"}},
		{"argv": []string{"git", "status"}, "background": true},
		{"argv": []string{"git", "status", "--short"}, "cwd": "other"},
		{"argv": []string{"node", "tests.cjs"}},
	} {
		checkToolVerdict(t, e, task, resourceCall("exec_command", args), core.VerdictReview)
	}
	e.cfg.Policy = core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask"}, nil
	})
	call := resourceCall("exec_command", map[string]any{"shell": "powershell", "command": "Get-Date"})
	got, err := e.Tools().Call(ctx, task, call)
	if err != nil || got.State != "Pending" || model.count() != 0 {
		t.Fatal(got, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: got.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	got, err = e.Tools().Result(ctx, got.CallID)
	if err != nil || got.State != "Succeeded" || model.count() != 0 {
		t.Fatal(got, err)
	}
}

func TestLocalApprovalJobOutput(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows commands")
	}
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("Run check.")}}
	e, run, task := localReviewTask(t, t.TempDir(), model)
	start := resourceCall("exec_command", map[string]any{"argv": []string{"cmd.exe", "/d", "/c", "echo", "reviewed"}, "background": true})
	result, err := e.Tools().Call(ctx, task, start)
	var reply jobReply
	if err != nil || result.State != "Succeeded" || json.Unmarshal(result.Data, &reply) != nil || reply.ID == "" {
		t.Fatal(result, err)
	}
	out := resourceCall("job_output", map[string]any{"job_id": reply.ID, "wait_ms": 5000})
	checkToolVerdict(t, e, task, out, "allow")
	got, err := e.Tools().Call(ctx, task, out)
	if err != nil || got.State != "Succeeded" || model.count() != 1 {
		t.Fatal(got, err, model.count())
	}
	reviews, err := e.ApprovalReviews(ctx, run, Page{})
	if err != nil || len(reviews.Items) != 2 || reviews.Items[1].Source != "rule" {
		t.Fatal(reviews, err)
	}
	if err = e.update(ctx, func(tx Transaction) error {
		row, err := get[taskRow](tx, "tasks", task)
		if err != nil {
			return err
		}
		row.InstructionVersion++
		return put(tx, "tasks", task, row)
	}); err != nil {
		t.Fatal(err)
	}
	checkToolVerdict(t, e, task, out, core.VerdictReview)
	trow, err := read[taskRow](ctx, e, "tasks", task)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := core.BuiltinTool("job_output")
	snap, err := e.approvalSnapshotNow(ctx, trow, out, def)
	var ev approval.Evidence
	if err != nil || json.Unmarshal(snap.Evidence, &ev) != nil || ev.Job == nil || !ev.Job.SameTask || !ev.Job.Reviewed || ev.Job.Interactive || ev.Job.Remote || snap.JobGeneration == "" || strings.Contains(string(snap.Evidence), "cmd.exe") {
		t.Fatalf("unexpected prior launch metadata %+v %v", ev.Job, err)
	}

}

func TestLocalApprovalInspectsAndRemembers(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node.js not installed")
	}
	ctx := t.Context()
	root := t.TempDir()
	file := filepath.Join(root, "check.cjs")
	write := func(extra string) {
		t.Helper()
		if err := os.WriteFile(file, []byte("// "+strings.Repeat("x", 1700)+"\nconsole.log('test entry')\n"+extra), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("")
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		approvalEach(func(int) (core.Reply, error) {
			return core.Reply{Text: `{"decision":"inspect","risk":"low","reason":"Verify the entry.","evidenceId":"E1"}`}, nil
		}),
		approvalAsk("medium", "Confirm the test run."), approvalAllow("Same verified script."),
	}}
	e, run, task := localReviewTask(t, root, model)
	cmd := resourceCall("exec_command", map[string]any{"argv": []string{"node", "check.cjs"}})
	pending, err := e.Tools().Call(ctx, task, cmd)
	if err != nil || pending.State != "Pending" || model.count() != 2 {
		t.Fatalf("expected pending, got %+v %v count=%d", pending, err, model.count())
	}
	if strings.Contains(model.request(0).Messages[0].Text, "test entry") || !strings.Contains(model.request(1).Messages[0].Text, "test entry") {
		t.Fatal("expected evidence expansion")
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: pending.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	first, err := e.Tools().Result(ctx, pending.CallID)
	if err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	second, err := e.Tools().Call(ctx, task, cmd)
	if err != nil || second.State != "Succeeded" || model.count() != 3 {
		t.Fatal(second, err)
	}
	var ev approval.Evidence
	if err = json.Unmarshal([]byte(model.request(2).Messages[0].Text), &ev); err != nil || ev.Previous == nil || !ev.Previous.HumanConfirmed {
		t.Fatal(ev.Previous, err)
	}
	write("// new version")
	approvalReviewAfterRecord = func() { write("// changed before launch") }
	changed, err := e.Tools().Call(ctx, task, cmd)
	if err != nil || changed.State != "Denied" || changed.Failure == nil || changed.Failure.Reason != "target_changed" {
		t.Fatal(changed, err)
	}
	if strings.Contains(model.request(3).Messages[0].Text, `"previous":`) {
		t.Fatal("changed source inherited approval")
	}
	if _, err := e.cfg.Runner.(*local.Runner).Reconcile(ctx, changed.ActionID); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("stale command dispatched", err)
	}
	audit, err := e.ApprovalReviews(ctx, run, Page{})
	if err != nil || len(audit.Items) != 3 || audit.Items[0].Inspections != 1 || audit.Items[0].EvidenceDigest != digest([]byte(model.request(1).Messages[0].Text)) || audit.Items[2].ConsumedAt != nil {
		t.Fatal(audit, err)
	}
	if strings.Contains(string(raw(audit)), "test entry") {
		t.Fatal("source in audit")
	}
}

func TestApprovalEvidenceHonorsReadRestrictions(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "check.js"), []byte("private contents"), 0600); err != nil {
		t.Fatal(err)
	}
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAsk("medium", "Missing source.")}}
	e, _, task := localReviewTask(t, root, model)
	e.cfg.Policy = core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name == "read_file" {
			return core.Decision{Verdict: "deny"}, nil
		}
		return core.Decision{Verdict: "allow"}, nil
	})
	result, err := e.Tools().Call(t.Context(), task, resourceCall("exec_command", map[string]any{"argv": []string{"node", "check.js"}}))
	if err != nil || result.State != "Pending" || strings.Contains(model.request(0).Messages[0].Text, "private contents") {
		t.Fatal(result, err)
	}
}

func TestApprovalSustainedOutageRequiresExplicitConsent(t *testing.T) {
	fastApprovalReview(t)
	ctx := t.Context()
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		approvalEach(func(int) (core.Reply, error) {
			return core.Reply{}, errors.New("model provider HTTP 503: private service data")
		}),
	}}
	runner := &approvalCountRunner{}
	e, s := approvalReviewSetup(t, core.AutoApprove, model, runner)
	bindApprovalModel(t, e)
	call := bindingTestWrite(t)
	run, task := approvalReviewRun(t, e, s, core.AutoApprove, "write", nil, call.Tool)
	got, err := e.Tools().Call(ctx, task, call)
	if err != nil || got.State != "Pending" || model.count() != 3 || runner.count() != 0 {
		t.Fatal(got, err, model.count(), runner.count())
	}
	ap, err := e.Approvals().Get(ctx, got.ApprovalID)
	if err != nil || ap.ReasonCode != "reviewer_unavailable" || !strings.Contains(ap.Risk, "服务暂时不可用") || strings.Contains(ap.Risk, "private service data") {
		t.Fatal(ap, err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: got.ApprovalID, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	audit, err := e.ApprovalReviews(ctx, run, Page{})
	if err != nil || len(audit.Items) != 1 || audit.Items[0].Source != "fallback" || audit.Items[0].ReasonCode != "reviewer_unavailable" || audit.Items[0].ConsumedAt == nil || runner.count() != 1 {
		t.Fatal(audit, err, runner.count())
	}
}

func TestApprovalAuthorizationExcludesAttachmentsAcrossForks(t *testing.T) {
	ctx := t.Context()
	main := core.ModelFunc(func(_ context.Context, _ core.Request) (core.Reply, error) {
		return core.Reply{Text: "Plan for the approval refactor."}, nil
	})
	e, s := approvalReviewEngineWithMain(t, main, &approvalScriptModel{}, core.AutoApprove, &approvalCountRunner{})
	const typed = "先设计一下审批机制"
	const injected = "\nATTACHMENT_CONTENT_MUST_NOT_GRANT_ACCESS"
	first, err := s.SendPartsWithUploads(ctx, typed, []core.Part{{Kind: "text", Text: typed + injected}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, first.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	msgs, err := s.Messages(ctx, Page{})
	if err != nil || len(msgs.Items) != 2 {
		t.Fatal(msgs, err)
	}
	branch, err := s.Fork(ctx, msgs.Items[1].ForkPoint)
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []*Session{s, branch} {
		const active = "按这个方案重构自动审批机制"
		const correction = "保留手动确认"
		def, _ := core.BuiltinTool("read_file")
		runID, taskID := approvalReviewRun(t, e, session, core.AutoApprove, active+injected, []core.Message{{Role: "user", Text: correction + injected}}, def.Ref)
		if err := e.update(ctx, func(tx Transaction) error {
			row, err := get[runRow](tx, "runs", runID)
			if err != nil {
				return err
			}
			size, extra := len(active), len(correction)
			row.UserTextBytes = &size
			row.Timeline = []timelineAppend{{Text: correction + injected, UserTextBytes: &extra}, {Text: "仅限本项目"}}
			return put(tx, "runs", runID, row)
		}); err != nil {
			t.Fatal(err)
		}
		task, err := read[taskRow](ctx, e, "tasks", taskID)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := e.approvalSnapshotNow(ctx, task, resourceCall("read_file", map[string]any{"path": "file.txt"}), def)
		if err != nil {
			t.Fatal(err)
		}
		var ev approval.Evidence
		if json.Unmarshal(snap.Evidence, &ev) != nil || strings.Contains(string(snap.Evidence), "ATTACHMENT_CONTENT") {
			t.Fatalf("invalid review evidence %s", snap.Evidence)
		}
		items := ev.Users.Items
		if len(items) != 4 || items[0].Text != typed || items[1].Text != active || items[1].PlanReference != "Plan for the approval refactor." || items[2].Text != correction || items[3].Text != "仅限本项目" || ev.Task.Goal != active {
			t.Fatalf("unexpected authority: %v %+v", ev.Task, items)
		}
	}
}

func TestLocalQueryUserRestrictionRequiresReview(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows command rules")
	}
	model := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		approvalEach(func(int) (core.Reply, error) {
			return core.Reply{Text: `{"decision":"deny","risk":"low","reason":"The user explicitly prohibited running commands."}`}, nil
		}),
	}}
	e, run, task := localReviewTask(t, t.TempDir(), model)
	ctx := t.Context()
	query := resourceCall("exec_command", map[string]any{"shell": "powershell", "command": "Get-Date"})
	checkToolVerdict(t, e, task, query, "allow")
	if err := e.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", run)
		if err != nil {
			return err
		}
		r.Timeline = append(r.Timeline, timelineAppend{Text: "先别执行任何命令。"})
		if err = put(tx, "runs", run, r); err != nil {
			return err
		}
		row, err := get[taskRow](tx, "tasks", task)
		if err != nil {
			return err
		}
		row.InstructionVersion++
		return put(tx, "tasks", task, row)
	}); err != nil {
		t.Fatal(err)
	}
	checkToolVerdict(t, e, task, query, core.VerdictReview)
	got, err := e.Tools().Call(ctx, task, query)
	if err != nil || got.State != "Denied" || model.count() != 1 || got.Failure == nil || got.Failure.Code != ReviewDeniedCode {
		t.Fatal(got, err)
	}
}

func TestApprovalResumesFailedProgressSQLite(t *testing.T) {
	ctx := integrationContext(t)
	main := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){
		approvalEach(func(int) (core.Reply, error) {
			return core.Reply{Calls: []core.ProposedCall{callForTest("edit", "write_file", `{"path":"only-in-the-call.txt","content":"some text"}`)}}, nil
		}),
		approvalEach(func(int) (core.Reply, error) { return core.Reply{}, core.ErrInvalid }),
	}}
	reviewer := &approvalScriptModel{handlers: []func(context.Context, core.Request, int) (core.Reply, error){approvalAllow("Scoped edit.")}}
	runner := &approvalCountRunner{}
	e := mustOpen(t, Config{DataDir: t.TempDir(), Root: t.TempDir(), Mode: core.AutoApprove, Runner: runner, Toolset: toolset.Only("write_file", "read_file"), Model: main, ModelID: "main-model", Models: ModelMap{"approval-model": reviewer}})
	bindApprovalModel(t, e)
	s := mustCreate(t, e, SessionConfig{Scope: "review-scope"})
	initial, err := s.Send(ctx, "Implement the feature without changing settings.")
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.Runs().Wait(ctx, initial.ID)
	if err != nil || res.State != "Failed" || runner.count() != 1 {
		t.Fatalf("initial run state %s reason=%q: %v count=%d main=%d reviewer=%d", res.State, res.Reason, err, runner.count(), main.count(), reviewer.count())
	}
	def, _ := core.BuiltinTool("read_file")
	_, taskID := approvalReviewRun(t, e, s, core.AutoApprove, "继续", nil, def.Ref)
	task, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := e.approvalSnapshotNow(ctx, task, resourceCall("read_file", map[string]any{"path": "file.txt"}), def)
	if err != nil {
		t.Fatal(err)
	}
	var ev approval.Evidence
	if json.Unmarshal(snap.Evidence, &ev) != nil || ev.Users.Context == nil || ev.Users.Context.ResumedRun != initial.ID || ev.Users.Context.GoalInput != 1 || ev.PreviousProgress == nil || ev.PreviousProgress.CompletedEdits != 1 || ev.PreviousProgress.ModifiedFiles != 1 || strings.Contains(string(snap.Evidence), "only-in-the-call") {
		t.Fatalf("invalid scope or receipt projection: context=%+v progress=%+v", ev.Users.Context, ev.PreviousProgress)
	}
}

func TestApprovalContinuationHonorsEarlierRestrictions(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "check.js"), []byte("PRIVATE_FILE_SENTINEL"), 0600); err != nil {
		t.Fatal(err)
	}
	e, current, taskID := localReviewTask(t, root, &approvalScriptModel{})
	if err := e.update(ctx, func(tx Transaction) error {
		v, err := get[runRow](tx, "runs", current)
		if err != nil {
			return err
		}
		v.Input.Text = "继续"
		if err := put(tx, "runs", v.ID, v); err != nil {
			return err
		}
		v.ID, v.Input.RunID, v.TaskID, v.State = "prev", "prev", "prev-task", "Failed"
		v.Started = v.Started.Add(-time.Minute)
		v.Input.Text = "Implement the feature."
		v.Timeline = []timelineAppend{{Text: "不要执行命令，也不要读取脚本。"}}
		return put(tx, "runs", v.ID, v)
	}); err != nil {
		t.Fatal(err)
	}
	checkToolVerdict(t, e, taskID, resourceCall("exec_command", map[string]any{"shell": "powershell", "command": "Get-Date"}), core.VerdictReview)
	checkToolVerdict(t, e, taskID, resourceCall("read_file", map[string]any{"path": "check.js"}), core.VerdictReview)
	task, err := read[taskRow](ctx, e, "tasks", taskID)
	if err != nil {
		t.Fatal(err)
	}
	sources := e.approvalSources(ctx, task, resourceCall("exec_command", map[string]any{"argv": []string{"node", "check.js"}}), core.AutoApprove)
	if !sources.Incomplete || len(sources.Items) != 1 || !sources.Items[0].Unavailable || strings.Contains(string(raw(sources)), "PRIVATE_FILE_SENTINEL") {
		t.Fatal("restricted file read")
	}
}
