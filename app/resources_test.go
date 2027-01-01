package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/superquail/quailharness/core"
)

func resourceEngine(t *testing.T, cfg Config) (*Engine, taskRow) {
	t.Helper()
	e, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	task := taskRow{Task: Task{ID: "t", State: "Running"}, SessionID: "session", Scope: "one", Mode: core.WorkspaceWrite}
	if err := e.update(t.Context(), func(tx Transaction) error { return put(tx, "tasks", task.ID, task) }); err != nil {
		t.Fatal(err)
	}
	return e, task
}

func resourceCall(name string, args any) core.ToolCall {
	def, ok := BuiltinTool(name)
	if !ok {
		panic("unknown test tool: " + name)
	}
	return core.ToolCall{Tool: def.Ref, Args: raw(args)}
}

func TestMemoryIsolationAndReplay(t *testing.T) {
	ctx := t.Context()
	e, task := resourceEngine(t, Config{Mode: core.WorkspaceWrite})
	in := Memory{Text: "Use UTC", Scope: task.Scope, Source: "message1"}
	m, err := e.Memory().Save(ctx, in, Key("save"))
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := e.Memory().Save(ctx, in, Key("save")); err != nil || m != duplicate {
		t.Fatalf("replay: %+v %v", duplicate, err)
	}
	if rows, err := e.Memory().Search(ctx, "two", "UTC"); err != nil || len(rows) != 0 {
		t.Fatalf("other scope: %+v %v", rows, err)
	}
	if rows, err := e.Memory().Search(ctx, task.Scope, "utc"); err != nil || len(rows) != 1 || rows[0] != m {
		t.Fatalf("search: %+v %v", rows, err)
	}
	other := task
	other.Scope = "two"
	for _, name := range []string{"memory_read", "memory_update", "memory_forget"} {
		call := resourceCall(name, map[string]any{"memory_id": m.ID, "text": "secret", "purpose": "test", "expected_version": 1})
		if _, err := e.resourceTool(ctx, other, call); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("%s escaped scope: %v", name, err)
		}
	}
	update := resourceCall("memory_update", map[string]any{"memory_id": m.ID, "text": "UTC+8", "expected_version": 1})
	out, err := e.resourceTool(ctx, task, update)
	if err != nil || !bytes.Contains(out, []byte("UTC+8")) {
		t.Fatalf("update: %s, %v", out, err)
	}
	if _, err := e.resourceTool(ctx, task, update); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := e.Memory().Forget(ctx, m.ID, Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatalf("stale forget: %v", err)
	}
	if _, err := e.Memory().Forget(ctx, m.ID, Expect(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Memory().Save(ctx, in, Key("save")); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("forgotten text replay: %v", err)
	}
	if rows, err := e.Memory().Search(ctx, task.Scope, ""); err != nil || len(rows) != 0 {
		t.Fatalf("forgotten text searchable: %+v %v", rows, err)
	}
}

func TestArtifactsAreImmutableAndScoped(t *testing.T) {
	ctx := t.Context()
	e, task := resourceEngine(t, Config{Mode: core.WorkspaceWrite})
	data := []byte("first\nsecond\nthird")
	a, err := e.Publish(ctx, task.ID, "report.md", data)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 'X'
	if got, err := e.Artifacts().Get(ctx, a.ID); err != nil || got != a {
		t.Fatalf("metadata: %+v %v", got, err)
	}
	if got, err := e.Artifacts().Read(ctx, a.Ref); err != nil || string(got) != "first\nsecond\nthird" {
		t.Fatalf("versioned read: %q %v", got, err)
	}
	if _, err := e.Artifacts().Read(ctx, a.ID+"@v2"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("invalid version: %v", err)
	}
	call := resourceCall("artifact_read", map[string]any{"artifact_id": a.ID, "version": 1, "start": 2, "end": 2})
	child := task
	child.ID = "child"
	child.ParentID = task.ID
	if _, err := e.resourceTool(ctx, child, call); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("implicit child access: %v", err)
	}
	child.Refs = []string{a.Ref}
	got, err := e.resourceTool(ctx, child, call)
	var block struct{ Content string }
	if err != nil || json.Unmarshal(got, &block) != nil || block.Content != "second\n" {
		t.Fatalf("line range: %s, %v", got, err)
	}
	child.Scope = "other"
	if _, err := e.resourceTool(ctx, child, call); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("reference escaped scope: %v", err)
	}
	if got, err := e.resourceTool(ctx, child, resourceCall("artifact_list", struct{}{})); err != nil || string(got) != "[]" {
		t.Fatalf("metadata escaped scope: %s %v", got, err)
	}
	if err := e.update(ctx, func(tx Transaction) error { return tx.Put("artifact_data", a.ID, data) }); err != nil {
		t.Fatal(err)
	}
	if got, err := e.Artifacts().Read(ctx, a.Ref); !errors.Is(err, core.ErrConflict) || got != nil {
		t.Fatalf("corruption: %s %v", got, err)
	}
}

func TestUnscopedArtifactIsSessionPrivate(t *testing.T) {
	ctx := t.Context()
	e, task := resourceEngine(t, Config{Mode: core.WorkspaceWrite})
	task.Scope = ""
	if err := e.update(ctx, func(tx Transaction) error { return put(tx, "tasks", task.ID, task) }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.resourceTool(ctx, task, resourceCall("artifact_publish", map[string]string{"path": "secret"})); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("implicit file access: %v", err)
	}
	out, err := e.resourceTool(ctx, task, resourceCall("artifact_publish", map[string]string{"name": "note", "text": "hello"}))
	if err != nil {
		t.Fatal(err)
	}
	var a struct{ Ref string }
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatal(err)
	}
	if err := e.store.View(ctx, func(r Reader) error {
		if err := validateArtifact(r, a.Ref, "", "another"); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("session leak: %v", err)
		}
		return validateArtifact(r, a.Ref, "", task.SessionID)
	}); err != nil {
		t.Fatal(err)
	}
}

type testExtensions struct {
	items     []Skill
	refreshes int
}

func (x *testExtensions) Skills(_ context.Context, id string) ([]Skill, error) {
	if id != "t" {
		return nil, core.ErrDenied
	}
	return x.items, nil
}

func (*testExtensions) Servers(_ context.Context, scope string) ([]Server, error) {
	if scope != "one" {
		return nil, core.ErrDenied
	}
	return []Server{{ID: "s"}}, nil
}

func (x *testExtensions) Refresh(_ context.Context, id string) (Server, error) {
	x.refreshes++
	return Server{ID: id}, nil
}

func TestSkillLoadingAndMCPRefresh(t *testing.T) {
	ctx := t.Context()
	skill := Skill{Name: "project/test", Description: "Run tests", Version: "1", Body: "Test the module"}
	source := &testExtensions{items: []Skill{skill}}
	e, task := resourceEngine(t, Config{Extensions: source})
	svc := e.Extensions()
	items, err := svc.Skills(ctx, task.ID)
	if err != nil || len(items) != 1 || items[0].Body != "" {
		t.Fatalf("catalog: %+v, %v", items, err)
	}
	if got, err := svc.LoadSkill(ctx, task.ID, skill.Name, Key("load")); err != nil || got != skill {
		t.Fatalf("load: %+v %v", got, err)
	}
	if _, err := svc.LoadSkill(ctx, task.ID, skill.Name); err != nil {
		t.Fatal(err)
	}
	got, err := read[taskRow](ctx, e, "tasks", task.ID)
	if err != nil || len(got.Skills) != 1 || got.Skills[0] != skill {
		t.Fatalf("loaded twice: %+v %v", got.Skills, err)
	}
	source.items = nil
	if _, err := svc.LoadSkill(ctx, task.ID, skill.Name, Key("load")); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("revoked skill replayed: %v", err)
	}
	if servers, err := svc.Servers(ctx, task.Scope); err != nil || len(servers) != 1 {
		t.Fatalf("servers: %+v %v", servers, err)
	}
	for range 2 {
		if _, err := svc.Refresh(ctx, "s", Key("refresh")); err != nil {
			t.Fatal(err)
		}
	}
	if source.refreshes != 1 {
		t.Fatalf("duplicate refresh, calls=%d", source.refreshes)
	}
}

type testNodeConnector struct{ connects, disconnects int }

func (n *testNodeConnector) Connect(_ context.Context, cfg NodeConfig) (Node, error) {
	n.connects++
	if cfg.CredentialRef != "host" {
		return Node{}, core.ErrDenied
	}
	return Node{ID: "node", Name: cfg.Name, Capabilities: []string{"exec"}}, nil
}

func (n *testNodeConnector) Disconnect(context.Context, string) error {
	n.disconnects++
	return nil
}

func TestNodeHandshakeRequired(t *testing.T) {
	ctx := t.Context()
	e, _ := resourceEngine(t, Config{})
	cfg := NodeConfig{Name: "test", Endpoint: "ssh://build"}
	if _, err := e.Nodes().Connect(ctx, cfg); !errors.Is(err, core.ErrUnsupported) {
		t.Fatalf("missing adapter: %v", err)
	}
	connector := new(testNodeConnector)
	e, _ = resourceEngine(t, Config{Nodes: connector})
	if _, err := e.Nodes().Connect(ctx, cfg); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("invalid credentials: %v", err)
	}
	if p, err := e.Nodes().List(ctx, Page{}); err != nil || len(p.Items) != 0 {
		t.Fatalf("phantom node: %+v %v", p, err)
	}
	cfg.CredentialRef = "host"
	for range 2 {
		n, err := e.Nodes().Connect(ctx, cfg, Key("connect"))
		if err != nil || n.ID != "node" || len(n.Capabilities) != 1 {
			t.Fatalf("handshake: %+v %v", n, err)
		}
	}
	for range 2 {
		if _, err := e.Nodes().Disconnect(ctx, "node", Key("disconnect")); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := e.Nodes().List(ctx, Page{}); err != nil || len(p.Items) != 1 || p.Items[0].State != "Disconnected" {
		t.Fatalf("disconnect: %+v %v", p, err)
	}
	if connector.connects != 2 || connector.disconnects != 1 {
		t.Fatalf("duplicate action: %+v", connector)
	}
}
