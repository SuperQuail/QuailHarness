package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestProviderPersistence(t *testing.T) {
	ctx := t.Context()
	cfg := Config{DataDir: t.TempDir()}
	e, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m := e.Models()
	p := Provider{Name: "本地", Protocol: "mock", Endpoint: "local"}
	got, err := m.SaveProvider(ctx, p, Key("save"))
	if err != nil || got.ID == "" {
		t.Fatal(got, err)
	}
	if again, err := m.SaveProvider(ctx, p, Key("save")); err != nil || again != got {
		t.Fatal(again, err)
	}
	catalog, err := m.Discover(ctx, got.ID)
	if err != nil || len(catalog) != 1 || catalog[0].RemoteID != "demo" || catalog[0].ProviderID != got.ID || catalog[0].ID != "" {
		t.Fatal(catalog, err)
	}
	info, err := m.Save(ctx, catalog[0])
	if err != nil || info.ID == "" {
		t.Fatal(info, err)
	}
	if again, err := m.Save(ctx, catalog[0]); err != nil || again.ID != info.ID {
		t.Fatal(again, err)
	}
	if _, err = m.Save(ctx, core.ModelInfo{ID: info.ID, ProviderID: got.ID, RemoteID: "different"}); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	if _, err = m.Bind(ctx, Binding{Scope: "project", Purpose: "chat", ModelID: info.ID}); err != nil {
		t.Fatal(err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if i, err := reopened.Models().Get(ctx, info.ID); err != nil || i.RemoteID != "demo" {
		t.Fatal(i, err)
	}
	if _, err := reopened.Sessions().Create(ctx, SessionConfig{Scope: "elsewhere"}); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	s, err := reopened.Sessions().Create(ctx, SessionConfig{Scope: "project"})
	if err != nil || s.ModelID != info.ID {
		t.Fatal(s, err)
	}
	result, err := s.Chat(ctx, "离线验证")
	if err != nil || result.Text != "离线验证" {
		t.Fatal(result, err)
	}
	if _, err := reopened.Models().Bind(ctx, Binding{Purpose: "chat", ModelID: "missing"}); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestProviderDiscoveryAndCredentials(t *testing.T) {
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer local-only" {
			t.Error("missing credential")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			if r.Method != "GET" {
				t.Error(r.Method)
			}
			io.WriteString(w, `{"data":[{"id":"alpha"},{"id":"alpha"},{"id":"beta"}]}`)
		case "/v1/chat/completions":
			if r.Method != "POST" {
				t.Error(r.Method)
			}
			io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	e, err := Open(ctx, Config{HTTPClient: srv.Client(), Credentials: CredentialFunc(func(ctx context.Context, key string) (string, error) {
		if key != "example" {
			return "", core.ErrNotFound
		}
		return "local-only", nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m := e.Models()
	if _, err := m.SaveProvider(ctx, Provider{Name: "rejected", Protocol: "openai", Endpoint: srv.URL + "?secret=something"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	p, err := m.SaveProvider(ctx, Provider{Name: "chat", Protocol: "openai-compatible", Endpoint: srv.URL + "/v1/", CredentialRef: "example"})
	if err != nil {
		t.Fatal(err)
	}
	found, err := m.Discover(ctx, p.ID)
	if err != nil || len(found) != 2 || found[0].RemoteID != "alpha" || found[1].RemoteID != "beta" {
		t.Fatal(found, err)
	}
	found[0].Capabilities = []string{"vision"}
	selected, err := m.Save(ctx, found[0])
	if err != nil {
		t.Fatal(err)
	}
	client, err := e.resolveModel(ctx, selected.ID)
	if err != nil || !client.(*core.Model).SupportsVision() {
		t.Fatal(err)
	}
	reply, err := core.Generate(ctx, client, core.Request{Messages: []core.Message{{Role: "user", Text: "hi"}}})
	if err != nil || reply.Text != "ok" {
		t.Fatal(reply, err)
	}
}

type testCatalog struct{}

func (testCatalog) DiscoverModels(_ context.Context, p Provider) ([]core.ModelInfo, error) {
	if p.Protocol != "private" {
		return nil, core.ErrUnsupported
	}
	return []core.ModelInfo{{RemoteID: "special"}}, nil
}

func (testCatalog) ResolveModel(_ context.Context, id string) (core.LanguageModel, error) {
	switch id {
	case "disabled":
		return nil, core.ErrDenied
	case "special", "host":
		return core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) { return core.Reply{Text: "custom"}, nil }), nil
	default:
		return nil, core.ErrNotFound
	}
}

func TestProviderResolutionAndSwitch(t *testing.T) {
	ctx := t.Context()
	host, _ := core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "host"})
	e, err := Open(ctx, Config{Model: host, Models: testCatalog{}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if client, err := e.resolveModel(ctx, "host"); err != nil || client != host {
		t.Fatal(client, err)
	}
	if _, err := e.resolveModel(ctx, "disabled"); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := e.resolveModel(ctx, "mock/demo"); err != nil {
		t.Fatal(err)
	}
	p, err := e.Models().SaveProvider(ctx, Provider{Name: "catalog", Protocol: "private"})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := e.Models().Discover(ctx, p.ID); err != nil || len(found) != 1 || found[0].ProviderID != p.ID {
		t.Fatal(found, err)
	}
	r := runRow{Run: Run{ID: "r", TaskID: "t", State: "Running", Version: 1}, ModelID: "host"}
	task := taskRow{Task: Task{ID: "t", RunID: "r", State: "Running", Version: 1}, ModelID: "host"}
	err = e.update(ctx, func(tx Transaction) error {
		if err := put(tx, "runs", r.ID, r); err != nil {
			return err
		}
		return put(tx, "tasks", task.ID, task)
	})
	if err != nil {
		t.Fatal(err)
	}
	req := ModelSwitch{RunID: "r", ModelID: "special", Reason: "验收"}
	if _, err = e.Models().Switch(ctx, req); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatal(err)
	}
	if _, err = e.Models().Switch(ctx, req, Expect(2)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	rec, err := e.Models().Switch(ctx, req, Expect(1), Key("switch"))
	if err != nil || rec.Version != 2 {
		t.Fatal(rec, err)
	}
	if again, err := e.Models().Switch(ctx, req, Expect(1), Key("switch")); err != nil || again != rec {
		t.Fatal(again, err)
	}
	changed, err := read[runRow](ctx, e, "runs", r.ID)
	if err != nil || changed.ModelID != "special" || changed.Cursor != 1 {
		t.Fatal(changed, err)
	}
	got, err := read[taskRow](ctx, e, "tasks", task.ID)
	if err != nil || got.ModelID != "special" || got.Version != 2 {
		t.Fatal(got, err)
	}
	events, err := list[Event](ctx, e, "events:r")
	if err != nil || len(events) != 1 || events[0].Kind != "model.switched" {
		t.Fatal(events, err)
	}
}
