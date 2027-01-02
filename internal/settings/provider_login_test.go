package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
	"github.com/superquail/quailharness/internal/siwc"
)

type testLogin struct {
	siwcLogin
	host           string
	previous       string
	grant          siwc.Session
	err, revokeErr error
	refreshes      atomic.Int32
	revoked        bool
}

func (a *testLogin) Login(_ context.Context, host, previous string) (string, error) {
	a.host, a.previous = host, previous
	return encodeSession(a.grant), a.err
}

func (a *testLogin) Refresh(_ context.Context, previous string) (string, error) {
	a.refreshes.Add(1)
	if a.err != nil {
		return "", a.err
	}
	next := siwcSession(previous)
	next.AccessToken, next.RefreshToken = "renewed-offline", "rotated-offline"
	next.ExpiresAt = time.Now().Add(time.Hour)
	return encodeSession(next), nil
}

func (a *testLogin) Revoke(_ context.Context, previous string) error {
	a.revoked = siwcSession(previous).RefreshToken != ""
	return a.revokeErr
}

func loginStore(t *testing.T) (*Store, *testLogin, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := &testLogin{grant: siwc.Session{ClientID: "test-registration", Subject: "offline-user", Scope: "resource.invoke chatgpt.tokens.use.direct", AccessToken: "private-access-offline", RefreshToken: "private-refresh-offline", IDToken: "private-identity-offline", ExpiresAt: time.Now().Add(time.Hour)}}
	s.logins["siwc"] = a
	return s, a, dir
}

func TestProviderLoginIsolationAndSignOut(t *testing.T) {
	s, auth, dir := loginStore(t)
	ctx := t.Context()
	const preset = app.ChatGPTSubscription
	if _, err := s.SignIn(ctx, 0, "openai", "plan"); !errors.Is(err, core.ErrInvalid) || auth.host != "" {
		t.Fatal("platform API key preset opened a login")
	}
	snap, err := s.SignIn(ctx, 0, preset, "plan")
	if err != nil || !slices.Equal(snap.SignedIn, []string{"plan"}) || !slices.Equal(snap.Configured, []string{"plan"}) || len(snap.Document.Catalog.Providers) != 1 {
		t.Fatal("sign in", err)
	}
	p := snap.Document.Catalog.Providers[0]
	if p.Preset != preset || !p.Enabled || p.URL != siwc.Resource || p.Protocol != ProtocolOpenAI || len(p.Models) != 0 || snap.Document.Catalog.DefaultModel != "" {
		t.Fatal("invalid saved connection")
	}
	if key, _ := s.Secret(p.ID, p.Protocol, p.URL); key != "" {
		t.Fatal("login leaked through API key lookup")
	}
	for _, path := range []string{documentFile, secretsFile} {
		data, err := os.ReadFile(filepath.Join(dir, settingsDir, path))
		if path == secretsFile && s.SecretsEphemeral() && os.IsNotExist(err) {
			continue
		}
		if err != nil || strings.Contains(string(data), "private-") || strings.Contains(string(data), auth.host) {
			t.Fatal("plain text credential on disk", path)
		}
	}
	if data, err := json.Marshal(snap); err != nil || strings.Contains(string(data), "private-") || strings.Contains(string(data), "offline-user") {
		t.Fatal("login leaked into snapshot")
	}
	for _, edit := range []func(*Provider){
		func(p *Provider) { p.URL = "https://other.invalid/v1" },
		func(p *Provider) { p.Preset = "openai" },
		func(p *Provider) { p.Preset = "" },
		func(p *Provider) { p.Models = []Model{{ID: "m", Request: "model", Kind: KindEmbedding}} },
	} {
		doc := s.Snapshot().Document
		edit(&doc.Catalog.Providers[0])
		if _, err := s.Save(snap.Version, doc, nil); err == nil {
			t.Fatal("accepted a login redirect or unsupported kind")
		}
	}
	if _, err = s.Save(snap.Version, snap.Document, map[string]string{p.ID: "another-key"}); err == nil {
		t.Fatal("login accepts ordinary API keys")
	}
	if _, err = s.Save(snap.Version, DefaultDocument(), nil); !errors.Is(err, ErrSignOut) {
		t.Fatal("removed active account without signing out", err)
	}
	if _, err = s.SignIn(ctx, 0, preset, "other"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale registration", err)
	}
	snap.Document.Catalog.Providers[0].Models = []Model{runtimeModel("model", "account-model", false, nil, nil)}
	snap.Document.Catalog.DefaultModel = "model"
	snap, err = s.Save(snap.Version, snap.Document, nil)
	if err != nil {
		t.Fatal(err)
	}
	host := auth.host
	if !s.SecretsEphemeral() {
		s, err = Open(dir)
		if err != nil || !slices.Contains(s.Snapshot().Configured, p.ID) {
			t.Fatal("lost protected credential", err)
		}
		s.logins["siwc"] = auth
	}
	model, err := s.ResolveModel(ctx, "model")
	if err != nil {
		t.Fatal(err)
	}
	auth.revokeErr = errors.New("offline")
	snap, revoked, err := s.SignOut(ctx, snap.Version, preset, p.ID)
	if err != nil || revoked || !auth.revoked || len(snap.Configured) != 0 || len(snap.SignedIn) != 0 || snap.Document.Catalog.DefaultModel != "" || snap.Document.Catalog.Providers[0].Enabled || len(snap.Document.Catalog.Providers[0].Models) != 1 {
		t.Fatal("failed local sign out", err)
	}
	if _, err := model.Generate(ctx, runtimeChatRequest("test")); !errors.Is(err, ErrSignIn) {
		t.Fatal("resolved model retained access after logout", err)
	}
	if _, err := s.SignIn(ctx, snap.Version, preset, p.ID); err != nil {
		t.Fatal(err)
	}
	previous := siwcSession(auth.previous)
	if host == "" || host != auth.host || previous.ClientID != auth.grant.ClientID || previous.Subject != auth.grant.Subject || previous.AccessToken != "" || previous.IDToken != "" || previous.RefreshToken != "" {
		t.Fatal("re-login retained credential or lost registration")
	}
}

func TestMissingLoginOnRestartAllowsSavingSettings(t *testing.T) {
	s, _, dir := loginStore(t)
	snap, err := s.SignIn(t.Context(), 0, app.ChatGPTSubscription, "plan")
	if err != nil {
		t.Fatal(err)
	}
	snap.Document.Catalog.Providers[0].Models = []Model{runtimeModel("m", "demo", false, nil, nil)}
	snap.Document.Catalog.DefaultModel = "m"
	if _, err := s.Save(snap.Version, snap.Document, nil); err != nil {
		t.Fatal(err)
	}
	// Simulate a process-only credential store losing its session on restart.
	if err := s.secrets.save(map[string]secretEntry{}); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	snap = s.Snapshot()
	p := snap.Document.Catalog.Providers[0]
	if p.Enabled || len(p.Models) != 1 || len(snap.Configured) != 0 || snap.Document.Catalog.DefaultModel != "" {
		t.Fatal("stale account was still active or lost its imported models")
	}
	snap.Document.Preferences.FontSize = 16
	if _, err := s.Save(snap.Version, snap.Document, nil); err != nil {
		t.Fatal(err)
	}
}

func TestProviderLoginRotation(t *testing.T) {
	ctx := t.Context()
	s, auth, _ := loginStore(t)
	auth.grant.ExpiresAt = time.Now().Add(-time.Minute)
	snap, err := s.SignIn(ctx, 0, app.ChatGPTSubscription, "plan")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			value, err := s.loginToken(ctx, "plan", app.ChatGPTSubscription, "")
			if err != nil || value != "renewed-offline" {
				t.Error("renewal failed", err)
			}
		})
	}
	wg.Wait()
	if auth.refreshes.Load() != 1 || snap.Version != s.Snapshot().Version || siwcSession(s.entries["plan"].Value).RefreshToken != "rotated-offline" {
		t.Fatal("rotation was not atomic, serialized and private")
	}
	for _, tc := range []struct{ cause, want error }{
		{errors.New("private response"), ErrLoginUnavailable},
		{siwc.ErrNetwork, ErrLoginNetwork},
		{providerhttp.ErrProxy, providerhttp.ErrProxy},
		{siwc.ErrReauth, ErrSignIn},
	} {
		entry := s.entries["plan"]
		entry.Value = encodeSession(auth.grant)
		s.entries["plan"] = entry
		auth.err = loginError(fmt.Errorf("private address: %w", tc.cause))
		if _, err = s.loginToken(ctx, "plan", app.ChatGPTSubscription, ""); err != tc.want {
			t.Fatal("refresh error was lost or not sanitized")
		}
		keep := tc.want != ErrSignIn
		if (len(s.Snapshot().Configured) > 0) != keep || keep && s.entries["plan"] != entry {
			t.Fatal("transient and terminal errors were not distinguished")
		}
	}
}

func TestProviderLoginConsentAndDiscovery(t *testing.T) {
	ctx := t.Context()
	s, auth, _ := loginStore(t)
	const preset = app.ChatGPTSubscription
	const id = "plan"
	auth.grant.Scope = "openid resource.invoke"
	snap, err := s.SignIn(ctx, 0, preset, id)
	if err != nil || !slices.Contains(snap.SignedIn, id) || len(snap.Configured) != 0 || snap.Document.Catalog.Providers[0].Enabled {
		t.Fatal("identity alone must not grant access", err)
	}
	if _, err := s.DiscoverDetails(ctx, id, ProtocolOpenAI, siwc.Resource, preset, nil); !errors.Is(err, ErrSignIn) {
		t.Fatal("unapproved discovery", err)
	}
	auth.grant.Scope += " chatgpt.tokens.use.direct"
	snap, err = s.SignIn(ctx, snap.Version, preset, id)
	if err != nil || !slices.Contains(snap.Configured, id) {
		t.Fatal(err)
	}
	old := discoveryClient
	t.Cleanup(func() { discoveryClient = old })
	var calls int
	discoveryClient = &http.Client{Transport: catalogTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != siwc.Resource+"/models" || r.UserAgent() != "QuailHarness" || r.Header.Get("Authorization") != "Bearer "+auth.grant.AccessToken {
			t.Fatal("bad discovery request")
		}
		body := `{"models":[{"slug":"hide","visibility":"hidden"},{"slug":"demo","visibility":"list","display_name":"Demo","context_window":64000,"input_modalities":["image"],"supported_reasoning_levels":[{"effort":"high"}]},{"slug":"demo","visibility":"list"}]}`
		if calls == 2 {
			body = fmt.Sprintf(`{"models":[{"slug":"demo","display_name":%q,"visibility":"list"}]}`, auth.grant.AccessToken)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	for _, tc := range []struct {
		preset, endpoint string
		secret           *string
	}{{"openai", siwc.Resource, nil}, {preset, "https://other.invalid/v1", nil}, {preset, siwc.Resource, new("key")}} {
		if _, err := s.DiscoverDetails(ctx, id, ProtocolOpenAI, tc.endpoint, tc.preset, tc.secret); err == nil || calls != 0 {
			t.Fatal("discovery bypassed the binding")
		}
	}
	models, err := s.DiscoverDetails(ctx, id, ProtocolOpenAI, siwc.Resource, preset, nil)
	if err != nil || len(models) != 1 {
		t.Fatal("discovery", err)
	}
	m := models[0]
	if m.ID != "demo" || m.Name != "Demo" || m.Kind != KindChat || m.Context == nil || *m.Context != 64000 || m.Vision == nil || !*m.Vision || m.Tools == nil || !*m.Tools || !slices.Equal(m.ReasoningLevels, []string{"high"}) {
		t.Fatal("bad model metadata")
	}
	if _, err := s.DiscoverDetails(ctx, id, ProtocolOpenAI, siwc.Resource, preset, nil); !errors.Is(err, errDiscoveryShape) {
		t.Fatal("credential echo reached desktop", err)
	}
}
