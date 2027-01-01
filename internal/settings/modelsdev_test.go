package settings

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
)

const devCatalogFixture = `{
  "deepseek":{"models":{
    "deepseek-flash":{"id":"deepseek-flash","tool_call":true,"reasoning":true,"modalities":{"input":["text","image"],"output":["text"]},"limit":{"context":131072,"output":8192},"reasoning_options":[{"type":"effort","values":["low","high"]}]},
    "opaque":{"tool_call":true,"reasoning":false,"canonical_model_id":"deepseek/opaque"},
    "disabled":{"tool_call":false}, "bad":{"tool_call":"true"}, "draw":{"tool_call":true,"modalities":{"output":["image"]}}
  }},
  "openrouter":{"models":{
    "deepseek-flash":{"tool_call":false,"limit":{"context":64000}},
    "opaque":{"tool_call":false,"canonical_model_id":"deepseek/opaque"},
    "openai/alias":{"tool_call":true,"reasoning":true,"limit":{"output":42}}
  }},
  "google":{"models":{"custom-google":{"tool_call":true,"modalities":{"input":["text","image/png"]}}}},
  "other":{"models":{"custom-google":{"tool_call":false},"gpt-5":{"tool_call":false,"reasoning":false,"limit":{"context":10001,"output":1234}}}}
}`

func TestModelsDevResolution(t *testing.T) {
	index := parseModelsDev([]byte(devCatalogFixture))
	if index == nil {
		t.Fatal("missing catalog")
	}
	for _, tc := range []struct {
		preset, id string
		want       bool
	}{
		{"deepseek", "deepseek-flash", true}, {"openrouter", "deepseek-flash", false},
		{"", "auto/DEEPSEEK-FLASH", true}, {"", "group/deepseek/opaque", true},
		{"openrouter", "openai/alias", true}, {"gemini", "custom-google", true},
		{"", "gpt-5", false}, {"magpie", "disabled", false},
	} {
		d, ok := modelDetail(app.Provider{Preset: tc.preset, Protocol: "openai-compatible"}, tc.id, nil, index)
		if !ok || d.ID != tc.id || d.Tools == nil || *d.Tools != tc.want {
			t.Errorf("%+v: %+v", tc, d)
		}
	}
	for _, id := range []string{"unknown", "bad", "draw", "custom-google", "deepseek-r1-distill-qwen", "opaque-not-a-prefix"} {
		d, _ := modelDetail(app.Provider{}, id, nil, index)
		if d.Tools != nil {
			t.Fatalf("incorrect inference for %s", id)
		}
	}
	p := app.Provider{Preset: "deepseek", Protocol: "openai-compatible"}
	d, _ := modelDetail(p, "deepseek-flash", modelFields{"tool_call": false, "vision": false, "context_length": float64(4000)}, index)
	if d.Tools == nil || *d.Tools || d.Vision == nil || *d.Vision || d.Context == nil || *d.Context != 4000 || d.Output != nil || !slices.Equal(d.ReasoningLevels, []string{"low", "high"}) {
		t.Fatalf("provider fields or token bounds lost: %+v", d)
	}
	d, _ = modelDetail(p, "deepseek-flash", modelFields{"reasoning": false, "max_output_tokens": float64(512)}, index)
	if d.Reasoning == nil || *d.Reasoning || len(d.ReasoningLevels) != 0 || d.Output == nil || *d.Output != 512 || d.Vision == nil || !*d.Vision {
		t.Fatalf("wrong field priority: %+v", d)
	}
	*d.Vision = false
	if !*index.lookup(p, "deepseek-flash").Vision {
		t.Fatal("mutable alias into cached facts")
	}
}

type catalogTransport func(*http.Request) (*http.Response, error)

func (fn catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestModelsDevEmbedded(t *testing.T) {
	idx := bundledModelsDev()
	if idx == nil || len(idx.providers) < 100 || len(idx.aliases) < 1000 {
		t.Fatal("missing or incomplete models.dev seed")
	}
	// These limits and levels are not part of the name-based fallback.
	s := openStore(t, t.TempDir())
	for _, id := range []string{"deepseek-flash", "deepseek-v4-pro"} {
		d, err := s.ModelHints(t.Context(), "", ProtocolCompatible, "https://api.deepseek.com/v1", "deepseek", id)
		if err != nil || d.Tools == nil || !*d.Tools || d.Context == nil || *d.Context <= 0 || d.Output == nil || !slices.Contains(d.ReasoningLevels, "high") {
			t.Fatalf("offline hints for %s: %+v, %v", id, d, err)
		}
	}
	c := newModelsDevCache(t.TempDir())
	if err := os.WriteFile(c.file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if c.loadDisk() != 0 || c.get(t.Context()) != idx {
		t.Fatal("corrupt disk cache hid the embedded index")
	}
}

func TestModelsDevCacheAndDiscovery(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fictionalCredential {
			t.Error("missing provider credential")
		}
		io.WriteString(w, `{"data":[{"id":"deepseek-flash"},{"id":"disabled","tool_call":true},{"id":"private-name"}]}`)
	}))
	defer provider.Close()
	dir := t.TempDir()
	store := openStore(t, dir)
	store.modelsDev = newModelsDevCache(store.dir)
	started, release := make(chan struct{}), make(chan struct{})
	transport := catalogTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.String() != modelsDevURL || r.Body != nil || len(r.Header) != 2 || r.Header.Get("Accept") != "application/json" || r.UserAgent() != "QuailHarness" {
			t.Error("unexpected public request")
		}
		close(started)
		<-release
		return &http.Response{StatusCode: 200, Header: http.Header{"Etag": {"test-version"}}, Body: io.NopCloser(strings.NewReader(devCatalogFixture))}, nil
	})
	store.modelsDev.client.Transport = transport
	var group sync.WaitGroup
	group.Go(func() { store.modelsDev.refresh(t.Context()) })
	<-started
	if store.modelsDev.get(t.Context()) != bundledModelsDev() {
		t.Error("missing seed during first download")
	}
	close(release)
	group.Wait()
	for range 8 {
		group.Go(func() {
			d, err := store.ModelHints(t.Context(), "", ProtocolCompatible, provider.URL, "deepseek", "deepseek-flash")
			if err != nil || d.Context == nil || *d.Context != 131072 || d.Tools == nil || !*d.Tools {
				t.Errorf("manual hints: %+v %v", d, err)
			}
		})
	}
	group.Wait()
	credential := fictionalCredential
	list, err := store.DiscoverDetails(t.Context(), "", ProtocolCompatible, provider.URL, "deepseek", &credential)
	if err != nil || len(list) != 3 || list[0].Context == nil || *list[0].Context != 131072 || !*list[1].Tools || list[2].Tools != nil || calls.Load() != 1 {
		t.Fatalf("discovery: %+v, %v, public requests %d", list, err, calls.Load())
	}
	if store.Snapshot().Version != 0 {
		t.Fatal("lookup changed user preferences")
	}
	c := store.modelsDev
	before := c.get(t.Context())
	c.client.Transport = catalogTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("If-None-Match") != "test-version" {
			t.Error("missing conditional request")
		}
		return &http.Response{StatusCode: 304, Body: http.NoBody}, nil
	})
	c.refresh(t.Context())
	if c.get(t.Context()) != before {
		t.Fatal("304 should keep the same index")
	}
	reopened := newModelsDevCache(store.dir)
	if remaining := reopened.loadDisk(); remaining <= 0 || remaining > 10*time.Minute || reopened.index.Load() == nil {
		t.Fatal("fresh disk cache was ignored")
	}
	past := time.Now().Add(-11 * time.Minute)
	if err := os.Chtimes(c.file, past, past); err != nil {
		t.Fatal(err)
	}
	stale := newModelsDevCache(store.dir)
	if stale.loadDisk() != 0 || stale.index.Load() == nil {
		t.Fatal("stale cache must remain available until refreshed")
	}
	before = stale.get(t.Context())
	stale.client.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"error":true}`))}, nil
	})
	stale.refresh(t.Context())
	data, err := os.ReadFile(stale.file)
	if err != nil || string(data) != devCatalogFixture || stale.get(t.Context()) != before || calls.Load() != 2 {
		t.Fatal("invalid response replaced valid cache")
	}
}

func TestModelsDevFailures(t *testing.T) {
	for _, status := range []int{0, 302, 404, 413, 200} {
		s := openStore(t, t.TempDir())
		s.modelsDev = newModelsDevCache(s.dir)
		var calls atomic.Int32
		s.modelsDev.client.Transport = catalogTransport(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			if status == 0 {
				return nil, errors.New("offline")
			}
			resp := &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://other.invalid"}}, Body: io.NopCloser(strings.NewReader("{"))}
			if status == 413 {
				resp.StatusCode, resp.ContentLength = 200, modelsDevLimit+1
			}
			return resp, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if s.modelsDev.get(ctx) != nil || calls.Load() != 0 {
			t.Fatal("canceled lookup made a request")
		}
		s.modelsDev.refresh(t.Context())
		if s.modelsDev.index.Load() != nil || s.modelsDev.get(t.Context()) != bundledModelsDev() {
			t.Fatal("failure replaced seed")
		}
		for range 2 {
			d, err := s.ModelHints(t.Context(), "", ProtocolCompatible, "https://example.invalid", "", "auto/deepseek-v4.1-flash")
			if err != nil || d.Tools == nil || !*d.Tools || calls.Load() != 1 {
				t.Fatalf("fallback status %d: %+v %v, attempts %d", status, d, err, calls.Load())
			}
		}
	}
}

// Explicit smoke test downloads only the public catalog into a disposable directory.
func TestModelsDevLive(t *testing.T) {
	if os.Getenv("QH_MODELS_DEV_LIVE") != "1" {
		t.Skip("set QH_MODELS_DEV_LIVE=1 to exercise the public catalog")
	}
	c := newModelsDevCache(t.TempDir())
	start := time.Now()
	c.client.Transport = catalogTransport(func(req *http.Request) (*http.Response, error) {
		res, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Logf("catalog connection failed after %v (%T)", time.Since(start), err)
		} else {
			t.Logf("catalog response %s %d after %v, gzip=%t, length=%d", res.Proto, res.StatusCode, time.Since(start), res.Uncompressed, res.ContentLength)
		}
		return res, err
	})
	c.refresh(t.Context())
	idx := c.index.Load()
	if idx == nil {
		t.Fatal("public catalog unavailable")
	}
	t.Logf("%d providers, %d aliases", len(idx.providers), len(idx.aliases))
	var matched bool
	for _, id := range []string{"deepseek-flash", "deepseek-v4-pro", "gpt-5", "gemini-2.5-pro"} {
		d := idx.lookup(app.Provider{}, id)
		if d.Tools != nil && d.Context != nil {
			matched = true
			t.Logf("%s tools=%t context=%d levels=%v", id, *d.Tools, *d.Context, d.ReasoningLevels)
		}
	}
	if !matched {
		t.Fatal("no recognized models in live response")
	}
}
