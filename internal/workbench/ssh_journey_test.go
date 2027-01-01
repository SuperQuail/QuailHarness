package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/runner/local"
)

// The service outlives a link. Use its real files, checkpoints and receipt
// cache, withholding only delivery to the client and the first lookup.
type journeyService struct {
	*local.Runner
	root, repo           string
	written              *sshBarrier
	dials                atomic.Int32
	visible              atomic.Bool
	mu                   sync.Mutex
	reads                map[string][]core.AccessMode
	writes               []string
	writeCall, writeTask string
	queries              []string
	applies              []string
}

type journeyLink struct {
	*journeyService
	w     catalog.Workspace
	done  chan struct{}
	once  sync.Once
	admit func(bool) (func(error), error)
}

func (s *journeyService) dial(_ context.Context, w catalog.Workspace) (catalog.Remote, error) {
	s.dials.Add(1)
	return &journeyLink{journeyService: s, w: w, done: make(chan struct{})}, nil
}
func (r *journeyLink) Root() string         { return r.w.Root }
func (r *journeyLink) NodeID() string       { return r.w.NodeID }
func (r *journeyLink) Identity() string     { return "fixture-target" }
func (r *journeyLink) RepositoryID() string { return r.repo }
func (r *journeyLink) Generation() string   { return "fixture-service" }
func (r *journeyLink) Capabilities() []string {
	caps := []string{"files", "reconcile", "checkpoints"}
	if r.repo != "" {
		caps = append(caps, "git-read")
	}
	return caps
}
func (r *journeyLink) Done() <-chan struct{}                            { return r.done }
func (r *journeyLink) BindOperations(f func(bool) (func(error), error)) { r.admit = f }
func (r *journeyLink) Reconnect(context.Context) error                  { return core.ErrDenied }
func (r *journeyLink) Close() error {
	r.once.Do(func() { close(r.done) })
	return nil
}

// The wire exposes exactly one registered directory, never local worktrees.
func (r *journeyLink) ValidateWorkspace(ctx context.Context, ref core.WorkspaceRef) error {
	if ref != (core.WorkspaceRef{}) {
		return core.ErrDenied
	}
	_, err := r.Runner.WorkspaceRoot(ctx, ref)
	return err
}
func (r *journeyLink) WorkspaceRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	return r.Root(), r.ValidateWorkspace(ctx, ref)
}
func (r *journeyLink) GitRoot(ctx context.Context, ref core.WorkspaceRef) (string, error) {
	_, err := r.Runner.GitRoot(ctx, ref)
	return r.Root(), err
}
func (r *journeyLink) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	name := tc.Call.Tool.Name
	if tc.Root != r.Root() || tc.Workspace != (core.WorkspaceRef{}) || tc.ActionID == "" || tc.TaskID == "" || (name != "read_file" && name != "write_file") {
		return nil, core.ErrDenied
	}
	finish, err := r.admit(core.WriteTool(name))
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	firstWrite := name == "write_file" && len(r.writes) == 0
	if name == "read_file" {
		r.reads[tc.TaskID] = append(r.reads[tc.TaskID], tc.Mode)
	} else {
		r.writes = append(r.writes, tc.ActionID)
		r.writeCall, r.writeTask = tc.CallID, tc.TaskID
	}
	r.mu.Unlock()
	tc.Root = r.root
	out, err := r.Runner.Run(ctx, tc)
	if firstWrite && err == nil {
		// The actual file and receipt exist, but neither the model nor the
		// host has received a successful tool response yet.
		_ = r.written.pause(ctx)
		_ = r.Close()
		out, err = nil, core.ErrOutcomeUnknown
	}
	finish(err)
	return out, err
}
func (r *journeyLink) Reconcile(ctx context.Context, id string) (core.ToolResult, error) {
	finish, err := r.admit(false)
	if err != nil {
		return core.ToolResult{}, err
	}
	out, err := r.Runner.Reconcile(ctx, id)
	if err == nil && out.State == "Succeeded" && out.ActionID == id {
		r.mu.Lock()
		r.queries = append(r.queries, id)
		r.mu.Unlock()
	}
	if !r.visible.Load() {
		out, err = core.ToolResult{}, core.ErrOutcomeUnknown
	}
	finish(err)
	return out, err
}

// No receipt can be recovered via a fresh dispatch or an unkeyed apply.
func (r *journeyLink) ApplyChange(context.Context, core.WorkspaceRef, local.ChangePlan, map[string][]byte) (local.Snapshot, error) {
	return local.Snapshot{}, core.ErrDenied
}
func (r *journeyLink) ApplyChangeWithID(ctx context.Context, id string, ref core.WorkspaceRef, plan local.ChangePlan, resolutions map[string][]byte) (local.Snapshot, error) {
	finish, err := r.admit(true)
	if err != nil {
		return local.Snapshot{}, err
	}
	r.mu.Lock()
	r.applies = append(r.applies, id)
	r.mu.Unlock()
	out, err := r.Runner.ApplyChange(ctx, ref, plan, resolutions)
	finish(err)
	return out, err
}

// Give both models a real HTTP round trip. Distinct token receipts make any
// substitution of the child's reading for the current parent request visible.
type journeyModels struct {
	t                   *testing.T
	parent, child, home atomic.Int32
	beforeRead          *sshBarrier
}

func (m *journeyModels) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Model    string
		Messages json.RawMessage
		Tools    []struct{ Function struct{ Name string } }
	}
	if err := json.NewDecoder(r.Body).Decode(&q); err != nil || r.URL.Path != "/v1/chat/completions" {
		m.t.Error("unexpected provider request", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	tools := map[string]bool{}
	for _, def := range q.Tools {
		tools[def.Function.Name] = true
	}
	msg := object{"role": "assistant"}
	finish, tokens := "stop", 0
	call := func(id, name, args string) {
		if !tools[name] {
			m.t.Errorf("%s not granted to %s", name, q.Model)
		}
		finish = "tool_calls"
		msg["tool_calls"] = []object{{"type": "function", "id": id, "function": object{"name": name, "arguments": args}}}
	}
	switch {
	case q.Model == "remote-a" && bytes.Contains(q.Messages, []byte("local-only-turn")):
		m.home.Add(1)
		if bytes.Contains(q.Messages, []byte("remote-seed")) {
			m.t.Error("remote text reached the local session")
		}
		msg["content"], tokens = "local answer", 2200
	case q.Model == "remote-b":
		if tools["write_file"] || tools["todo_write"] || tools["exec_command"] || tools["agent_spawn"] {
			m.t.Error("child acquired extra tools")
		}
		switch m.child.Add(1) {
		case 1:
			call("verify", "read_file", `{"path":"note.txt"}`)
			tokens = 5100
		case 2:
			if !bytes.Contains(q.Messages, []byte("remote-seed")) {
				m.t.Error("child did not receive the remote file")
			}
			msg["content"], tokens = `{"conclusion":"checked"}`, 5200
		}
	case q.Model == "remote-a":
		switch m.parent.Add(1) {
		case 1:
			call("plan", "todo_write", `{"expected_version":0,"items":[{"id":"review","text":"Review","status":"in_progress"},{"id":"read","text":"Read","status":"pending"},{"id":"write","text":"Write","status":"pending"}]}`)
			tokens = 11000
		case 2:
			call("delegate", "agent_spawn", `{"role":"inspector","task":"Read note.txt","isolation":"read_only"}`)
			tokens = 12000
		case 3:
			if m.beforeRead.pause(r.Context()) != nil {
				return
			}
			call("read", "read_file", `{"path":"note.txt"}`)
			tokens = 13000
		case 4:
			if !bytes.Contains(q.Messages, []byte("remote-seed")) {
				m.t.Error("parent did not receive the remote file")
			}
			call("edit", "write_file", `{"path":"note.txt","content":"remote-edit"}`)
			tokens = 14000
		}
	}
	if tokens == 0 {
		m.t.Errorf("unexpected dispatch %q parent=%d child=%d", q.Model, m.parent.Load(), m.child.Load())
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(object{"choices": []object{{"message": msg, "finish_reason": finish}}, "usage": object{"prompt_tokens": tokens, "completion_tokens": 12}})
}

func journeyDirectory(t *testing.T, git bool, content string) (string, func()) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "twins")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	file := filepath.Join(root, "note.txt")
	var index []byte
	if git {
		run := func(args ...string) {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "git", args...)
			cmd.Dir, cmd.Env = root, startupEnv(root)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		run("init", "--quiet", "--template=")
		if err := os.WriteFile(file, []byte("staged-"+content), 0600); err != nil {
			t.Fatal(err)
		}
		run("add", "--", "note.txt")
		index = read(".git/index")
	}
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return root, func() {
		t.Helper()
		if got := string(read("note.txt")); got != content {
			t.Fatalf("%s: got %q, want %q", root, got, content)
		}
		if git && !bytes.Equal(read(".git/index"), index) {
			t.Fatal("index changed", root)
		}
	}
}

func journeyVersion(t *testing.T, path, want string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("got %q, want %q: %v", data, want, err)
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(data))
}

func TestSSHWorkbenchJourney(t *testing.T) {
	for _, kind := range []string{"plain", "git"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "git" {
				if _, err := exec.LookPath("git"); err != nil {
					t.Skip("git unavailable")
				}
			}
			testSSHWorkbenchJourney(t, kind == "git")
		})
	}
}

func testSSHWorkbenchJourney(t *testing.T, git bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	home, checkHome := journeyDirectory(t, git, "local-seed")
	root, checkRemote := journeyDirectory(t, git, "remote-seed")
	runner, err := local.New(local.Config{Root: root, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	svc := &journeyService{Runner: runner, root: root, written: newSSHBarrier(t), reads: map[string][]core.AccessMode{}}
	if git {
		svc.repo = "fixture-repository"
	}
	models := &journeyModels{t: t, beforeRead: newSSHBarrier(t)}
	server := httptest.NewServer(models)
	defer server.Close()
	h := policyHost(t)
	h.ssh, h.life = true, ctx
	savePolicy(t, h, func(d *settings.Document) {
		p := &d.Catalog.Providers[0]
		p.URL = server.URL + "/v1"
		window, output := 128000, 32000
		for i := range p.Models[:2] {
			p.Models[i].Context, p.Models[i].Output, p.Models[i].Tools = &window, &output, true
		}
		d.Preferences.Roles = []settings.Agent{{ID: "qa", Name: "inspector", Job: "Read files", Prompt: "Check the file.", Model: "audit", Limit: settings.PermissionReadOnly}}
	})
	h.manager, err = catalog.Open(ctx, catalog.Config{DataDir: t.TempDir(), Engine: h.engineConfig(), RequireTransport: true,
		ConnectionChanged: h.sshChanged, RemotePolicy: h.sshPolicy, Remote: svc.dial})
	if err != nil {
		t.Fatal(err)
	}
	defer h.manager.Close()
	defer svc.written.resume()
	defer models.beforeRead.resume()
	p := &probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "offline-probe", call: h.call}}
	localID := p.ok(object{"op": "open", "root": home})["id"].(string)
	id := reviewOpen(p, "/srv/twins")
	localW, err := h.manager.Workspace(ctx, localID)
	if err != nil {
		t.Fatal(err)
	}
	remoteW, err := h.manager.Workspace(ctx, id)
	if err != nil || localID == id || localW.ProjectID == remoteW.ProjectID || localW.Name != "twins" || remoteW.Name != localW.Name || localW.Host != "" || remoteW.Host != "dev" {
		t.Fatal("wrong workspace binding", err, localW, remoteW)
	}
	projects, err := h.manager.ListProjects(ctx)
	if err != nil || len(projects) != 2 || projects[0].Name != "twins" || projects[1].Name != "twins" {
		t.Fatal("same-name projects merged or renamed", projects, err)
	}
	engine := func(workspace string) *app.Engine {
		t.Helper()
		e, err := h.manager.Engine(ctx, workspace)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	create := func(workspace string) string {
		return p.ok(object{"op": "create", "workspaceID": workspace, "title": "twins"})["id"].(string)
	}
	send := func(workspace, session, text string) string {
		return p.ok(object{"op": "send", "workspaceID": workspace, "sessionID": session, "text": text, "key": text})["runID"].(string)
	}
	pins := h.models().pins
	p.ok(reviewGrant(id, reviewAccess(p, id), pins["primary"], pins["audit"]))
	localSID, sid := create(localID), create(id)
	e := engine(id)
	before := p.ok(object{"op": "inspect", "action": "snapshot", "workspaceID": id, "sessionID": sid, "text": "before"})["key"]
	file := filepath.Join(root, "note.txt")
	initialVersion := journeyVersion(t, file, "remote-seed")
	initial, err := e.CaptureCheckpoint(ctx, app.RollbackRequest{SessionID: sid})
	if err != nil || initial.ID == "" {
		t.Fatal("initial checkpoint", err)
	}
	epoch := h.manager.Connection(id).Epoch
	rid := send(id, sid, "remote-turn")
	read := object{"op": "messages", "workspaceID": id, "sessionID": sid}
	models.beforeRead.wait(t)
	mid := p.ok(read)
	task := mid["taskID"].(string)
	children, err := e.Agents().List(ctx, task)
	if err != nil || len(children) != 1 || children[0].TaskID == task {
		t.Fatal("expected one independent delegation", children, err)
	}
	child := children[0]
	answers, err := e.Agents().WaitAll(ctx, []string{child.ID})
	if err != nil || len(answers) != 1 || answers[0].TaskID != child.TaskID || answers[0].State != "Succeeded" {
		t.Fatal("read-only child failed", answers, err)
	}
	detail := object{"op": "agentDetail", "workspaceID": id, "sessionID": sid, "runID": rid, "taskID": child.TaskID}
	childUsage := p.ok(detail)["contextUsage"].(object)
	if childUsage["version"] != float64(4) || childUsage["usedTokens"] != float64(5200) || childUsage["source"] != "measured" || childUsage["modelID"] != pins["audit"] {
		t.Fatal("child reading", childUsage)
	}
	models.beforeRead.resume()
	svc.written.wait(t)
	live := p.ok(read)
	plan, usage := live["todoPlan"].(object), live["contextUsage"].(object)
	wantPlan := object{"version": float64(1), "items": []any{
		object{"id": "review", "text": "Review", "status": "in_progress"},
		object{"id": "read", "text": "Read", "status": "pending"},
		object{"id": "write", "text": "Write", "status": "pending"},
	}}
	if live["state"] != "Running" || live["runID"] != rid || live["taskID"] != task || !reflect.DeepEqual(plan, wantPlan) || usage["version"] != float64(8) ||
		usage["modelID"] != pins["primary"] || usage["usedTokens"] != float64(14000) || usage["window"] != float64(128000) || usage["source"] != "measured" ||
		usage["requestID"] == childUsage["requestID"] || usage["version"].(float64) <= mid["contextUsage"].(object)["version"].(float64) {
		t.Fatal("in-flight snapshot", live["state"], plan, usage)
	}
	if c := h.manager.Connection(id); c.InFlight != 1 || c.State != catalog.Ready {
		t.Fatal("not inside the write", c)
	}
	editedVersion := journeyVersion(t, file, "remote-edit")
	checkHome()
	svc.written.resume()
	result, err := e.Runs().Wait(ctx, rid)
	if err != nil || result.State != "Unknown" || h.manager.Connection(id).State != catalog.Disconnected {
		t.Fatal("loss did not disconnect", result.State, err, h.manager.Connection(id))
	}
	if _, err = h.manager.Engine(ctx, id); err == nil {
		t.Fatal("passive acquisition after disconnect")
	}
	localRun := send(localID, localSID, "local-only-turn")
	homeResult, err := engine(localID).Runs().Wait(ctx, localRun)
	if err != nil || homeResult.State != "Succeeded" || homeResult.Text != "local answer" || models.home.Load() != 1 || svc.dials.Load() != 1 {
		t.Fatal("local session during outage", homeResult.State, err, models.home.Load(), svc.dials.Load())
	}
	journeyVersion(t, file, "remote-edit")
	checkHome()
	svc.mu.Lock()
	if len(svc.queries) != 0 || len(svc.writes) != 1 || svc.writeTask != task || svc.writeCall == "" {
		t.Error("unexpected work before explicit reconnect", len(svc.queries), len(svc.writes))
	}
	writeCall := svc.writeCall
	svc.mu.Unlock()
	p.ok(object{"op": "reconnect", "workspaceID": id, "permission": "write", "decision": "confirm"})
	c := h.manager.Connection(id)
	if c.Epoch <= epoch || c.State != catalog.Pending || c.InFlight != 0 || svc.dials.Load() != 2 {
		t.Fatal("unverified reconnect", c, svc.dials.Load())
	}
	fresh := engine(id)
	if fresh == e {
		t.Fatal("reused old engine")
	}
	scope := app.RollbackRequest{TaskID: task}
	p.fail(object{"op": "send", "workspaceID": id, "sessionID": sid, "text": "blocked", "key": "blocked"}, 409, "待核对")
	if _, err := fresh.Rollback(ctx, scope, nil, nil); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("pending rollback", err)
	}
	ops := p.ok(object{"op": "sshOperations", "workspaceID": id})["operations"].([]any)
	if len(ops) != 1 || ops[0].(object)["state"] != "Unknown" || ops[0].(object)["kind"] != "write_file" {
		t.Fatal("missing unknown receipt", ops)
	}
	action := ops[0].(object)["id"].(string)
	journeyVersion(t, file, "remote-edit")
	checkHome()
	svc.mu.Lock()
	if !slices.Equal(svc.queries, []string{action}) || len(svc.applies) != 0 || len(svc.writes) != 1 {
		t.Error("reconnect must query exactly once while pending")
	}
	svc.mu.Unlock()
	svc.visible.Store(true)
	if got := p.ok(object{"op": "sshReconcile", "workspaceID": id, "version": c.Epoch}); got["sshState"] != "ready" {
		t.Fatal("original receipt not found", got)
	}
	confirmed := p.ok(object{"op": "sshOperations", "workspaceID": id})["operations"].([]any)
	if len(confirmed) != 1 || !reflect.DeepEqual(confirmed[0], object{"id": action, "kind": "write_file", "state": "Succeeded"}) {
		t.Fatal("original write not confirmed", confirmed)
	}
	receipt, err := fresh.Tools().Result(ctx, writeCall)
	var revision struct {
		Previous string `json:"previous_version"`
		Version  string `json:"version"`
	}
	if err != nil || receipt.State != "Succeeded" || receipt.ActionID != action || receipt.CallID != writeCall ||
		json.Unmarshal(receipt.Data, &revision) != nil || revision.Previous != initialVersion || revision.Version != editedVersion {
		t.Fatal("reconciled receipt disagrees with disk", err, receipt.State, revision)
	}
	back := p.ok(read)
	if back["runID"] != rid || back["taskID"] != task || back["state"] != result.State ||
		!reflect.DeepEqual(back["todoPlan"], plan) || !reflect.DeepEqual(back["contextUsage"], usage) || !reflect.DeepEqual(p.ok(detail)["contextUsage"], childUsage) {
		t.Fatal("recovery changed the plan or readings", back["state"], back["todoPlan"], back["contextUsage"])
	}
	checkJourneyUsage(t, ctx, fresh, rid, task, child.TaskID, usage, childUsage)
	changes, err := fresh.ChangeSets(ctx, scope)
	if err != nil || len(changes) != 1 || changes[0].ActionID != action || len(changes[0].Changes) != 1 || changes[0].Changes[0].Path != "note.txt" {
		t.Fatal("expected the single original edit", err, changes)
	}
	edit := changes[0].Changes[0]
	if "sha256:"+edit.Before != initialVersion || "sha256:"+edit.After != editedVersion {
		t.Fatal("change set versions disagree with write receipt", edit)
	}
	preview := p.ok(object{"op": "inspect", "action": "previewRestore", "workspaceID": id, "sessionID": sid, "key": before})
	if len(preview["changes"].([]any)) != 1 {
		t.Fatal("rollback preview", preview["changes"])
	}
	if err = os.WriteFile(file, []byte("concurrent-edit"), 0600); err != nil {
		t.Fatal(err)
	}
	p.fail(object{"op": "inspect", "action": "restore", "workspaceID": id, "sessionID": sid, "key": before, "token": preview["token"]}, 409, "")
	conflict, err := fresh.Rollback(ctx, scope, nil, nil)
	if err != nil || conflict.State != "Cancelled" || len(conflict.Conflicts) != 1 || conflict.Conflicts[0].Path != "note.txt" {
		t.Fatal("conflicting rollback", conflict, err)
	}
	conflictVersion := journeyVersion(t, file, "concurrent-edit")
	checkHome()
	// The external author withdraws the conflicting edit. The agent's edit
	// must still be present for a normal rollback of the original change set.
	if err = os.WriteFile(file, []byte("remote-edit"), 0600); err != nil {
		t.Fatal(err)
	}
	undo, err := fresh.Rollback(ctx, scope, nil, nil)
	if err != nil || undo.State != "Applied" || undo.Before == undo.After || undo.Before == conflict.Before || !slices.Equal(undo.ChangeSetIDs, []string{changes[0].ID}) {
		t.Fatal("rollback result", undo, err)
	}
	checkRemote()
	checkHome()
	restored, err := fresh.CaptureCheckpoint(ctx, scope)
	if err != nil || restored.ID != initial.ID || undo.After != restored.ID || journeyVersion(t, file, "remote-seed") != initialVersion {
		t.Fatal("rollback did not restore the original content and snapshot", err, restored.ID, undo.After, initial.ID)
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if action == "" || !slices.Equal(svc.writes, []string{action}) || !slices.Equal(svc.queries, []string{action, action}) || !slices.Equal(svc.applies, []string{undo.ID}) || undo.ID == "" || undo.ID == action ||
		!slices.Equal(svc.reads[child.TaskID], []core.AccessMode{core.ReadOnly}) || !slices.Equal(svc.reads[task], []core.AccessMode{core.WorkspaceWrite}) || len(svc.reads) != 2 ||
		models.parent.Load() != 4 || models.child.Load() != 2 || models.home.Load() != 1 || svc.dials.Load() != 2 {
		t.Fatal("unexpected dispatch counts", svc.reads, len(svc.writes), len(svc.queries), len(svc.applies), models.parent.Load(), models.child.Load(), models.home.Load(), svc.dials.Load())
	}
	t.Logf("remote run=%s local=%s models=%d/%d/%d TODO=v%v items=3 parent=v%v %v/%v child=v%v %v reads=%d writes=%d original-ID queries=%d dials=%d applies=%d", result.State, homeResult.State, models.parent.Load(), models.child.Load(), models.home.Load(), plan["version"], usage["version"], usage["usedTokens"], usage["window"], childUsage["version"], childUsage["usedTokens"], len(svc.reads), len(svc.writes), len(svc.queries), svc.dials.Load(), len(svc.applies))
	t.Logf("epoch=%d->%d receipt=Unknown->Succeeded head=%v->%v stale preview=409 conflict=%s local=local-seed git=%v", epoch, c.Epoch, live["version"], back["version"], conflict.State, git)
	t.Logf("file concurrent-edit=%s undo remote-edit=%s -> remote-seed=%s", conflictVersion, editedVersion, initialVersion)
	t.Logf("snapshots conflict=%s before=%s restored=%s", conflict.Before, undo.Before, restored.ID)
}

// Physical dispatch rows and the current readings must agree by request and
// task, even though the parent and child can settle in either order.
func checkJourneyUsage(t *testing.T, ctx context.Context, e *app.Engine, rid, task, child string, usage, childUsage object) {
	t.Helper()
	ledger, err := e.UsageRecords(ctx, rid, app.Page{})
	if err != nil || ledger.Next != "" || len(ledger.Items) != 6 {
		t.Fatal("usage receipt count", err, len(ledger.Items))
	}
	byTask := map[string][]int64{}
	requests := map[string]app.UsageRecord{}
	for _, row := range ledger.Items {
		if row.RunID != rid || row.InputTokens == nil || row.RequestID == "" || requests[row.RequestID].RequestID != "" {
			t.Fatal("duplicate or unbound usage receipt", row.TaskID)
		}
		requests[row.RequestID] = row
		byTask[row.TaskID] = append(byTask[row.TaskID], *row.InputTokens)
	}
	for id, reading := range map[string]object{task: usage, child: childUsage} {
		rec := requests[reading["requestID"].(string)]
		if rec.TaskID != id || rec.InputTokens == nil || float64(*rec.InputTokens) != reading["usedTokens"] {
			t.Fatal("reading has no matching receipt", id, reading)
		}
		slices.Sort(byTask[id])
	}
	if !slices.Equal(byTask[task], []int64{11000, 12000, 13000, 14000}) || !slices.Equal(byTask[child], []int64{5100, 5200}) {
		t.Fatal("misattributed usage", byTask)
	}
	t.Logf("usage rows=%d parent=%v child=%v", len(ledger.Items), byTask[task], byTask[child])
}
