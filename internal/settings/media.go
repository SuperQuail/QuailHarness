package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/asr"
	"github.com/superquail/quailharness/internal/providerhttp"
)

const (
	// MaxRecordingBytes bounds the decoded recording, before multipart framing.
	MaxRecordingBytes = 4 << 20
	maxSpeechRunes    = 4000
	maxSearchRunes    = 512
	maxSearchNotes    = 32
	maxNoteRunes      = 1024
	maxEmbeddingRunes = 8192 // includes the query
	maxMediaJSON      = 64 << 10
	maxSpeechBytes    = 16 << 20
	maxEmbeddingBytes = 4 << 20
)

// ErrMedia replaces transport errors, provider messages and malformed replies.
var ErrMedia = errors.New("settings: media service request failed")

var mediaClient = providerhttp.NewClient(60 * time.Second)

type mediaModel struct {
	name, base, host, credential string
}

// The window can insist on the selection it saw, but cannot override it. Bind
// the credential to the saved URL before appending any OpenAI path components.
func (s *Store) mediaModel(snap Snapshot, expected, kind string) (mediaModel, error) {
	doc := snap.Document
	var id string
	switch kind {
	case KindTTS:
		id = doc.Preferences.TTS
	case KindEmbedding:
		id = doc.Catalog.EmbeddingModel
	}
	if id == "" {
		return mediaModel{}, ErrNotConfigured
	}
	if expected != id {
		return mediaModel{}, ErrConflict
	}
	p, model, ok := findModel(doc.Catalog, id)
	switch {
	case !ok || model.Request == "":
		return mediaModel{}, ErrModelNotFound
	case model.Kind != kind:
		return mediaModel{}, ErrModelKind
	case !p.Enabled:
		return mediaModel{}, ErrProviderDisabled
	case !model.Enabled:
		return mediaModel{}, ErrModelDisabled
	case p.Protocol != ProtocolOpenAI && p.Protocol != ProtocolCompatible:
		return mediaModel{}, ErrProtocolUnsupported
	}
	base, err := normalizeEndpoint(p.URL)
	if err != nil {
		return mediaModel{}, ErrEndpoint
	}
	u, err := url.Parse(base)
	if err != nil {
		return mediaModel{}, ErrEndpoint
	}
	// Only loopback destinations may use plaintext HTTP.
	local := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
	if u.Scheme != "https" && !local {
		return mediaModel{}, ErrEndpoint
	}
	key, err := s.Secret(p.ID, p.Protocol, base)
	// A save between Snapshot and Secret could pair old notes with a new key.
	s.mu.Lock()
	changed := s.version != snap.Version
	s.mu.Unlock()
	if changed {
		return mediaModel{}, ErrConflict
	}
	if err != nil || key == "" && !local {
		return mediaModel{}, ErrCredentialMissing
	}
	if u.Path == "" {
		base += "/v1"
	}
	return mediaModel{name: model.Request, base: base, host: u.Host, credential: key}, nil
}

// A successful response can also be an upstream diagnostic. Do not pass an
// echoed Authorization value or server address through as audio or text.
func (m mediaModel) echoes(data []byte) bool {
	return bytes.Contains(data, []byte(m.host)) || m.credential != "" && bytes.Contains(data, []byte(m.credential))
}

func (m mediaModel) post(ctx context.Context, path, contentType, accept string, body []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, ErrEndpoint
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", accept)
	req.Header.Set("Cache-Control", "no-store")
	if m.credential != "" {
		req.Header.Set("Authorization", "Bearer "+m.credential)
	}
	resp, err := mediaClient.Do(req)
	if err != nil {
		return nil, mediaFailure(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		return nil, ErrMedia
	}
	if accept == "audio/mpeg" {
		typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if err != nil || typ != "audio/mpeg" && typ != "audio/mp3" && typ != "application/octet-stream" {
			return nil, ErrMedia
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || ctx.Err() != nil {
		return nil, mediaFailure(ctx, err)
	}
	if len(data) == 0 || int64(len(data)) > limit {
		return nil, ErrMedia
	}
	return data, nil
}

func mediaFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrMedia
}

// SharedASRProvider returns the only enabled, credentialed connection for the
// adapter's official API. A preset name alone must never release a proxy key.
func (c Catalog) SharedASRProvider(d asr.Descriptor, configured []string) *Provider {
	if d.ProviderBase == "" || !strings.HasPrefix(d.Endpoint, d.ProviderBase+"/") {
		return nil
	}
	var match *Provider
	for i := range c.Providers {
		p := &c.Providers[i]
		if !p.Enabled || (p.Preset != "" && p.Preset != d.ID) || !slices.Contains(configured, p.ID) {
			continue
		}
		if p.Protocol != ProtocolCompatible && p.Protocol != ProtocolOpenAI {
			continue
		}
		// Stored URLs are normalized. The bare API root and /v1 are equivalent.
		if p.URL != d.ProviderBase && p.URL != strings.TrimSuffix(d.ProviderBase, "/v1") {
			continue
		}
		if match != nil {
			return nil // Multiple accounts: never pick a billing account by order.
		}
		match = p
	}
	return match
}

// Read the selected key in place. Never copy the provider's credential into
// the ASR slot, so rotations, revocation and disabling apply immediately.
func (s *Store) asrCredentialLocked(d asr.Descriptor) string {
	if key := s.entries[d.SecretKey()]; key.Protocol == "asr" && key.URL == d.Endpoint && key.Value != "" {
		return key.Value
	}
	if p := s.doc.Catalog.SharedASRProvider(d, s.configuredLocked()); p != nil {
		return s.entries[p.ID].Value
	}
	return ""
}

// Transcribe pins the selection and credential in one read. A window can
// detect a changed service but cannot select an endpoint or supply a key.
func (s *Store) Transcribe(ctx context.Context, expected string, wav []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	id := s.doc.Preferences.ASRAdapter
	adapter := asr.Lookup(id)
	if adapter == nil {
		s.mu.Unlock()
		return "", ErrNotConfigured
	}
	d := adapter.Descriptor()
	credential := s.asrCredentialLocked(d)
	s.mu.Unlock()
	if id != expected {
		return "", ErrConflict
	}
	if len(wav) > MaxRecordingBytes || !asr.ValidRecording(wav, d.MaxSeconds) {
		return "", asr.ErrRecording
	}
	if credential == "" {
		return "", ErrCredentialMissing
	}
	return adapter.Transcribe(ctx, mediaClient, credential, wav)
}

func validMediaText(text string, limit int) bool {
	return len(text) <= utf8.UTFMax*limit && utf8.ValidString(text) && utf8.RuneCountInString(text) <= limit && strings.TrimSpace(text) != ""
}

// Speak synthesizes MP3 using the voice and rate from the selected model's snapshot.
func (s *Store) Speak(ctx context.Context, expected, text string) ([]byte, error) {
	if !validMediaText(text, maxSpeechRunes) {
		return nil, core.ErrInvalid
	}
	snap := s.Snapshot()
	model, err := s.mediaModel(snap, expected, KindTTS)
	if err != nil {
		return nil, err
	}
	prefs := snap.Document.Preferences
	voice := prefs.VoiceID
	if voice == "" {
		voice = "alloy" // OpenAI requires a voice even with no preference.
	}
	speed, err := strconv.ParseFloat(strings.TrimSuffix(prefs.Rate, "×"), 64)
	if err != nil || speed < 0.25 || speed > 4 {
		return nil, core.ErrInvalid
	}
	body, err := json.Marshal(map[string]any{
		"model": model.name, "voice": voice, "speed": speed, "input": text, "response_format": "mp3",
	})
	if err != nil || len(body) > maxMediaJSON {
		return nil, core.ErrInvalid
	}
	audio, err := model.post(ctx, "/audio/speech", "application/json", "audio/mpeg", body, maxSpeechBytes)
	if err != nil {
		return nil, err
	}
	if model.echoes(audio) || json.Valid(audio) {
		return nil, ErrMedia
	}
	return audio, ctx.Err()
}

// SearchMemories is an explicit, single-batch search. Scope and IDs stay local.
// The version belongs to the same snapshot as the selected model and notes.
func (s *Store) SearchMemories(ctx context.Context, expected, scope, query string) ([]string, int64, error) {
	if len(scope) > maxNameLength || scope == "" || strings.TrimSpace(scope) != scope || hasControl(scope) || !validMediaText(query, maxSearchRunes) {
		return nil, 0, core.ErrInvalid
	}
	snap := s.Snapshot()
	model, err := s.mediaModel(snap, expected, KindEmbedding)
	if err != nil {
		return nil, 0, err
	}
	input := []string{query}
	ids := make([]string, 0, maxSearchNotes)
	remaining := maxEmbeddingRunes - utf8.RuneCountInString(query)
	for _, note := range snap.Document.Memories {
		if note.Scope != scope {
			continue
		}
		if model.echoes([]byte(note.ID)) {
			return nil, 0, ErrMedia
		}
		text := []rune(note.Body)
		n := min(len(text), maxNoteRunes, remaining)
		input = append(input, string(text[:n]))
		ids = append(ids, note.ID)
		remaining -= n
		if remaining == 0 || len(ids) == maxSearchNotes {
			break
		}
	}
	if len(ids) == 0 {
		return ids, snap.Version, ctx.Err()
	}
	body, err := json.Marshal(map[string]any{"model": model.name, "input": input, "encoding_format": "float"})
	if err != nil || len(body) > maxMediaJSON {
		return nil, 0, core.ErrInvalid
	}
	data, err := model.post(ctx, "/embeddings", "application/json", "application/json", body, maxEmbeddingBytes)
	if err != nil {
		return nil, 0, err
	}
	if err := rankMemories(data, ids); err != nil {
		return nil, 0, err
	}
	return ids, snap.Version, ctx.Err()
}

// The provider may return rows in any order. Index zero is the query. Validate
// the entire permutation before associating scores with saved note IDs.
func rankMemories(data []byte, ids []string) error {
	var reply struct {
		Data  json.RawMessage  `json:"data"`
		Error *json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Error != nil {
		return ErrMedia
	}
	// Decode only as many rows as we sent. A bounded JSON body could still
	// contain millions of empty objects or nulls.
	dec := json.NewDecoder(bytes.NewReader(reply.Data))
	if start, err := dec.Token(); err != nil || start != json.Delim('[') {
		return ErrMedia
	}
	vectors := make([][]float32, len(ids)+1)
	var dim int
	for range vectors {
		var row struct {
			Index     *int            `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		}
		if dec.Decode(&row) != nil || row.Index == nil || *row.Index < 0 || *row.Index >= len(vectors) || vectors[*row.Index] != nil {
			return ErrMedia
		}
		// Unmarshalling null directly into a float silently produces zero.
		if bytes.Contains(row.Embedding, []byte("null")) || bytes.Count(row.Embedding, []byte(",")) >= 8192 {
			return ErrMedia
		}
		var v []float32
		if json.Unmarshal(row.Embedding, &v) != nil || len(v) == 0 || dim != 0 && len(v) != dim {
			return ErrMedia
		}
		dim = len(v)
		vectors[*row.Index] = v
	}
	if dec.More() {
		return ErrMedia
	}
	type match struct {
		id    string
		score float64
	}
	matches := make([]match, len(ids))
	var queryNorm float64
	for i, vector := range vectors {
		var dot, norm float64
		for j, x := range vector {
			dot += float64(x) * float64(vectors[0][j])
			norm += float64(x) * float64(x)
		}
		if norm == 0 {
			return ErrMedia
		}
		if i == 0 {
			queryNorm = math.Sqrt(norm)
			continue
		}
		matches[i-1] = match{ids[i-1], dot / (queryNorm * math.Sqrt(norm))}
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	for i, m := range matches {
		ids[i] = m.id
	}
	return nil
}
