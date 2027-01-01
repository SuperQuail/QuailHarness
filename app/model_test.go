package app

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func exampleModelRequest() core.Request {
	return core.Request{
		Instructions: []prompt.Block{{ID: "system", Content: "Review"}},
		Messages:     []core.Message{{Role: "user", Text: "hello"}},
		Tools:        []core.ToolDef{{Ref: core.ToolRef{Name: "echo", Version: "1"}, Description: "Echo", Schema: []byte(`{"type":"object"}`)}},
	}
}

func TestModelImageReferences(t *testing.T) {
	ctx := t.Context()
	e, err := Open(ctx, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	task := taskRow{Task: Task{ID: "sender"}, Scope: "project", SessionID: "s"}
	if err = e.update(ctx, func(tx Transaction) error { return put(tx, "tasks", task.ID, task) }); err != nil {
		t.Fatal(err)
	}
	const encoded = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a2ZIAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.Publish(ctx, task.ID, "img.png", data)
	if err != nil {
		t.Fatal(err)
	}
	req := exampleModelRequest()
	req.Messages[0].Parts = []core.Part{{Kind: "image", Ref: a.Ref}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(b), "data:image/png;base64,"+encoded) || strings.Contains(string(b), a.Ref) {
			t.Error("expected only image bytes on the wire", err)
		}
		fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"call","function":{"name":"echo","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
	}))
	defer server.Close()
	m, err := core.NewModel(core.ModelConfig{Protocol: "openai", RemoteID: "vision", Endpoint: server.URL, Vision: true})
	if err != nil {
		t.Fatal(err)
	}
	wrong := task
	wrong.Scope = "elsewhere"
	if _, err := e.generateTurn(ctx, wrong, m, req); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	blind, _ := core.NewModel(core.ModelConfig{Protocol: "mock", RemoteID: "blind"})
	if _, err := e.generateTurn(ctx, task, blind, req); !errors.Is(err, core.ErrUnsupported) {
		t.Fatal(err)
	}
	rep, err := e.generateTurn(ctx, task, m, req)
	if err != nil {
		t.Fatal(err)
	}
	cont, err := rep.Continue(core.ToolOutput{CallID: "call", Data: raw("ok")})
	if err != nil || cont.Messages[0].Parts[0].Ref != a.Ref || req.Messages[0].Parts[0].Ref != a.Ref {
		t.Fatal(cont, err)
	}
}
