package settings

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestOllamaUsesSameBaseForTagsAndChat(t *testing.T) {
	for _, tc := range []struct{ path, base string }{
		{"", "/api"}, {"/api/", "/api"}, {"/proxy", "/proxy/api"}, {"/proxy/api", "/proxy/api"},
		{"/proxy/api/chat", "/proxy/api"}, {"/proxy/api/tags", "/proxy/api"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer offline-token" {
					t.Error("credential was looked up using the rewritten URL")
				}
				switch r.Method + " " + r.URL.Path {
				case "GET " + tc.base + "/tags":
					fmt.Fprint(w, `{"models":[{"name":"local:8b"}]}`)
				case "POST " + tc.base + "/chat":
					fmt.Fprint(w, `{"message":{"role":"assistant","content":"hello"},"done":true}`)
				default:
					t.Error(r.Method, r.URL.Path)
				}
			}))
			defer srv.Close()
			p := runtimeProvider("box", ProtocolOllama, srv.URL+tc.path, true, runtimeModel("m", "local:8b", false, nil, nil))
			p.Preset = "ollama"
			s := runtimeStore(t, runtimeDocument("m", p), map[string]string{p.ID: "offline-token"})
			ids, err := s.Discover(t.Context(), p.ID, p.Protocol, p.URL, nil)
			if err != nil || len(ids) != 1 || ids[0] != "local:8b" {
				t.Fatalf("tags %v %v", ids, err)
			}
			reply, err := core.Generate(t.Context(), s.CurrentModel(nil), runtimeChatRequest("hi"))
			if err != nil || reply.Text != "hello" {
				t.Fatalf("chat %q %v", reply.Text, err)
			}
		})
	}
}

func TestOpenCodeGeminiOnBareOrigin(t *testing.T) {
	srv, probe := runtimeGeminiServer(t, "ok")
	p := runtimeProvider("second", ProtocolCompatible, srv.URL, true, runtimeModel("m", "gemini-local", false, nil, nil))
	p.Preset = "opencode-go"
	s := runtimeStore(t, runtimeDocument("m", p), map[string]string{p.ID: "offline-token"})
	r, err := core.Generate(t.Context(), s.CurrentModel(nil), runtimeChatRequest("hello"))
	if err != nil || r.Text != "ok" || probe.last().path != "/v1beta/models/gemini-local:generateContent" || probe.last().geminiKey != "offline-token" {
		t.Fatal(r.Text, err, probe.last().path)
	}
}

func TestPresetRedirectsAndCatalogURLsCannotChangeDestination(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	defer other.Close()
	for _, preset := range []string{"magpie", "opencode-go", "kimi-coding-plan"} {
		t.Run(preset, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == 1 {
					fmt.Fprintf(w, `{"data":[{"id":"gpt-test","native_endpoints":[%q],"url":%q,"route":"gemini"}]}`, other.URL+"/responses", other.URL)
					return
				}
				if n == 3 && (r.Method != http.MethodPost || preset != "kimi-coding-plan" && r.URL.Path != "/v1/responses") {
					t.Error(r.Method, r.URL.Path)
				}
				http.Redirect(w, r, other.URL+"/unexpected", http.StatusTemporaryRedirect)
			}))
			defer srv.Close()
			p := runtimeProvider("lab", ProtocolCompatible, srv.URL+"/v1", true)
			p.Preset = preset
			s := runtimeStore(t, runtimeDocument("", p), map[string]string{p.ID: "offline-token"})
			details, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, p.URL, preset, nil)
			if err != nil || len(details) != 1 {
				t.Fatal(details, err)
			}
			if _, err := s.Discover(t.Context(), p.ID, p.Protocol, p.URL, nil); !errors.Is(err, errDiscoveryRedirect) {
				t.Fatal(err)
			}
			m := runtimeModel("m", details[0].ID, false, nil, nil)
			m.Route = details[0].Route
			p.Models = []Model{m}
			runtimeSave(t, s, runtimeDocument("m", p))
			_, err = core.Generate(t.Context(), s.CurrentModel(nil), runtimeChatRequest("hi"))
			if err == nil || strings.Contains(err.Error(), "offline-token") || calls.Load() != 3 || reached.Load() != 0 {
				t.Fatalf("redirect or retry: %v, requests %d, foreign requests %d", err, calls.Load(), reached.Load())
			}
		})
	}
}

func TestMagpiePagedDetailsAndBinding(t *testing.T) {
	const credential = "offline-token"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/other/models" {
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Magpie-Drawers") != "" || r.Header.Get("X-OpenCode-Session") != "" {
				t.Error("connection leaked across paths")
			}
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+credential || r.Header.Get("X-Magpie-Drawers") != "1" {
			t.Error("incorrect catalog request")
		}
		switch r.URL.Query().Get("after") {
		case "":
			fmt.Fprint(w, `{"data":[{"id":"art","kind":"image"},{"id":"a","kind":"image"},{"id":"b","name":"first","tool_call":false}],"has_more":true,"last_id":"+/&next=example"}`)
		case "+/&next=example":
			fmt.Fprint(w, `{"data":[{"id":"b","name":"second"},{"id":"a","native_endpoints":["/responses"]}]}`)
		default:
			t.Error("invalid cursor escaping")
		}
	}))
	defer srv.Close()
	p := runtimeProvider("second", ProtocolCompatible, srv.URL+"/v1", true)
	p.Preset = "magpie"
	s := runtimeStore(t, runtimeDocument("", p), map[string]string{p.ID: credential})
	d, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, p.URL, p.Preset, nil)
	if err != nil || len(d) != 2 || d[0].ID != "b" || d[0].Name != "first" || d[0].Tools == nil || *d[0].Tools || d[1].ID != "a" || d[1].Route != "openai-responses" {
		t.Fatal(d, err)
	}
	ids, err := s.Discover(t.Context(), p.ID, p.Protocol, p.URL, nil)
	if err != nil || strings.Join(ids, ",") != "b,a" {
		t.Fatal(ids, err)
	}
	if _, err := s.Discover(t.Context(), p.ID, p.Protocol, srv.URL+"/other", nil); err != nil {
		t.Fatal(err)
	}
	for _, preset := range []string{"unknown", "anthropic", "ollama"} {
		if _, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, p.URL, preset, key(credential)); !errors.Is(err, ErrProtocolUnsupported) {
			t.Error(err)
		}
	}
	for _, secret := range []*string{nil, key(""), key("replacement")} {
		if _, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, srv.URL+"/other", p.Preset, secret); !errors.Is(err, ErrConflict) {
			t.Errorf("stale preset: %v", err)
		}
	}
	if _, err := s.DiscoverDetails(t.Context(), p.ID, p.Protocol, p.URL, "opencode-go", nil); !errors.Is(err, ErrConflict) {
		t.Errorf("changed preset: %v", err)
	}
	if calls.Load() != 5 {
		t.Error("unexpected request count", calls.Load())
	}
}

func TestCatalogDoesNotReturnCredentialsOrPutThemInCursors(t *testing.T) {
	const secret = "offline-token"
	for _, tc := range []struct {
		body string
		want error
	}{
		{`{"data":[{"id":"m","name":"Bearer offline-token"}]}`, errDiscoveryShape},
		{`{"data":[{"id":"offline-token"}]}`, errDiscoveryShape},
		{`{"data":[],"has_more":true,"last_id":"offline-token"}`, errDiscoveryCursor},
		{strings.Repeat(" ", discoveryBodyLimit+1), errDiscoveryLarge},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				t.Error("credential in URL")
			}
			fmt.Fprint(w, tc.body)
		}))
		var s *Store
		got, err := s.DiscoverDetails(t.Context(), "", ProtocolCompatible, srv.URL, "magpie", key(secret))
		srv.Close()
		if got != nil || !errors.Is(err, tc.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("untrusted catalog: %v, %v", got, err)
		}
	}
}
