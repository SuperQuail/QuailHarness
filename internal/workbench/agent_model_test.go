package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

// Exercise the stored settings and the provider adapter, not just the model
// IDs in the session. Keep the first parent request in flight across a switch.
func TestAgentModelDispatch(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		custom, builtin         *string
		wantCustom, wantBuiltin string
	}{
		{"inherit", nil, nil, "high", "low"},
		{"override", new("Vendor.Fast"), new("none"), "Vendor.Fast", "none"},
		{"default", new(""), new(""), "", ""},
		{"fallback", new("medium"), new("max"), "low", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testAgentModelDispatch(t, tc.custom, tc.builtin, tc.wantCustom, tc.wantBuiltin)
		})
	}
}

func testAgentModelDispatch(t *testing.T, custom, builtin *string, wantCustom, wantBuiltin string) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	hits := make(chan string, 16)
	release := make(chan struct{})
	serve := func(id string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model  string
				Effort json.RawMessage `json:"reasoning_effort"`
			}
			if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil || r.Header.Get("Authorization") != "Bearer key-"+id {
				t.Error("unexpected request or provider credential", id)
				w.WriteHeader(400)
				return
			}
			var effort string
			if body.Effort != nil && (json.Unmarshal(body.Effort, &effort) != nil || effort == "") {
				t.Error("default effort should be omitted")
			}
			hits <- id + "/" + body.Model + "/" + effort
			if body.Model == "wire-main" {
				select {
				case <-release:
				case <-ctx.Done():
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"checked"},"finish_reason":"stop"}]}`))
		}))
		t.Cleanup(srv.Close)
		return srv.URL + "/v1"
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-hits:
			if got != want {
				t.Fatalf("provider/model/effort %s, want %s", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("no request for %s", want)
		}
	}
	h, client := probeHost(t, true)
	doc := addProvider(providerDocument("a", serve("a"), "primary", "Main"), "b", serve("b"), "pinned", "Pinned")
	providers := doc.Catalog.Providers
	providers[0].Models[0].Request, providers[0].Models[0].Tools = "wire-main", true
	providers[0].Models[0].Reasoning, providers[0].Models[0].ReasoningLevels = true, []string{"xhigh"}
	providers[1].Models[0].Request, providers[1].Models[0].Tools = "wire-pinned", true
	providers[1].Models[0].Reasoning, providers[1].Models[0].ReasoningLevels = true, []string{"low", "high", "Vendor.Fast"}
	providers[1].Models = append(providers[1].Models, settings.Model{ID: "next", Name: "Next", Kind: settings.KindChat, Enabled: true, Tools: true, Request: "wire-next",
		Reasoning: true, ReasoningLevels: []string{"none", "low", "high"}})
	doc.Preferences.ReasoningEffort = "xhigh"
	for i, role := range doc.Preferences.Roles {
		if role.ID == "research" {
			doc.Preferences.Roles[i].ReasoningEffort = builtin
		}
	}
	doc.Preferences.Roles = append(doc.Preferences.Roles, settings.Agent{ID: "fixed", Name: "fixed", Job: "verify", Model: "pinned", ReasoningEffort: custom, Limit: settings.PermissionReadOnly})
	client.ok(object{"op": "settingsSave", "version": 0, "document": doc, "secrets": map[string]string{"a": "key-a", "b": "key-b"}})
	wid := client.ok(object{"op": "open", "root": t.TempDir(), "name": "dispatch"})["id"].(string)
	sid := client.ok(object{"op": "create", "workspaceID": wid})["id"].(string)
	e, err := h.engine(ctx, wid)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Get(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Send(ctx, "parent")
	if err != nil {
		t.Fatal(err)
	}
	expect("a/wire-main/xhigh")
	spawn := func(role string) core.ToolResult {
		t.Helper()
		tool, _ := app.BuiltinTool("agent_spawn")
		args, _ := json.Marshal(object{"role": role, "task": "inspect", "isolation": "read_only"})
		result, err := e.Tools().Call(ctx, run.TaskID, core.ToolCall{Tool: tool.Ref, Args: args})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := spawn("fixed"); got.State != "Succeeded" {
		t.Fatal(got)
	}
	expect("b/wire-pinned/" + wantCustom)
	if _, err := h.sessionOptions(ctx, e, request{Op: "sessionOptions", WorkspaceID: wid, SessionID: sid, Version: s.Version, RunID: run.ID, ModelID: "next", ReasoningEffort: new("low")}); err != nil {
		t.Fatal(err)
	}
	if got := spawn("research"); got.State != "Succeeded" {
		t.Fatal(got)
	}
	expect("b/wire-next/" + wantBuiltin)
	children, err := e.Agents().List(ctx, run.TaskID)
	if err != nil || len(children) != 2 {
		t.Fatal(children, err)
	}
	for i, id := range []string{"pinned", "next"} {
		detail, err := s.AgentDetail(ctx, run.ID, children[i].TaskID)
		if err != nil || detail.ModelID != h.models().pins[id] {
			t.Fatal("incorrect role binding", id, err)
		}
	}
	if _, err := e.Agents().WaitAll(ctx, []string{children[0].ID, children[1].ID}); err != nil {
		t.Fatal(err)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[1].Models[0].Enabled = false })
	if got := spawn("fixed"); got.Failure == nil || got.Failure.Code != "model_disabled" {
		t.Fatalf("disabled route %+v", got)
	}
	savePolicy(t, h, func(d *settings.Document) { d.Catalog.Providers[1].Models = d.Catalog.Providers[1].Models[1:] })
	if _, err := h.policy().ResolveModel(ctx, children[0].ModelID); !errors.Is(err, app.ErrModelMissing) {
		t.Fatal(err)
	}
	if got := spawn("fixed"); got.Failure == nil || got.Failure.Code != "model_missing" {
		t.Fatalf("missing route %+v", got)
	}
	if kids, err := e.Agents().List(ctx, run.TaskID); err != nil || len(kids) != 2 || len(hits) != 0 {
		t.Fatal("invalid route created a child or issued a request", err)
	}
	close(release)
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	expect("b/wire-next/low")
}
