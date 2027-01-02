package local_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

func largeOutput() string {
	return "begin:" + strings.Repeat("0123456789abcdef", core.MaxToolBytes/16) + ":end"
}

// Only the child with the exact invocation below runs a workload.
func TestAppLocalHelper(t *testing.T) {
	if len(os.Args) != 4 || os.Args[1] != "-test.run=^TestAppLocalHelper$" || os.Args[2] != "--" {
		return
	}
	switch os.Args[3] {
	case "exit":
		fmt.Fprint(os.Stdout, "stdout-marker")
		fmt.Fprint(os.Stderr, "stderr-marker")
		os.Exit(23)
	case "large":
		fmt.Fprint(os.Stdout, largeOutput())
		os.Exit(0)
	case "noisy-failure":
		padding := strings.Repeat("x", 100000)
		fmt.Fprint(os.Stdout, padding)
		fmt.Fprintln(os.Stderr, "compile error: missing symbol")
		fmt.Fprint(os.Stdout, padding)
		os.Exit(23)
	case "tty":
		fmt.Println("input-ready")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("processed=" + strings.ToUpper(strings.TrimRight(line, "\r\n")))
		os.Exit(0)
	case "timeout":
		f, err := os.OpenFile("starts", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("started\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		fmt.Print("waiting-for-stop")
		<-time.After(25 * time.Second) // Bound the child even if cancellation breaks.
		os.Exit(0)
	case "job":
		fmt.Fprint(os.Stdout, "ready")
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat("release"); err == nil {
				fmt.Fprint(os.Stdout, "-finished")
				os.Exit(17)
			}
		}
		os.Exit(99)
	default:
		t.Fatal("unknown helper workload")
	}
}

func commandArgs(t *testing.T, workload string) map[string]any {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"argv": []string{exe, "-test.run=^TestAppLocalHelper$", "--", workload}, "timeout_ms": 20000}
}

type localSession struct {
	root     string
	ctx      context.Context
	runner   *local.Runner
	engine   *app.Engine
	chat     *app.Session
	calls    chan core.ProposedCall
	results  chan core.Message
	requests strings.Builder
}

func openLocal(t *testing.T, mode core.AccessMode, tools toolset.Set, options ...app.EngineOption) *localSession {
	t.Helper()
	return openLocalConfig(t, local.Config{}, mode, tools, options...)
}

func openLocalConfig(t *testing.T, cfg local.Config, mode core.AccessMode, tools toolset.Set, options ...app.EngineOption) *localSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	t.Cleanup(cancel)
	root := t.TempDir()
	cfg.Root = root
	r, err := local.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	s := &localSession{ctx: ctx, root: root, runner: r, calls: make(chan core.ProposedCall, 1), results: make(chan core.Message, 1)}
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		data, err := json.Marshal(req)
		if err != nil {
			return core.Reply{}, err
		}
		s.requests.Write(data)
		last := req.Messages[len(req.Messages)-1]
		switch last.Role {
		case "user":
			select {
			case call := <-s.calls:
				for _, def := range req.Tools {
					if def.Ref.Name == call.Tool.Name {
						return core.Reply{Calls: []core.ProposedCall{call}}, nil
					}
				}
				return core.Reply{}, fmt.Errorf("tool %q not offered to model", call.Tool.Name)
			default:
				return core.Reply{}, fmt.Errorf("unexpected model call")
			}
		case "tool":
			select {
			case s.results <- last:
				return core.Reply{Text: "done"}, nil
			default:
				return core.Reply{}, fmt.Errorf("duplicate tool result")
			}
		}
		return core.Reply{}, fmt.Errorf("unexpected role %q", last.Role)
	})
	options = append(options, app.WithWorkspace(root, mode), app.WithToolset(tools), app.WithRunner(r))
	s.engine, err = app.New(model, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.engine.Close(); err != nil {
			t.Error(err)
		}
	})
	s.chat, err = s.engine.Session(ctx, "local-integration")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type localReply struct {
	State, Output, Content, Version, Error string
	Stderr, Text                           string
	ResultID                               string `json:"result_id"`
	JobID                                  string `json:"job_id"`
	CallID                                 string `json:"call_id"`
	Exit                                   *int   `json:"exit_code"`
	Cursor                                 *int64
	TimedOut                               bool `json:"timed_out"`
	Truncated                              bool
	Ref                                    string   `json:"output_ref"`
	Refs                                   []string `json:"output_refs"`
	Jobs                                   []localReply
	run                                    string
}

// Each turn proposes exactly one call. Inspect what the model actually saw.
func (s *localSession) call(t *testing.T, name string, args any, wantError string) localReply {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	id := "invoke-" + name
	s.calls <- core.ProposedCall{CallID: id, Tool: core.ToolRef{Name: name}, Args: data}
	run, err := s.chat.Chat(s.ctx, "Invoke "+name)
	if err != nil || run.State != "Succeeded" || run.Text != "done" {
		t.Fatalf("%s: run=%+v err=%v", name, run, err)
	}
	var msg core.Message
	select {
	case msg = <-s.results:
	default:
		t.Fatalf("%s: no tool response", name)
	}
	if len(msg.Parts) != 1 || msg.Parts[0].CallID != id || msg.Parts[0].Tool.Name != name || msg.Parts[0].Kind != "tool_result" {
		t.Fatalf("%s: unexpected tool result: %.400s", name, msg.Text)
	}
	var out localReply
	if err := json.Unmarshal([]byte(msg.Text), &out); err != nil || out.Error != wantError {
		t.Fatalf("%s: want error %q, got %.400s (%v)", name, wantError, msg.Text, err)
	}
	wantFailed := wantError != "" || name == "exec_command" && (out.State == "Stopped" || out.Exit != nil && *out.Exit != 0)
	if msg.Parts[0].Failed != wantFailed {
		t.Fatalf("%s: want model Failed=%t, got %.400s", name, wantFailed, msg.Text)
	}
	out.run = run.RunID
	return out
}

func (out localReply) checkExit(t *testing.T, code int) {
	t.Helper()
	if out.Exit == nil {
		t.Fatalf("want Exited/%d, missing exit_code in state %q", code, out.State)
	}
	if out.State != "Exited" || *out.Exit != code {
		t.Fatalf("want Exited/%d, got %s/%d", code, out.State, *out.Exit)
	}
}

func TestAppLocalNonzeroExit(t *testing.T) {
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands))
	out := s.call(t, "exec_command", commandArgs(t, "exit"), "")
	out.checkExit(t, 23)
	if out.JobID != "" || !strings.Contains(out.Output, "stdout-marker") || !strings.Contains(out.Output, "stderr-marker") {
		t.Fatalf("unexpected command result: %+v", out)
	}
}

func TestAppLocalNoisyFailureReachesModel(t *testing.T) {
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands, toolset.ResultRead))
	out := s.call(t, "exec_command", commandArgs(t, "noisy-failure"), "")
	out.checkExit(t, 23)
	const symptom = "compile error: missing symbol"
	if !out.Truncated || !strings.Contains(out.Stderr, symptom) || out.ResultID == "" || out.Ref == "" {
		t.Fatalf("incomplete model feedback: stderr=%q result=%q archive=%q", out.Stderr, out.ResultID, out.Ref)
	}
	page := s.call(t, "result_read", map[string]any{"result_id": out.ResultID, "offset": 0, "limit": 512}, "")
	if !strings.HasPrefix(page.Text, "{") || len(page.Text) != 512 {
		t.Fatal("cannot page the original command receipt")
	}
	log, err := s.engine.Artifacts().Read(s.ctx, out.Ref)
	if err != nil || !strings.Contains(string(log), symptom) || len(log) < 200000 {
		t.Fatalf("lost complete archived output: %d bytes, %v", len(log), err)
	}
}

func TestAppLocalFileBaseline(t *testing.T) {
	// A read authorizes changes only within the task that received its result.
	calls := []core.ProposedCall{
		{CallID: "create", Tool: core.ToolRef{Name: "write_file"}, Args: json.RawMessage(`{"path":"note.txt","content":"one"}`)},
		{CallID: "read", Tool: core.ToolRef{Name: "read_file"}, Args: json.RawMessage(`{"path":"note.txt"}`)},
		{CallID: "replace", Tool: core.ToolRef{Name: "write_file"}, Args: json.RawMessage(`{"path":"note.txt","content":"two"}`)},
		{CallID: "stale", Tool: core.ToolRef{Name: "write_file"}, Args: json.RawMessage(`{"path":"note.txt","content":"stale"}`)},
	}
	var s *localSession
	steps := 0
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		i := steps
		steps++
		last := req.Messages[len(req.Messages)-1]
		if i > len(calls) || len(req.Messages) != 1+2*i {
			return core.Reply{}, fmt.Errorf("unexpected request %d", i)
		}
		if i > 0 {
			prev := calls[i-1]
			var out localReply
			if last.Role != "tool" || len(last.Parts) != 1 || last.Parts[0].CallID != prev.CallID || last.Parts[0].Tool.Name != prev.Tool.Name ||
				last.Parts[0].Failed != (prev.CallID == "stale") || json.Unmarshal([]byte(last.Text), &out) != nil || out.Version != "" || strings.Contains(last.Text, "sha256:") {
				return core.Reply{}, fmt.Errorf("unexpected %s receipt: %s", prev.CallID, last.Text)
			}
			if prev.CallID == "read" && (out.Content != "one" || out.Truncated) {
				return core.Reply{}, fmt.Errorf("incomplete read: %s", last.Text)
			}
			if prev.CallID == "replace" {
				path := filepath.Join(s.root, "note.txt")
				if data, err := os.ReadFile(path); err != nil || string(data) != "two" {
					return core.Reply{}, fmt.Errorf("replacement=%q err=%v", data, err)
				}
				if err := os.WriteFile(path, []byte("external"), 0600); err != nil {
					return core.Reply{}, err
				}
			}
			if prev.CallID == "stale" {
				if out.Error != "file_changed" {
					return core.Reply{}, fmt.Errorf("missing conflict: %s", last.Text)
				}
				return core.Reply{Text: "done"}, nil
			}
		}
		return core.Reply{Calls: []core.ProposedCall{calls[i]}}, nil
	})
	s = openLocal(t, core.WorkspaceWrite, toolset.Only("write_file", "read_file"), func(c *app.Config) { c.Model = model })
	run, err := s.chat.Chat(s.ctx, "edit note")
	if err != nil || run.State != "Succeeded" || run.Text != "done" || steps != 5 {
		t.Fatalf("run=%+v steps=%d err=%v", run, steps, err)
	}
	var receipts []core.ToolResult
	for _, ev := range s.events(t, run.RunID) {
		if ev.Kind != "tool.finished" {
			continue
		}
		var id string
		if err := json.Unmarshal(ev.Data, &id); err != nil {
			t.Fatal(err)
		}
		result, err := s.engine.Tools().Result(s.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		receipts = append(receipts, result)
	}
	if len(receipts) != 4 || receipts[3].State != "Failed" || receipts[3].Failure == nil || receipts[3].Failure.Code != "conflict" {
		t.Fatalf("expected three successes and one stale write: %+v", receipts)
	}
	var host [3]struct {
		Version, Content string
		Previous         string `json:"previous_version"`
	}
	for i := range host {
		if receipts[i].State != "Succeeded" || json.Unmarshal(receipts[i].Data, &host[i]) != nil || host[i].Version == "" {
			t.Fatal(receipts[i])
		}
	}
	if host[0].Previous != "absent" || host[1].Content != "one" || host[1].Version != host[0].Version || host[2].Previous != host[1].Version || host[2].Version == host[1].Version {
		t.Fatalf("incorrect host versions: %+v", host)
	}
	workspaceFile(t, s, "note.txt", "external")
}

func TestAppLocalDenied(t *testing.T) {
	policy := core.AuthorizeFunc(func(_ context.Context, tc core.ToolContext) (core.Decision, error) {
		if tc.Call.Tool.Name != "exec_command" {
			return core.Decision{}, core.ErrInvalid
		}
		return core.Decision{Verdict: "deny", Reason: "execution disabled by host"}, nil
	})
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands), app.WithPolicy(policy))
	out := s.call(t, "exec_command", commandArgs(t, "exit"), "denied")
	events := s.events(t, out.run)
	for _, ev := range events {
		if ev.Kind != "tool.denied" {
			continue
		}
		var id string
		if err := json.Unmarshal(ev.Data, &id); err != nil {
			t.Fatal(err)
		}
		result, err := s.engine.Tools().Result(s.ctx, id)
		if err != nil || result.State != "Denied" || result.Failure == nil || result.Failure.Code != "denied" {
			t.Fatalf("denial=%+v err=%v", result, err)
		}
		return
	}
	t.Fatal("missing tool.denied")
}

func TestAppLocalArtifact(t *testing.T) {
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands))
	out := s.call(t, "exec_command", commandArgs(t, "large"), "")
	out.checkExit(t, 0)
	if !out.Truncated || out.Ref == "" || len(out.Refs) < 2 || out.Refs[0] != out.Ref {
		t.Fatalf("preview truncated=%v ref=%q refs=%v", out.Truncated, out.Ref, out.Refs)
	}
	var got strings.Builder
	for _, ref := range out.Refs {
		chunk, err := s.engine.Artifacts().Read(s.ctx, ref)
		if err != nil || len(chunk) == 0 {
			t.Fatalf("artifact %q: bytes=%d err=%v", ref, len(chunk), err)
		}
		got.Write(chunk)
	}
	if want := largeOutput(); got.String() != want {
		t.Fatalf("artifact mismatch: got %d bytes, want %d", got.Len(), len(want))
	}
}

func (s *localSession) events(t *testing.T, run string) []app.Event {
	t.Helper()
	var events []app.Event
	for page := (app.Page{}); ; {
		batch, err := s.engine.Events().Trace(s.ctx, run, page)
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, batch.Items...)
		if batch.Next == "" {
			return events
		}
		page.After = batch.Next
	}
}

func (s *localSession) finishedCall(t *testing.T, run string) string {
	t.Helper()
	var id string
	for _, ev := range s.events(t, run) {
		if ev.Kind == "tool.finished" {
			if id != "" || json.Unmarshal(ev.Data, &id) != nil || id == "" {
				t.Fatalf("duplicate or invalid tool.finished: %s", ev.Data)
			}
		}
	}
	if id == "" {
		t.Fatal("missing tool.finished")
	}
	return id
}

func TestAppLocalSnapshotTimeout(t *testing.T) {
	cfg := local.Config{StateDir: t.TempDir(), CommandCheckpointTimeout: time.Nanosecond}
	s := openLocalConfig(t, cfg, core.FullAccess, toolset.Of(toolset.Commands, toolset.Jobs))
	args := commandArgs(t, "timeout")
	args["timeout_ms"] = 200
	out := s.call(t, "exec_command", args, "checkpoint_timeout")
	id := s.finishedCall(t, out.run)
	r, err := s.engine.Tools().Result(s.ctx, id)
	if err != nil || r.State != "Failed" || r.Failure == nil || r.Failure.Code != "checkpoint_timeout" {
		t.Fatalf("unexpected pre-launch receipt: %+v err=%v", r, err)
	}
	if _, err := os.Stat(filepath.Join(s.root, "starts")); !os.IsNotExist(err) {
		t.Fatalf("unexpected command start: %v", err)
	}
	// A failed snapshot must not leave the workspace locked.
	if _, err := s.runner.CaptureCheckpoint(s.ctx, core.WorkspaceRef{}); err != nil {
		t.Fatal(err)
	}
}

func TestAppLocalTimeout(t *testing.T) {
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands))
	args := commandArgs(t, "timeout")
	args["timeout_ms"] = 2000
	out := s.call(t, "exec_command", args, "")
	check := func(source string, v localReply) {
		t.Helper()
		if v.State != "Stopped" || !v.TimedOut || v.JobID != "" || v.Exit == nil || *v.Exit == 0 || v.Output != "waiting-for-stop" {
			t.Fatalf("%s: expected confirmed foreground timeout, got %+v", source, v)
		}
	}
	check("model", out)
	id := s.finishedCall(t, out.run)
	// Inspect the original App result before reconciliation can repair Unknown.
	result, err := s.engine.Tools().Result(s.ctx, id)
	if err != nil || result.ActionID == "" {
		t.Fatalf("original result: %+v err=%v", result, err)
	}
	checkReceipt := func(source string, r core.ToolResult) {
		t.Helper()
		var v localReply
		if r.CallID != id || r.ActionID != result.ActionID || r.State != "Succeeded" || r.Failure != nil || json.Unmarshal(r.Data, &v) != nil {
			t.Fatalf("%s: unconfirmed receipt %+v data=%s", source, r, r.Data)
		}
		check(source, v)
		if *v.Exit != *out.Exit {
			t.Fatalf("%s: exit_code=%d, model saw %d", source, *v.Exit, *out.Exit)
		}
	}
	checkReceipt("App", result)
	raw, err := s.runner.Reconcile(s.ctx, result.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	checkReceipt("Runner", raw)
	reconciled, err := s.engine.Actions().Reconcile(s.ctx, result.ActionID)
	if err != nil || reconciled.CallID != id || reconciled.ActionID != result.ActionID || reconciled.State != result.State {
		t.Fatalf("reconcile: %+v err=%v", reconciled, err)
	}
	if starts, err := os.ReadFile(filepath.Join(s.root, "starts")); err != nil || string(starts) != "started\n" {
		t.Fatalf("expected a single child start, got %q err=%v", starts, err)
	}
}

func TestAppLocalTTY(t *testing.T) {
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands, toolset.Jobs))
	checkLocalTTY(t, s)
}

func checkLocalTTY(t *testing.T, s *localSession) {
	t.Helper()
	args := commandArgs(t, "tty")
	args["tty"] = true
	launch := s.call(t, "exec_command", args, "")
	if launch.State != "Running" || launch.JobID == "" || launch.Exit != nil {
		t.Fatalf("TTY launch: %+v", launch)
	}
	var runs []string
	var cursor int64
	var output strings.Builder
	read := func() localReply {
		t.Helper()
		page := s.call(t, "job_output", map[string]any{"job_id": launch.JobID, "cursor": cursor, "wait_ms": 5000}, "")
		runs = append(runs, page.run)
		if page.JobID != launch.JobID || page.Cursor == nil || *page.Cursor < cursor || page.Truncated || page.Output != "" && *page.Cursor == cursor {
			t.Fatalf("TTY page at %d: %+v", cursor, page)
		}
		cursor = *page.Cursor
		output.WriteString(page.Output)
		return page
	}
	for !strings.Contains(output.String(), "input-ready") {
		if page := read(); page.State != "Running" {
			t.Fatalf("TTY stopped before input: %+v", page)
		}
	}
	input := s.call(t, "job_input", map[string]string{"job_id": launch.JobID, "chars": "quail-42\r"}, "")
	runs = append(runs, input.run)
	if input.JobID != launch.JobID || input.State != "Running" && input.State != "Exited" {
		t.Fatalf("TTY input: %+v", input)
	}
	last := read()
	for last.State == "Running" {
		last = read()
	}
	last.checkExit(t, 0)
	if !strings.Contains(output.String(), "processed=QUAIL-42") {
		t.Fatalf("missing processed input in %q", output.String())
	}
	s.checkJobPrivacy(t, launch, s.finishedCall(t, launch.run), runs...)
}

func TestAppLocalBackground(t *testing.T) {
	s := openLocal(t, core.FullAccess, toolset.Of(toolset.Commands, toolset.Jobs))
	args := commandArgs(t, "job")
	args["wait_ms"] = 20
	launch := s.call(t, "exec_command", args, "")
	if launch.State != "Running" || launch.JobID == "" || launch.Exit != nil {
		t.Fatalf("wait_ms did not promote: %+v", launch)
	}
	read := func(cursor int64) localReply {
		t.Helper()
		return s.call(t, "job_output", map[string]any{"job_id": launch.JobID, "cursor": cursor, "wait_ms": 10000}, "")
	}
	first := read(0)
	if first.JobID != launch.JobID || first.State != "Running" || first.Output != "ready" || first.Cursor == nil || *first.Cursor != 5 {
		t.Fatalf("first page: %+v", first)
	}
	if err := os.WriteFile(filepath.Join(s.root, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Require the watcher to finish the job without a terminal job_output poll.
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	var finished localReply
	for finished.JobID == "" {
		for _, ev := range s.events(t, launch.run) {
			if ev.Kind != "job.finished" {
				continue
			}
			if err := json.Unmarshal(ev.Data, &finished); err != nil || finished.JobID != launch.JobID || finished.CallID == "" {
				t.Fatalf("job.finished: %s err=%v", ev.Data, err)
			}
			finished.checkExit(t, 17)
		}
		if finished.JobID != "" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("missing job.finished on launch run")
		case <-tick.C:
		}
	}
	last := read(*first.Cursor)
	last.checkExit(t, 17)
	if last.JobID != launch.JobID || last.Output != "-finished" || last.Cursor == nil || *last.Cursor != int64(len("ready-finished")) {
		t.Fatalf("resumed page: %+v", last)
	}
	list := s.call(t, "job_list", map[string]any{}, "")
	if len(list.Jobs) != 1 || list.Jobs[0].JobID != launch.JobID {
		t.Fatalf("jobs: %+v", list.Jobs)
	}
	list.Jobs[0].checkExit(t, 17)
	s.checkJobPrivacy(t, launch, finished.CallID, first.run, last.run, list.run)
}

func (s *localSession) checkJobPrivacy(t *testing.T, launch localReply, callID string, runs ...string) {
	t.Helper()
	result, err := s.engine.Tools().Result(s.ctx, callID)
	if err != nil || result.CallID != callID || result.ActionID == "" {
		t.Fatalf("launch call: %+v err=%v", result, err)
	}
	receipt, err := s.runner.Reconcile(s.ctx, result.ActionID)
	if err != nil || receipt.CallID != callID {
		t.Fatalf("launch receipt: call=%q err=%v", receipt.CallID, err)
	}
	var private struct {
		Ref string `json:"process_ref"`
		ID  string `json:"job_id"`
	}
	if err := json.Unmarshal(receipt.Data, &private); err != nil || private.Ref == "" || private.ID != launch.JobID || private.Ref == launch.JobID {
		t.Fatal("missing distinct private process reference in runner receipt")
	}
	checkPublic := func(where, data string) {
		t.Helper()
		if strings.Contains(strings.ToLower(data), "process_ref") || strings.Contains(data, private.Ref) {
			t.Fatalf("private process reference leaked to %s", where)
		}
	}
	checkPublic("model", s.requests.String())
	checkPublic("launch result", string(result.Data))
	count := 0
	var launchSignal bool
	for _, run := range append([]string{launch.run}, runs...) {
		for _, ev := range s.events(t, run) {
			data, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			checkPublic(ev.Kind, string(data))
			if run == launch.run && ev.Kind == "tool.finished" {
				var id string
				if err := json.Unmarshal(ev.Data, &id); err != nil || id != callID {
					t.Fatalf("tool.finished does not match job.finished: %s", ev.Data)
				}
				launchSignal = true
			}
			if ev.Kind == "job.finished" {
				count++
			}
		}
	}
	if !launchSignal {
		t.Fatal("missing launch tool.finished signal")
	}
	if count != 1 {
		t.Fatalf("got %d job.finished events, want 1", count)
	}
}
