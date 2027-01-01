package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestNativeCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1beta/models":
			if r.URL.Query().Get("pageToken") == "" {
				io.WriteString(w, `{"models":[{"name":"models/one","version":"v1","supportedGenerationMethods":["generateContent"]},{"name":"models/embedding","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"a+b"}`)
			} else if r.URL.Query().Get("pageToken") == "a+b" {
				io.WriteString(w, `{"models":[{"name":"models/two"}]}`)
			} else {
				t.Error(r.URL)
			}
		case "/api/tags":
			io.WriteString(w, `{"models":[{"name":"one"},{"model":"two"}]}`)
		default:
			t.Error(r.URL)
		}
	}))
	defer srv.Close()
	e := mustOpen(t, Config{HTTPClient: srv.Client()})
	for _, protocol := range []string{"gemini", "ollama"} {
		p, err := e.Models().SaveProvider(t.Context(), Provider{Name: protocol, Protocol: protocol, Endpoint: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		items, err := e.Models().Discover(t.Context(), p.ID)
		if err != nil || len(items) != 2 || items[0].RemoteID != "one" || items[1].RemoteID != "two" {
			t.Fatal(protocol, items, err)
		}
	}
}

func TestGeminiSignedToolAcrossSQLiteRestart(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"echo","args":{"text":"read"}},"thoughtSignature":"private-resume-test"}]},"finishReason":"STOP"}]}`)
		case 2:
			if !strings.Contains(string(body), "private-resume-test") || !strings.Contains(string(body), "functionResponse") {
				t.Error("lost private continuation")
			}
			io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP"}]}`)
		default:
			t.Error("unexpected replay")
		}
	}))
	defer srv.Close()
	m, err := core.NewModel(core.ModelConfig{Protocol: "gemini", RemoteID: "test", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	reg := core.NewToolRegistry()
	if err = reg.Register(echoToolForTest(), echoHandlerForTest); err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: t.TempDir(), Model: m, Tools: reg, Policy: core.AuthorizeFunc(func(context.Context, core.ToolContext) (core.Decision, error) {
		return core.Decision{Verdict: "ask"}, nil
	})}
	e := mustOpen(t, cfg)
	run, err := mustCreate(t, e, SessionConfig{}).Send(ctx, "echo")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := e.Events().Subscribe(ctx, run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var approval string
	for approval == "" {
		ev, err := sub.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw(ev)), "private-resume-test") || ev.Kind == "run.finished" {
			t.Fatal(ev.Kind)
		}
		if ev.Kind == "tool.pending" {
			approval = ev.ApprovalID
		}
	}
	sub.Close()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	status, err := e.Runs().Status(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Models().Switch(ctx, ModelSwitch{RunID: run.ID, ModelID: "mock/demo", Reason: "invalid migration"}, Expect(status.Version)); !errors.Is(err, core.ErrDenied) {
		t.Fatal(err)
	}
	if _, err = e.Approvals().Resolve(ctx, Resolution{ApprovalID: approval, Choice: core.AllowOnce}, Expect(1)); err != nil {
		t.Fatal(err)
	}
	done, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || done.State != "Succeeded" || done.Text != "done" || calls.Load() != 2 {
		t.Fatal(done, err, calls.Load())
	}
}
