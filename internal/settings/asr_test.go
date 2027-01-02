package settings

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/internal/asr"
)

type asrTransport func(*http.Request) (*http.Response, error)

func (f asrTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestASRReusesOnlyTheBoundProviderCredential(t *testing.T) {
	d := asr.Lookup("deepseek").Descriptor()
	provider := runtimeProvider("account", ProtocolCompatible, "https://API.DEEPSEEK.COM/v1/", true)
	provider.Preset = "deepseek"
	doc := runtimeDocument("", provider)
	doc.Preferences.ASRAdapter = d.ID
	store := runtimeStore(t, doc, map[string]string{provider.ID: fictionalCredential})
	wav := []byte("RIFF&\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80>\x00\x00\x00}\x00\x00\x02\x00\x10\x00data\x02\x00\x00\x00\x01\x00")
	original := mediaClient
	client := *original
	mediaClient = &client
	t.Cleanup(func() { mediaClient = original })
	var want string
	calls := 0
	client.Transport = asrTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if want == "" || r.URL.String() != d.Endpoint || r.Header.Get("Authorization") != "Bearer "+want {
			t.Fatal("wrong recognition endpoint or key source")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"ok"}`))}, nil
	})
	check := func(key string) {
		t.Helper()
		want = key
		before := calls
		text, err := store.Transcribe(t.Context(), d.ID, wav)
		if key == "" {
			if !errors.Is(err, ErrCredentialMissing) || calls != before {
				t.Fatalf("expected missing credential without request, got %v", err)
			}
		} else if err != nil || text != "ok" || calls != before+1 {
			t.Fatalf("transcribe failed: %v", err)
		}
	}
	save := func(secrets map[string]string) {
		t.Helper()
		mustSave(t, store, store.Snapshot().Version, doc, secrets)
	}
	check(fictionalCredential)
	requireSecret(t, store, d.SecretKey(), "asr", d.Endpoint, "")
	save(map[string]string{provider.ID: "rotated-probe"})
	check("rotated-probe")
	save(map[string]string{d.SecretKey(): "voice-override"})
	check("voice-override")
	save(map[string]string{d.SecretKey(): ""})
	check("rotated-probe")
	doc.Catalog.Providers[0].Enabled = false
	save(nil)
	check("")
	doc.Catalog.Providers[0].Enabled = true
	save(map[string]string{provider.ID: ""})
	check("")
	doc.Catalog.Providers[0].URL = "https://proxy.invalid/v1"
	save(map[string]string{provider.ID: "proxy-probe"})
	check("")
	doc.Catalog.Providers[0].URL = "https://api.deepseek.com"
	save(nil)
	check("")
	doc.Catalog.Providers[0].Preset = ""
	save(map[string]string{provider.ID: fictionalCredential})
	check(fictionalCredential)
	provider.ID = "second"
	doc.Catalog.Providers = append(doc.Catalog.Providers, provider)
	save(map[string]string{provider.ID: "second-probe"})
	check("")
	save(map[string]string{d.SecretKey(): "voice-override"})
	check("voice-override")
}

func TestASRDoesNotDependOnModelCatalog(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	doc := DefaultDocument()
	d := asr.Lookup("deepseek").Descriptor()
	doc.Preferences.ASRAdapter = d.ID
	if _, err := s.Save(0, doc, map[string]string{"asr:unknown": fictionalCredential}); err == nil {
		t.Fatal("accepted an unregistered credential")
	}
	saved := mustSave(t, s, 0, doc, map[string]string{d.SecretKey(): fictionalCredential})
	raw, err := json.Marshal(saved)
	if err != nil || bytes.Contains(raw, []byte(fictionalCredential)) || !slices.Contains(saved.Configured, d.SecretKey()) || len(saved.Document.Catalog.Providers) != 0 {
		t.Fatal("ASR must have its own private credential without adding a model or a provider")
	}
	requireSecret(t, s, d.SecretKey(), "asr", d.Endpoint, fictionalCredential)
	requireSecret(t, s, d.SecretKey(), "asr", "https://other.invalid", "")
	requireSecret(t, s, d.SecretKey(), ProtocolOpenAI, d.Endpoint, "")
	if !s.SecretsEphemeral() {
		s = openStore(t, dir)
		requireSecret(t, s, d.SecretKey(), "asr", d.Endpoint, fictionalCredential)
	}
	original := mediaClient
	client := *original
	mediaClient = &client
	t.Cleanup(func() { mediaClient = original })
	calls := 0
	client.Transport = asrTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != d.Endpoint || r.Header.Get("Authorization") != "Bearer "+fictionalCredential {
			t.Fatal("incorrect adapter selection or credential")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":"识别结果"}`))}, nil
	})
	// The capture boundary admits exactly 120 seconds, down to one sample.
	wav := make([]byte, 44+32000*120)
	copy(wav, "RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00")
	le := binary.LittleEndian
	le.PutUint32(wav[4:], uint32(len(wav)-8))
	le.PutUint32(wav[24:], 16000)
	le.PutUint32(wav[28:], 32000)
	le.PutUint16(wav[32:], 2)
	le.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	le.PutUint32(wav[40:], uint32(len(wav)-44))
	wav[44] = 10
	if text, err := s.Transcribe(t.Context(), d.ID, wav); err != nil || text != "识别结果" {
		t.Fatalf("transcription: %v", err)
	}
	check := func(id string, recording []byte, want error) {
		t.Helper()
		if text, err := s.Transcribe(t.Context(), id, recording); text != "" || !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
	check("other", wav, ErrConflict)
	check(d.ID, wav[:43], asr.ErrRecording)
	tooLong := append(bytes.Clone(wav), 0, 0)
	le.PutUint32(tooLong[4:], uint32(len(tooLong)-8))
	le.PutUint32(tooLong[40:], uint32(len(tooLong)-44))
	check(d.ID, tooLong, asr.ErrRecording)
	for _, offset := range []int{0, 4, 8, 16, 20, 22, 24, 28, 32, 34, 36, 40} {
		wav[offset] ^= 1
		check(d.ID, wav, asr.ErrRecording)
		wav[offset] ^= 1
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Transcribe(ctx, d.ID, wav); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	doc.Preferences.ASRAdapter = ""
	mustSave(t, s, 1, doc, nil)
	check(d.ID, wav, ErrNotConfigured)
	doc.Preferences.ASRAdapter = d.ID
	mustSave(t, s, 2, doc, map[string]string{d.SecretKey(): ""})
	check(d.ID, wav, ErrCredentialMissing)
	if calls != 1 {
		t.Fatalf("unexpected calls: %d", calls)
	}
}
