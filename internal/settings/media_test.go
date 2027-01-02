package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

func mediaDocument(endpoint string) Document {
	doc := runtimeDocument("", runtimeProvider("local", ProtocolOpenAI, endpoint, true,
		Model{ID: "tts", Request: "synthesize", Kind: KindTTS, Enabled: true},
		Model{ID: "vectors", Request: "embed", Kind: KindEmbedding, Enabled: true},
	))
	doc.Preferences.TTS = "tts"
	doc.Catalog.EmbeddingModel = "vectors"
	return doc
}

func TestMediaSelection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected provider call") }))
	defer server.Close()
	store := runtimeStore(t, mediaDocument(server.URL), nil)
	for _, tc := range []struct {
		name string
		edit func(*Provider)
		want error
	}{
		{"disabled provider", func(p *Provider) { p.Enabled = false }, ErrProviderDisabled},
		{"disabled model", func(p *Provider) { p.Models[0].Enabled = false }, ErrModelDisabled},
		{"wrong kind", func(p *Provider) { p.Models[0].Kind = KindChat }, ErrModelKind},
		{"missing model", func(p *Provider) { p.Models = nil }, ErrModelNotFound},
		{"protocol", func(p *Provider) { p.Protocol = ProtocolOllama }, ErrProtocolUnsupported},
		{"insecure", func(p *Provider) { p.URL = "http://provider.invalid" }, ErrEndpoint},
		{"missing credential", func(p *Provider) { p.URL = "https://provider.invalid" }, ErrCredentialMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := store.Snapshot()
			tc.edit(&snap.Document.Catalog.Providers[0])
			if _, err := store.mediaModel(snap, "tts", KindTTS); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
	doc := mediaDocument(server.URL)
	doc.Preferences.TTS, doc.Catalog.EmbeddingModel = "vectors", "tts"
	runtimeSave(t, store, doc)
	if _, err := store.Speak(t.Context(), "vectors", "hello"); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
	if _, err := store.Transcribe(t.Context(), "deepseek", []byte("audio")); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
	if _, _, err := store.SearchMemories(t.Context(), "tts", "scope", "text"); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
}

func TestMediaCredentialBindingAndRedirect(t *testing.T) {
	var calls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" || r.URL.RequestURI() != "/v1/audio/speech" {
			t.Error("wrong path or credential crossed endpoints")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		io.WriteString(w, "ID3")
	}))
	defer target.Close()
	from := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer saved-credential" {
			t.Error("credential missing on original endpoint")
		}
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer from.Close()
	store := runtimeStore(t, mediaDocument(from.URL), map[string]string{"local": "saved-credential"})
	old := store.Snapshot()
	if out, err := store.Speak(t.Context(), "tts", "text"); !errors.Is(err, ErrMedia) || out != nil || calls.Load() != 0 {
		t.Fatalf("redirect reached target or leaked response, err = %v", err)
	}
	runtimeSave(t, store, mediaDocument(target.URL))
	if _, err := store.mediaModel(old, "tts", KindTTS); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale credential lookup = %v", err)
	}
	if _, err := store.Speak(t.Context(), "tts", "text"); err != nil || calls.Load() != 1 {
		t.Fatalf("new local endpoint = %v, calls = %d", err, calls.Load())
	}
}

func TestMediaSearchLimits(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		notes      int
		total      int
	}{
		{"count", "字", 32, 544},
		{"runes", strings.Repeat("🦆", 1200), 8, 8192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body struct{ Input []string }
				if r.URL.Path != "/v1/embeddings" || r.ContentLength > 64<<10 || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Input) != tc.notes+1 {
					t.Error("unexpected batch size or path")
					return
				}
				var rows []string
				total := 0
				for i, text := range body.Input {
					if utf8.RuneCountInString(text) > 1024 || strings.ContainsRune(text, utf8.RuneError) {
						t.Error("bad truncation")
					}
					total += utf8.RuneCountInString(text)
					rows = append(rows, fmt.Sprintf(`{"index":%d,"embedding":[1,0]}`, i))
				}
				if total != tc.total {
					t.Errorf("sent %d characters, want %d", total, tc.total)
				}
				fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
			}))
			defer server.Close()
			doc := mediaDocument(server.URL)
			var want []string
			for i := range 40 {
				id := fmt.Sprint(i)
				want = append(want, id)
				doc.Memories = append(doc.Memories, Note{ID: id, Scope: "same", Body: tc.text})
			}
			store := runtimeStore(t, doc, nil)
			ids, version, err := store.SearchMemories(t.Context(), "vectors", "same", strings.Repeat("问", 512))
			if err != nil || version != 1 || !slices.Equal(ids, want[:tc.notes]) || calls.Load() != 1 {
				t.Fatalf("ids = %v, version = %d, err = %v, calls = %d", ids, version, err, calls.Load())
			}
		})
	}
}

func TestMediaRejectsInvalidEmbeddings(t *testing.T) {
	for _, row := range []string{
		`{"index":0,"embedding":[0,1]}`, `{"index":-1,"embedding":[1,1]}`, `{"index":2,"embedding":[1,1]}`,
		`{"embedding":[1,2]}`, `{"index":1,"embedding":[1]}`, `{"index":1,"embedding":[0,0]}`,
		`{"index":1,"embedding":[1,1e500]}`, `{"index":1,"embedding":[1,null]}`, `null`,
		`{"index":1,"embedding":[0,1]},{"index":2,"embedding":[0,1]}`,
	} {
		data := []byte(`{"data":[{"index":0,"embedding":[1,0]},` + row + `]}`)
		if !errors.Is(rankMemories(data, []string{"a"}), ErrMedia) {
			t.Errorf("accepted %s", row)
		}
	}
}

func TestMediaFailuresAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input string }
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "audio/mpeg")
		switch body.Input {
		case "deny":
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, r.Header.Get("Authorization")+r.Host)
		case "echo":
			io.WriteString(w, r.Header.Get("Authorization"))
		case "address":
			io.WriteString(w, r.Host)
		case "large":
			w.Header().Set("Content-Length", fmt.Sprint(maxSpeechBytes+1))
			w.WriteHeader(http.StatusOK)
		case "cancel":
			w.(http.Flusher).Flush()
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
				t.Error("provider request was not canceled")
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"error":"diagnostic"}`)
		}
	}))
	defer server.Close()
	store := runtimeStore(t, mediaDocument(server.URL), map[string]string{"local": "saved-credential"})
	for _, text := range []string{"deny", "echo", "address", "large", "json"} {
		if out, err := store.Speak(ctx, "tts", text); out != nil || err != ErrMedia {
			t.Errorf("unsafe reply for %q, err = %v", text, err)
		}
	}
	go func() {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
		}
		cancel()
	}()
	if _, err := store.Speak(ctx, "tts", "cancel"); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled = %v", err)
	}
	if _, err := store.Speak(t.Context(), "tts", " "); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
}
