package workbench

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestMicrophoneRequiresDesktopAndConfiguredService(t *testing.T) {
	h, p := probeHost(t, false)
	q := object{"op": "captureAudio", "adapterID": "deepseek", "key": "main-only"}
	p.fail(q, http.StatusForbidden, "未开放")
	var calls int
	h.captureAudio = func(ctx context.Context, key string, write func([]byte) error) error {
		calls++
		return os.ErrPermission
	}
	p.fail(q, http.StatusConflict, "设置")
	doc := settings.DefaultDocument()
	doc.Preferences.ASRAdapter = "deepseek"
	p.ok(object{"op": "settingsSave", "version": 0, "document": doc})
	p.fail(q, http.StatusConflict, "凭据")
	p.ok(object{"op": "settingsSave", "version": 1, "document": doc, "secrets": object{"asr:deepseek": "offline-test"}})
	p.fail(object{"op": "captureAudio", "adapterID": "deepseek"}, http.StatusForbidden, "未开放")
	p.fail(object{"op": "captureAudio", "key": "main-only", "adapterID": "stale"}, http.StatusConflict, "设置")
	h.demo = true
	p.fail(q, http.StatusForbidden, "未开放")
	h.demo = false
	if calls != 0 {
		t.Fatal("microphone opened before checking the desktop and service")
	}
	p.fail(q, http.StatusForbidden, "Windows")
	h.captureAudio = func(context.Context, string, func([]byte) error) error { return os.ErrNotExist }
	p.fail(q, http.StatusConflict, "未找到麦克风")
	h.captureAudio = func(context.Context, string, func([]byte) error) error { return errors.New("private detail") }
	p.fail(q, http.StatusConflict, "无法录音")
}

func TestMicrophoneStopsWithConnectionAndBoundsPCM(t *testing.T) {
	h, p := probeHost(t, false)
	doc := settings.DefaultDocument()
	doc.Preferences.ASRAdapter = "deepseek"
	p.ok(object{"op": "settingsSave", "version": 0, "document": doc, "secrets": object{"asr:deepseek": "offline-test"}})
	stopped := make(chan struct{})
	h.captureAudio = func(ctx context.Context, key string, write func([]byte) error) error {
		defer close(stopped)
		if key != "main-only" {
			t.Error("missing window capability")
		}
		if err := write([]byte{0, 64, 0, 192}); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	// Verify that the first samples arrive while recording and that stopping
	// the browser request also stops the recorder inside the host.
	server := httptest.NewServer(p.p)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/workbench",
		strings.NewReader(`{"op":"captureAudio","key":"main-only","adapterID":"deepseek"}`))
	if err != nil {
		t.Fatal(err)
	}
	authorize(r, p.p.host, p.p.token)
	res, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var part object
	if res.Header.Get("Content-Type") != "application/x-ndjson" || json.NewDecoder(res.Body).Decode(&part) != nil ||
		!reflect.DeepEqual(part, object{"pcm": "AEAAwA=="}) {
		t.Fatal("invalid capture response")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("connection closed but microphone still active")
	}

	h.captureAudio = func(ctx context.Context, key string, write func([]byte) error) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 120*time.Second || time.Until(deadline) > maxCaptureSeconds*time.Second {
			t.Fatal("capture deadline must outlast a single recognition request and remain bounded")
		}
		// Cross both the provider's per-file duration and the host's upload limit
		// without restarting capture. The final packet straddles the local cap.
		packet := make([]byte, 6402)
		for sent := 0; sent <= maxCaptureSeconds*32000; sent += len(packet) {
			if err := write(packet); err != nil {
				return err
			}
		}
		return errors.New("capture exceeded local limit")
	}
	var n int
	var done bool
	err = h.microphone(t.Context(), request{AdapterID: "deepseek", Key: "main-only"}, func(part object) error {
		if part["done"] == true {
			done = true
		} else {
			n += len(part["pcm"].([]byte))
		}
		return nil
	})
	if err != nil || !done || n != maxCaptureSeconds*32000 || n <= settings.MaxRecordingBytes {
		t.Fatalf("capture: done=%v, bytes=%d, error=%v", done, n, err)
	}
}

func mediaHost(t *testing.T, handler http.HandlerFunc) *host {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doc := settings.DefaultDocument()
	doc.Preferences.ASRAdapter, doc.Preferences.TTS = "deepseek", "read"
	doc.Preferences.VoiceID, doc.Preferences.Rate = "test-voice", "1.25×"
	doc.Catalog.EmbeddingModel = "search"
	doc.Catalog.Providers = []settings.Provider{{
		ID: "local", Name: "Local", Protocol: settings.ProtocolCompatible, URL: server.URL + "/proxy/v1/", Enabled: true,
		Models: []settings.Model{
			{ID: "read", Request: "text-to-speech", Kind: settings.KindTTS, Enabled: true},
			{ID: "search", Request: "vector", Kind: settings.KindEmbedding, Enabled: true},
			{ID: "other", Request: "other-vector", Kind: settings.KindEmbedding, Enabled: true},
		},
	}}
	doc.Memories = []settings.Note{
		{ID: "private", Scope: "Work-2", Body: "private project"},
		{ID: "a", Scope: "Work", Body: "first"},
		{ID: "bot", Scope: "全局 Bot", Body: "private bot"},
		{ID: "b", Scope: "Work", Body: "second"},
	}
	if _, err := store.Save(0, doc, map[string]string{"local": "local-test-secret"}); err != nil {
		t.Fatal(err)
	}
	return &host{settings: store}
}

// PCM mono, 16-bit, 16 kHz.
func mediaWAV(size int) []byte {
	b := make([]byte, size)
	copy(b, "RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00")
	binary.LittleEndian.PutUint32(b[4:], uint32(size-8))
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 32000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(size-44))
	return b
}

func TestMediaSpeechActions(t *testing.T) {
	text := strings.Repeat("音🎵", 2000)
	mp3 := []byte("ID3\x04\x00\x00\x00\x00\x00\x00")
	var calls atomic.Int32
	h := mediaHost(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer local-test-secret" || r.URL.RawQuery != "" {
			t.Error("unexpected authentication, method or query")
		}
		switch r.URL.Path {
		case "/proxy/v1/audio/speech":
			var body object
			want := object{"model": "text-to-speech", "input": text, "voice": "test-voice", "speed": 1.25, "response_format": "mp3"}
			if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, want) {
				t.Error("incorrect synthesis payload")
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Write(mp3)
		default:
			t.Errorf("unknown operation %q", r.URL.Path)
		}
	})
	got, err := h.media(t.Context(), request{Op: "speak", ModelID: "read", Text: text})
	if err != nil || !reflect.DeepEqual(got, object{"audio": base64.StdEncoding.EncodeToString(mp3), "mime": "audio/mpeg"}) || calls.Load() != 1 {
		t.Fatalf("speak = %v, %v, calls = %d", got, err, calls.Load())
	}
}

func TestMediaRejectsAmbiguousScope(t *testing.T) {
	owner, window := probeHost(t, false)
	for _, name := range []string{"Work", "Work", "全局 Bot"} {
		window.ok(object{"op": "open", "root": t.TempDir(), "name": name})
	}
	h := mediaHost(t, func(http.ResponseWriter, *http.Request) { t.Error("ambiguous notes were sent") })
	h.manager = owner.manager
	for _, name := range []string{"Work", "全局 Bot"} {
		q := request{Op: "memorySearch", Name: name, Text: "needle", ModelID: "search"}
		if got, err := h.media(t.Context(), q); got != nil || !errors.Is(err, core.ErrInvalid) {
			t.Errorf("ambiguous scope = %v, %v", got, err)
		}
	}
}

func TestMediaMemorySearchUsesOneSnapshot(t *testing.T) {
	var calls atomic.Int32
	stores := make(chan *settings.Store, 1)
	h := mediaHost(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body object
		want := object{"model": "vector", "encoding_format": "float", "input": []any{"needle", "first", "second"}}
		if r.Method != "POST" || r.URL.RequestURI() != "/proxy/v1/embeddings" || r.Header.Get("Authorization") != "Bearer local-test-secret" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, want) {
			t.Error("embedding request must contain only the query and exact-scope bodies")
		}
		// A save is allowed while the network call is in progress. The old
		// result must still carry the version the request actually used.
		store, ok := <-stores
		if !ok {
			t.Error("unexpected second embedding request")
			return
		}
		snap := store.Snapshot()
		snap.Document.Catalog.EmbeddingModel = "other"
		snap.Document.Memories = nil
		if _, err := store.Save(snap.Version, snap.Document, nil); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"data":[{"index":2,"embedding":[1,0]},{"index":0,"embedding":[2,0]},{"index":1,"embedding":[5,10]}]}`)
	})
	stores <- h.store()
	close(stores)
	q := request{Op: "memorySearch", ModelID: "search", Name: "Work", Text: "needle"}
	q.Document.Memories = []settings.Note{{ID: "injected", Scope: "Work", Body: "unsaved"}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := h.media(ctx, q)
	if err != nil || !reflect.DeepEqual(got, object{"ids": []string{"b", "a"}, "version": int64(1)}) {
		t.Fatalf("search = %v, %v", got, err)
	}
	if out, err := h.media(ctx, q); out != nil || !errors.Is(err, settings.ErrConflict) || calls.Load() != 1 {
		t.Fatalf("stale selection = %v, %v, calls = %d", out, err, calls.Load())
	}
}

func TestMediaRejectsBeforeNetwork(t *testing.T) {
	h := mediaHost(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected provider call") })
	asr := request{Op: "transcribe", AdapterID: "deepseek", Text: base64.StdEncoding.EncodeToString(mediaWAV(48)), Action: "audio/wav"}
	tts := request{Op: "speak", ModelID: "read", Text: "text"}
	search := request{Op: "memorySearch", ModelID: "search", Name: "Work", Text: "query"}
	reject := func(ctx context.Context, target *host, q request, want error) {
		t.Helper()
		if out, err := target.media(ctx, q); out != nil || !errors.Is(err, want) {
			t.Errorf("%s = %v, %v, want %v", q.Op, out, err, want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, q := range []request{asr, tts, search} {
		reject(ctx, h, q, context.Canceled)
		reject(t.Context(), &host{demo: true, settings: h.store()}, q, core.ErrDenied)
		reject(t.Context(), &host{}, q, errSettings)
		for _, id := range []string{"", "other", " " + q.ModelID + q.AdapterID} {
			if q.Op == "transcribe" {
				q.AdapterID = id
			} else {
				q.ModelID = id
			}
			reject(t.Context(), h, q, settings.ErrConflict)
		}
	}
	// Both sizes have the same encoded length. Use a valid WAV at each size
	// so that rejecting the larger one actually depends on the binary limit.
	oversize := base64.StdEncoding.EncodeToString(mediaWAV((4 << 20) + 2))
	if len(oversize) != base64.StdEncoding.EncodedLen(4<<20) {
		t.Fatal("invalid base64 boundary fixture")
	}
	for _, text := range []string{"", "data:audio/wav;base64," + asr.Text, "@@@", "AB==", asr.Text + "\r\n", oversize, strings.Repeat("A", 6<<20)} {
		q := asr
		q.Text = text
		reject(t.Context(), h, q, core.ErrInvalid)
	}
	for _, action := range []string{"", "text/html", "video/webm", "audio/wav\r\nX: test"} {
		q := asr
		q.Action = action
		reject(t.Context(), h, q, core.ErrInvalid)
	}
	for _, text := range []string{"  ", strings.Repeat("字", 4001)} {
		tts.Text = text
		reject(t.Context(), h, tts, core.ErrInvalid)
	}
	for _, name := range []string{"", " ", " Work", "Work "} {
		q := search
		q.Name = name
		reject(t.Context(), h, q, core.ErrInvalid)
	}
	for _, name := range []string{"work", "Wor", "*"} {
		q := search
		q.Name = name
		if got, err := h.media(t.Context(), q); err != nil || !reflect.DeepEqual(got, object{"ids": []string{}, "version": int64(1)}) {
			t.Errorf("empty scope result = %v, %v", got, err)
		}
	}
	for _, text := range []string{"", " \n", strings.Repeat("音", 513)} {
		search.Text = text
		reject(t.Context(), h, search, core.ErrInvalid)
	}
	reject(t.Context(), h, request{Op: "unknown"}, core.ErrInvalid)
}
