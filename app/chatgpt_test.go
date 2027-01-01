package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestSubscriptionAdapterEndToEnd(t *testing.T) {
	ctx := t.Context()
	var requests, tokens int
	client := &http.Client{Transport: responsesIdleTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.UserAgent() != "QuailHarness" || r.Header.Get("Authorization") != fmt.Sprintf("Bearer subscription-%d", requests) || r.Header.Get("X-Magpie-Drawers") != "" {
			t.Fatal("incorrect subscription request headers")
		}
		respond := func(body string) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if requests == 1 && r.Method == "GET" && r.URL.String() == chatGPTResource+"/models" {
			return respond(`{"models":[{"slug":"hidden","visibility":"hide"},{"slug":"z","display_name":"Z","visibility":"list","supported_reasoning_levels":[{"effort":"high"},{"effort":"unsupported"}],"input_modalities":["text","image"],"context_window":32000,"max_output_tokens":4096},{"slug":"a","visibility":"list"},{"slug":"z","visibility":"list"},{"id":"do-not-use","visibility":"list"}]}`)
		}
		if r.Method != "POST" || r.URL.String() != chatGPTResource+"/responses" || r.Header.Get("Accept") != "text/event-stream" {
			t.Fatal("unexpected endpoint or wire format")
		}
		defer r.Body.Close()
		var body struct {
			Model  string
			Stream bool
			Store  *bool
			Max    json.RawMessage `json:"max_output_tokens"`
			Input  []struct{ Type, Role, Namespace string }
			Tools  []responseTool
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !body.Stream || body.Store == nil || *body.Store || body.Max != nil || body.Model != "z" {
			t.Fatal("invalid SIWC request")
		}
		if len(body.Tools) != 1 || body.Tools[0].Type != "namespace" || body.Tools[0].Name != subscriptionNamespace || body.Tools[0].Strict != nil || len(body.Tools[0].Tools) != 1 || body.Tools[0].Tools[0].Name != "echo" {
			t.Fatal("SIWC requires a local tool namespace")
		}
		for _, item := range body.Input {
			if item.Role == "system" || strings.HasPrefix(item.Type, "function_call") && item.Namespace != subscriptionNamespace {
				t.Fatal("invalid role or missing namespace on replay")
			}
		}
		switch requests {
		case 2:
			return respond(`data: {"type":"response.completed","response":{"status":"completed","id":"r1","output":[{"type":"function_call","namespace":"quailharness","name":"echo","call_id":"c1","arguments":"{}"}]}}` + "\n\n")
		case 3:
			if len(body.Input) < 3 || body.Input[len(body.Input)-1].Type != "function_call_output" {
				t.Fatal("missing tool result")
			}
			return respond(`data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n" + `data: {"type":"response.completed","response":{"status":"completed","id":"r2","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}}` + "\n\n")
		default:
			t.Fatal("unexpected extra request")
			return nil, core.ErrInvalid
		}
	})}
	e, err := Open(ctx, Config{HTTPClient: client, Credentials: CredentialFunc(func(ctx context.Context, ref string) (string, error) {
		if ref != "account" {
			t.Fatal("lost account binding")
		}
		tokens++
		return fmt.Sprintf("subscription-%d", tokens), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s := e.Models()
	p, err := s.SaveProvider(ctx, Provider{Preset: ChatGPTSubscription, CredentialRef: "account", ID: "personal"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.Discover(ctx, p.ID)
	if err != nil || len(list) != 2 || list[0].RemoteID != "z" || list[1].RemoteID != "a" || list[0].ProviderID != p.ID || !slices.Contains(list[0].Capabilities, "vision") {
		t.Fatal("subscription catalog", list, err)
	}
	info, err := s.Save(ctx, list[0])
	if err != nil {
		t.Fatal(err)
	}
	model, err := e.resolveModel(ctx, info.ID)
	if err != nil || tokens != 1 || !supportsEffort(model, "high") || supportsEffort(model, "unsupported") {
		t.Fatal("resolution", err)
	}
	req := core.Request{Messages: []core.Message{{Role: "user", Text: "start"}}, Tools: []core.ToolDef{{Ref: core.ToolRef{Name: "echo", Version: "v1"}, Schema: json.RawMessage(`{"type":"object"}`)}}}
	first, err := core.Generate(ctx, model, req)
	if err != nil || len(first.Calls) != 1 {
		t.Fatal("generate", err)
	}
	next, err := first.Continue(core.ToolOutput{CallID: "c1", Data: json.RawMessage(`"done"`)})
	if err != nil {
		t.Fatal(err)
	}
	var stream string
	last, err := core.Stream(ctx, model, next, func(d core.Delta) error { stream += d.Text; return nil })
	if err != nil || last.Text != "ok" || stream != "ok" || requests != 3 || tokens != requests {
		t.Fatal(last.Text, stream, err, requests, tokens)
	}
}

func TestSubscriptionRejectsWrongRouteAndCredentials(t *testing.T) {
	p, err := BuiltinProvider(ChatGPTSubscription)
	if err != nil {
		t.Fatal(err)
	}
	cfg := core.ModelConfig{ProviderID: p.ID, Protocol: p.Protocol, Endpoint: p.Endpoint, RemoteID: "model", APIKey: "ordinary"}
	if _, err := NewProviderModel(cfg, p.Preset, ""); !errors.Is(err, core.ErrDenied) {
		t.Fatal("accepted a platform key")
	}
	if _, err := p.Adapter().NewModel(cfg, nil); !errors.Is(err, core.ErrDenied) {
		t.Fatal("accepted a missing login")
	}
	cfg.Endpoint = "https://other.invalid/v1"
	if _, err := p.Adapter().NewModel(cfg, nil); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("accepted a custom URL")
	}
	client := p.ModelHTTPClient(&http.Client{Transport: responsesIdleTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected outbound request")
		return nil, core.ErrInvalid
	})})
	for _, target := range []string{p.Endpoint + "/chat/completions", p.Endpoint + "/responses", p.Endpoint + "/models?after=anything", cfg.Endpoint + "/models"} {
		if _, err := client.Get(target); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	if _, err := p.Adapter().(CatalogDecoder).DecodeCatalog([]byte(`{"data":[{"id":"ordinary"}]}`)); err == nil {
		t.Fatal("accepted ordinary catalog")
	}
	for _, event := range []string{`{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"PRIVATE"}}`, `{"response":{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"PRIVATE"}}}`} {
		err := subscriptionError(429, []byte(event))
		if err.Error() != "chatgpt: subscription_sharing_usage_limit_exceeded" || modelRetryable(err) {
			t.Fatal("quota errors must be safe and terminal")
		}
	}
}
