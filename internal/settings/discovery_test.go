package settings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A provider whose catalog spans pages must be walked to the end, with the
// cursor each protocol expects.
func TestDiscoverWalksOpenAICompatiblePages(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.URL.Query().Get("after") {
		case "":
			fmt.Fprint(w, `{"data":[{"id":"m1"},{"id":"m2"}],"has_more":true,"last_id":"m2"}`)
		case "m2":
			fmt.Fprint(w, `{"data":[{"id":"m2"},{"id":"m3"}]}`)
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("after"))
		}
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/v1"
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, endpoint, true)),
		map[string]string{"lab": "key-1"})

	ids, err := store.Discover(t.Context(), "lab", ProtocolCompatible, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "m1,m2,m3" {
		t.Fatalf("catalog was not merged across pages: %v", ids)
	}
	if probe.count() != 2 {
		t.Fatalf("expected two pages, got %d", probe.count())
	}
	for _, entry := range probe.all() {
		if entry.auth != "Bearer key-1" {
			t.Fatalf("stored credential was not used: %+v", entry)
		}
	}
}

func TestDiscoverWalksAnthropicPages(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.URL.Query().Get("after_id") {
		case "":
			fmt.Fprint(w, `{"data":[{"id":"claude-a"}],"has_more":true,"last_id":"claude-a"}`)
		case "claude-a":
			fmt.Fprint(w, `{"data":[{"id":"claude-b"}],"has_more":false}`)
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("after_id"))
		}
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/v1"
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("claude", ProtocolAnthropic, endpoint, true)),
		map[string]string{"claude": "key-2"})

	ids, err := store.Discover(t.Context(), "claude", ProtocolAnthropic, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "claude-a,claude-b" {
		t.Fatalf("catalog was not merged across pages: %v", ids)
	}
	for _, entry := range probe.all() {
		if entry.apiKey != "key-2" || entry.auth != "" {
			t.Fatalf("anthropic authentication: %+v", entry)
		}
	}
}

func TestDiscoverWalksGeminiPages(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		if r.URL.Path != "/v1beta/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		switch r.URL.Query().Get("pageToken") {
		case "":
			fmt.Fprint(w, `{"models":[{"name":"models/gemini-a"}],"nextPageToken":"page-2"}`)
		case "page-2":
			fmt.Fprint(w, `{"models":[{"name":"models/gemini-b"}]}`)
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("pageToken"))
		}
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/v1beta"
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("google", ProtocolGemini, endpoint, true)),
		map[string]string{"google": "key-3"})

	ids, err := store.Discover(t.Context(), "google", ProtocolGemini, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "gemini-a,gemini-b" {
		t.Fatalf("gemini catalog: %v", ids)
	}
	for _, entry := range probe.all() {
		if entry.geminiKey != "key-3" || entry.auth != "" {
			t.Fatalf("gemini authentication: %+v", entry)
		}
	}
}

func TestDiscoverOllamaTagsWithoutCredential(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		if r.URL.Path != "/api/tags" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"models":[{"name":"qwen3:latest"},{"model":"llama3"}]}`)
	}))
	t.Cleanup(server.Close)
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("box", ProtocolOllama, server.URL, true)), nil)

	ids, err := store.Discover(t.Context(), "box", ProtocolOllama, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "qwen3:latest,llama3" {
		t.Fatalf("ollama catalog: %v", ids)
	}
	if entry := probe.last(); entry.auth != "" || entry.apiKey != "" || entry.geminiKey != "" {
		t.Fatalf("local discovery carried a credential: %+v", entry)
	}
}

// A saved credential is released only for the same provider, protocol and
// endpoint. Changing any of the three leaves discovery unauthenticated instead
// of sending the old key somewhere new.
func TestDiscoverUsesAStoredCredentialOnlyForTheSameBinding(t *testing.T) {
	probe := &runtimeProbe{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.record(r)
		fmt.Fprint(w, `{"data":[{"id":"m1"}]}`)
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/v1"
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, endpoint, true)),
		map[string]string{"lab": "key-1"})

	cases := []struct {
		name     string
		provider string
		protocol string
		url      string
		secret   *string
		want     string
	}{
		{"saved credential", "lab", ProtocolCompatible, endpoint, nil, "Bearer key-1"},
		{"same endpoint without trailing slash", "lab", ProtocolCompatible, endpoint + "/", nil, "Bearer key-1"},
		{"endpoint changed", "lab", ProtocolCompatible, server.URL + "/v2", nil, ""},
		{"another host", "lab", ProtocolCompatible, strings.Replace(endpoint, "127.0.0.1", "localhost", 1), nil, ""},
		{"another provider", "other", ProtocolCompatible, endpoint, nil, ""},
		{"another protocol", "lab", ProtocolOpenAI, endpoint, nil, ""},
		{"explicit empty secret", "lab", ProtocolCompatible, endpoint, key(""), ""},
		{"explicit secret", "lab", ProtocolCompatible, endpoint, key("fresh"), "Bearer fresh"},
		{"no provider id", "", ProtocolCompatible, endpoint, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe.reset()
			if _, err := store.Discover(t.Context(), tc.provider, tc.protocol, tc.url, tc.secret); err != nil {
				t.Fatal(err)
			}
			if got := probe.last().auth; got != tc.want {
				t.Fatalf("sent %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNormalizeEndpointRules(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://api.example.com/v1", "https://api.example.com/v1"},
		{"HTTPS://api.example.com/v1/", "https://api.example.com/v1"},
		{"https://api.example.com", "https://api.example.com"},
		{"http://127.0.0.1:11434", "http://127.0.0.1:11434"},
		{"http://localhost:8080/v1/", "http://localhost:8080/v1"},
		{"http://[::1]:8080/v1", "http://[::1]:8080/v1"},
		{"  https://api.example.com/v1  ", "https://api.example.com/v1"},
	}
	for _, tc := range cases {
		got, err := normalizeEndpoint(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("normalizeEndpoint(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
		}
	}
	rejected := []string{
		"",
		"api.example.com/v1",
		"ftp://api.example.com/v1",
		"http://api.example.com/v1",
		"http://localhost.example.com/v1",
		"https://someone@api.example.com/v1",
		"https://api.example.com/v1?key=1",
		"https://api.example.com/v1?",
		"https://api.example.com/v1#fragment",
		"https://api.example.com/v1\\escape",
		"https://api.example.com/v1 with space",
		"https:///v1",
	}
	for _, raw := range rejected {
		if got, err := normalizeEndpoint(raw); !errors.Is(err, ErrEndpoint) {
			t.Errorf("normalizeEndpoint(%q) = %q, %v; want a rejected endpoint", raw, got, err)
		}
	}
}

// Discovery never runs on its own: a refused endpoint fails before any request
// is made, and the message never repeats the URL or a credential.
func TestDiscoverRefusesUnsafeEndpoints(t *testing.T) {
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, "https://api.example.com/v1", true)),
		map[string]string{"lab": "key-1"})
	for _, endpoint := range []string{
		"http://api.example.com/v1",
		"https://someone@api.example.com/v1",
		"https://api.example.com/v1?key=key-1",
		"https://api.example.com/v1#key-1",
	} {
		_, err := store.Discover(t.Context(), "lab", ProtocolCompatible, endpoint, nil)
		if !errors.Is(err, ErrEndpoint) {
			t.Fatalf("endpoint %q: %v", endpoint, err)
		}
		if strings.Contains(err.Error(), "key-1") {
			t.Fatalf("error echoed a credential: %v", err)
		}
	}
	if _, err := store.Discover(t.Context(), "lab", "unknown", "https://api.example.com/v1", nil); !errors.Is(err, ErrProtocolUnsupported) {
		t.Fatalf("unknown protocol was accepted: %v", err)
	}
}

// A redirect is refused before a second request: the credential must not follow
// the provider's new target.
func TestDiscoverRefusesRedirects(t *testing.T) {
	var reached atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		fmt.Fprint(w, `{"data":[{"id":"m1"}]}`)
	}))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/v1/models", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, redirector.URL+"/v1", true)),
		map[string]string{"lab": "key-1"})

	ids, err := store.Discover(t.Context(), "lab", ProtocolCompatible, redirector.URL+"/v1", nil)
	if !errors.Is(err, errDiscoveryRedirect) {
		t.Fatalf("redirect was followed: %v %v", ids, err)
	}
	if reached.Load() != 0 {
		t.Fatalf("the redirect target was contacted %d times", reached.Load())
	}
	if strings.Contains(err.Error(), "key-1") || strings.Contains(err.Error(), redirector.URL) {
		t.Fatalf("error leaked detail: %v", err)
	}
}

// Provider failures become this package's own messages: the response body of a
// refusing provider may repeat the credential or describe the host, so it is
// never echoed.
func TestDiscoverSanitizesProviderFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"unauthorized", http.StatusUnauthorized, `{"error":"invalid key-1"}`, msgDiscoveryDenied},
		{"forbidden", http.StatusForbidden, `denied for key-1`, msgDiscoveryDenied},
		{"missing", http.StatusNotFound, `no route at 127.0.0.1 for key-1`, msgDiscoveryNotFound},
		{"server error", http.StatusInternalServerError, `panic key-1`, "获取失败（HTTP 500），请稍后重试。"},
		{"not json", http.StatusOK, `<html>login for key-1</html>`, msgDiscoveryJSON},
		{"wrong shape", http.StatusOK, `{"models":[]}`, msgDiscoveryShape},
		{"no cursor", http.StatusOK, `{"data":[{"id":"m1"}],"has_more":true}`, msgDiscoveryCursor},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(server.Close)
			store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL+"/v1", true)),
				map[string]string{"lab": "key-1"})
			ids, err := store.Discover(t.Context(), "lab", ProtocolCompatible, server.URL+"/v1", nil)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v %q, want %q", ids, err, tc.want)
			}
			if strings.Contains(err.Error(), "key-1") || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "panic") {
				t.Fatalf("error leaked provider text: %v", err)
			}
		})
	}
}

// A provider that keeps handing out a new cursor would keep the host busy
// forever, so the walk stops and reports it.
func TestDiscoverStopsOnARepeatingCursor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"m1"}],"has_more":true,"last_id":"same"}`)
	}))
	t.Cleanup(server.Close)
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL+"/v1", true)), nil)
	if _, err := store.Discover(t.Context(), "lab", ProtocolCompatible, server.URL+"/v1", nil); !errors.Is(err, errDiscoveryCursor) {
		t.Fatalf("repeating cursor was not reported: %v", err)
	}
}

// Discovery runs only when asked, and a cancelled request ends it.
func TestDiscoverStopsWhenTheCallerCancels(t *testing.T) {
	var reached atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		fmt.Fprint(w, `{"data":[]}`)
	}))
	t.Cleanup(server.Close)
	store := runtimeStore(t, runtimeDocument("", runtimeProvider("lab", ProtocolCompatible, server.URL+"/v1", true)), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.Discover(ctx, "lab", ProtocolCompatible, server.URL+"/v1", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled discovery: %v", err)
	}
	if reached.Load() != 0 {
		t.Fatalf("a cancelled discovery still called the provider %d times", reached.Load())
	}
}
