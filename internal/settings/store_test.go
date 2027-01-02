package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Fictional credential values. Nothing here talks to a model or a network.
const (
	fictionalCredential = "fictional-credential-value-0001"
	fictionalToken      = "fictional-token-value-0002"
)

func TestRolePromptMigrationPreservesCustomEdits(t *testing.T) {
	for _, original := range BuiltInRoles() {
		role := original
		role.Prompt = legacyRolePrompts[role.ID]
		role.Skills = "saved-skill"
		out, err := cleanRoles([]Agent{role})
		if err != nil || len(out) != 1 || out[0].Prompt != original.Prompt || out[0].Skills != role.Skills ||
			original.Prompt == "" || strings.ContainsFunc(original.Prompt, func(r rune) bool { return r > 127 }) {
			t.Fatal(original.ID, out, err)
		}
		role.Prompt += "!"
		out, err = cleanRoles([]Agent{role})
		if err != nil || len(out) != 1 || out[0].Prompt != role.Prompt {
			t.Fatal("customized role was overwritten", out, err)
		}
	}
}

func fictionalDocument() Document {
	context, output := 128000, 8192
	return Document{
		Preferences: Preferences{
			FontSize:   15,
			SendKey:    SendKeyCtrlEnter,
			Permission: PermissionReadOnly,
			Mode:       ModeHistory,
			Roles: []Agent{{
				ID:       "role-1",
				Name:     "虚构角色",
				Job:      "虚构任务",
				Model:    "model-chat",
				Prompt:   "只处理虚构输入。",
				Skills:   "虚构技能",
				Limit:    PermissionReadOnly,
				Delegate: true,
			}},
			Memory:     true,
			ASRAdapter: "deepseek",
			TTS:        "model-tts",
			VoiceID:    "voice-1",
			Rate:       "1.25×",
		},
		Catalog: Catalog{
			Providers: []Provider{{
				ID:       "fictional",
				Name:     "虚构提供商",
				Protocol: ProtocolCompatible,
				URL:      "https://example.invalid/v1",
				Enabled:  true,
				Models: []Model{
					{
						ID:        "model-chat",
						Request:   "chat-a",
						Name:      "对话",
						Kind:      KindChat,
						Enabled:   true,
						Tools:     true,
						Vision:    true,
						Reasoning: true,
						Context:   &context,
						Output:    &output,
					},
					{ID: "model-tts", Request: "tts-a", Name: "合成", Kind: KindTTS, Enabled: true},
				},
			}},
			DefaultModel: "model-chat",
		},
		Appearance: Appearance{
			Mode: AppearanceCustom, Density: DensityCompact, Accent: "#123456", Radius: 8,
			RailWidth: 275, DetailWidth: 350,
		},
		Memories: []Note{{ID: "note-1", Scope: "虚构项目", Body: "虚构记忆内容。", Time: 1700000000000}},
		Channels: map[string]map[string]any{
			"telegram": {"enabled": true, "configured": true, "mode": "webhook", "scope": "1001,1002"},
		},
	}
}

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	return store
}

func mustSave(t *testing.T, store *Store, version int64, doc Document, secrets map[string]string) Snapshot {
	t.Helper()
	snapshot, err := store.Save(version, doc, secrets)
	if err != nil {
		t.Fatalf("save settings: %v", err)
	}
	return snapshot
}

// requireSecret compares a credential without echoing it into the test log.
func requireSecret(t *testing.T, store *Store, id, protocol, url, want string) {
	t.Helper()
	got, err := store.Secret(id, protocol, url)
	if err != nil {
		t.Fatalf("read credential %s: %v", id, err)
	}
	if got != want {
		if want == "" {
			t.Fatalf("credential %s should be absent, but one was returned", id)
		}
		if got == "" {
			t.Fatalf("credential %s should be present, but none was returned", id)
		}
		t.Fatalf("credential %s returned an unexpected value", id)
	}
}

func TestRoleReasoningEffortRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := fictionalDocument()
	var roles []Agent
	if err := json.Unmarshal([]byte(`[
		{"id":"dev","name":"developer","reasoningEffort":""},
		{"id":"review","name":"review"},
		{"id":"custom","name":"custom","model":"model-chat","reasoningEffort":"Vendor.Fast"},
		{"id":"off","name":"off","reasoningEffort":"none"}
	]`), &roles); err != nil {
		t.Fatal(err)
	}
	doc.Preferences.Roles = roles
	saved := mustSave(t, store, 0, doc, nil)
	*roles[2].ReasoningEffort = "low"
	*saved.Document.Preferences.Roles[2].ReasoningEffort = "high"
	current := store.Snapshot()
	if got := current.Document.Preferences.Roles[2].ReasoningEffort; got == nil || *got != "Vendor.Fast" {
		t.Fatal("role preference lost or aliased")
	}
	current.Document.Catalog.Providers[0].Models[0].Reasoning = false
	mustSave(t, store, current.Version, current.Document, nil)
	got := openStore(t, dir).Snapshot().Document.Preferences.Roles
	*roles[2].ReasoningEffort = "Vendor.Fast"
	if !reflect.DeepEqual(got, roles) {
		t.Fatalf("reloaded roles = %+v", got)
	}
	for _, invalid := range []string{"bad level", "default", "unknown", strings.Repeat("x", 65)} {
		roles[2].ReasoningEffort = new(invalid)
		if _, err := cleanRoles(roles); err == nil {
			t.Errorf("accepted invalid effort %q", invalid)
		}
	}
}

func TestOpenCreatesOnlyTheSettingsDirectory(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read data directory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != settingsDir || !entries[0].IsDir() {
		t.Fatalf("data directory should hold only the %s subdirectory, got %d entries", settingsDir, len(entries))
	}
	files, err := os.ReadDir(filepath.Join(dir, settingsDir))
	if err != nil {
		t.Fatalf("read settings directory: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("a fresh store should not write files before the first save, got %d", len(files))
	}
	snapshot := store.Snapshot()
	want := DefaultSnapshot()
	if !reflect.DeepEqual(snapshot, want) {
		t.Fatalf("fresh snapshot = %#v, want %#v", snapshot, want)
	}
	if len(snapshot.Document.Catalog.Providers) != 0 {
		t.Fatalf("a fresh catalog must not contain sample providers, got %d", len(snapshot.Document.Catalog.Providers))
	}
	if snapshot.Document.Preferences.Permission != PermissionReadWrite {
		t.Fatalf("default permission = %q, want %q", snapshot.Document.Preferences.Permission, PermissionReadWrite)
	}
	if store.SecretsEphemeral() != (runtime.GOOS != "windows") {
		t.Fatalf("SecretsEphemeral on %s = %v", runtime.GOOS, store.SecretsEphemeral())
	}
}

func TestJSONFieldNamesMatchFrontend(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	_, err := store.Save(0, fictionalDocument(), map[string]string{"fictional": fictionalCredential})
	if err != nil {
		t.Fatalf("save settings: %v", err)
	}
	raw, err := json.Marshal(store.Snapshot())
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	var snapshot map[string]any
	if err = json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	expectKeys(t, "snapshot", snapshot, "version", "document", "configured")
	document := child(t, snapshot, "document")
	expectKeys(t, "document", document, "preferences", "catalog", "appearance", "memories", "channels")
	expectKeys(t, "preferences", child(t, document, "preferences"),
		"fontSize", "sendKey", "permission", "mode", "roles", "memory", "asrAdapter", "tts",
		"voiceId", "rate", "environment")
	expectKeys(t, "environment", child(t, child(t, document, "preferences"), "environment"),
		"autoDiscover", "extraPath", "variables", "snapshots", "ignoreGit", "maxFileMiB", "trusted", "parallel", "workspaceLimit", "globalLimit")
	catalog := child(t, document, "catalog")
	expectKeys(t, "catalog", catalog, "providers", "defaultModel")
	provider := list(t, catalog, "providers")[0].(map[string]any)
	expectKeys(t, "provider", provider, "id", "name", "protocol", "url", "enabled", "models")
	expectKeys(t, "model", list(t, provider, "models")[0].(map[string]any),
		"id", "request", "name", "kind", "enabled", "tools", "vision", "reasoning", "context", "output")
	expectKeys(t, "appearance", child(t, document, "appearance"), "mode", "density", "accent", "radius", "railWidth", "detailWidth")
	expectKeys(t, "memory", list(t, document, "memories")[0].(map[string]any), "id", "scope", "body", "time")
	expectKeys(t, "channels", child(t, document, "channels"), "telegram")
	expectKeys(t, "role", list(t, child(t, document, "preferences"), "roles")[0].(map[string]any),
		"id", "name", "job", "model", "prompt", "skills", "limit", "delegate")
}

func TestSnapshotJSONHasNoNullArrays(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := DefaultDocument()
	doc.Preferences.Roles = nil
	doc.Catalog.Providers = nil
	doc.Memories = nil
	doc.Channels = nil
	snapshot := mustSave(t, store, 0, doc, nil)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	if strings.Contains(string(raw), "null") {
		t.Fatalf("snapshot JSON should not contain null: %s", raw)
	}
	if len(snapshot.Document.Preferences.Roles) != len(BuiltInRoles()) {
		t.Fatalf("empty roles should fall back to the built-in roles, got %d", len(snapshot.Document.Preferences.Roles))
	}
	if snapshot.Configured == nil || len(snapshot.Configured) != 0 {
		t.Fatalf("configured should be an empty list, got %#v", snapshot.Configured)
	}
}

func TestWindowsShellPreference(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := DefaultDocument()
	for i, shell := range []string{"git-bash", "wsl", "powershell", ""} {
		doc.Preferences.WindowsShell = shell
		mustSave(t, store, int64(i), doc, nil)
		if got := openStore(t, dir).Snapshot().Document.Preferences.WindowsShell; got != shell {
			t.Fatalf("reopened shell %q, want %q", got, shell)
		}
	}
	doc.Preferences.WindowsShell = "cmd.exe"
	if _, err := store.Save(4, doc, nil); err == nil {
		t.Fatal("accepted an arbitrary interpreter")
	}
}

func TestPanelWidthsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := DefaultDocument()
	for i, widths := range []struct{ rail, detail int }{{180, 0}, {0, 240}, {275, 350}, {0, 0}} {
		doc.Appearance.RailWidth = widths.rail
		doc.Appearance.DetailWidth = widths.detail
		mustSave(t, store, int64(i), doc, nil)
		if got := openStore(t, dir).Snapshot().Document.Appearance; got != doc.Appearance {
			t.Fatalf("reopened appearance = %#v, want %#v", got, doc.Appearance)
		}
	}
}

func TestSaveReopenRestoresDocument(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	saved := mustSave(t, store, 0, fictionalDocument(),
		map[string]string{"fictional": fictionalCredential, ChannelSecretKey("telegram", "botToken"): fictionalToken})
	if saved.Version != 1 {
		t.Fatalf("saved version = %d, want 1", saved.Version)
	}
	if !slices.Equal(saved.Configured, []string{"fictional"}) {
		t.Fatalf("configured = %#v, want the provider with a credential", saved.Configured)
	}
	reopened := openStore(t, dir).Snapshot()
	if !reflect.DeepEqual(reopened, saved) {
		t.Fatalf("reopened snapshot = %#v, want %#v", reopened, saved)
	}
}

func TestCredentialsSurviveReopenOnlyWithPlatformProtection(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	mustSave(t, store, 0, fictionalDocument(), map[string]string{
		"fictional":                              fictionalCredential,
		ChannelSecretKey("telegram", "botToken"): fictionalToken,
	})
	reopened := openStore(t, dir)
	if reopened.SecretsEphemeral() {
		requireSecret(t, reopened, "fictional", ProtocolCompatible, "https://example.invalid/v1", "")
		requireSecret(t, reopened, ChannelSecretKey("telegram", "botToken"), "", "", "")
		if len(reopened.Snapshot().Configured) != 0 {
			t.Fatal("configured must be empty while credentials are held in memory only")
		}
		return
	}
	requireSecret(t, reopened, "fictional", ProtocolCompatible, "https://example.invalid/v1", fictionalCredential)
	requireSecret(t, reopened, ChannelSecretKey("telegram", "botToken"), "", "", fictionalToken)
	if !slices.Equal(reopened.Snapshot().Configured, []string{"fictional"}) {
		t.Fatal("configured should list the provider whose credential survived the restart")
	}
}

func TestSnapshotsAreDeepCopies(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := fictionalDocument()
	saved := mustSave(t, store, 0, doc, map[string]string{"fictional": fictionalCredential})
	// The caller keeps its own document and must not be able to change stored
	// state through it.
	doc.Preferences.Roles[0].Name = "被改动的角色"
	doc.Catalog.Providers[0].URL = "https://changed.invalid/v1"
	*doc.Catalog.Providers[0].Models[0].Context = 1
	doc.Catalog.Providers[0].Models[1].Request = "changed"
	doc.Memories[0].Body = "被改动的记忆"
	doc.Channels["telegram"]["scope"] = "9999"
	// Neither may a window that received a snapshot.
	saved.Document.Preferences.Roles[0].Name = "又改了"
	saved.Document.Catalog.Providers[0].Name = "又改了"
	*saved.Document.Catalog.Providers[0].Models[0].Output = 1
	saved.Document.Memories[0].Body = "又改了"
	saved.Document.Channels["telegram"]["enabled"] = false
	saved.Configured[0] = "tampered"

	current := store.Snapshot()
	want := fictionalDocument()
	if current.Document.Preferences.Roles[0].Name != want.Preferences.Roles[0].Name {
		t.Fatal("a snapshot shares role state with the store")
	}
	if current.Document.Catalog.Providers[0].URL != want.Catalog.Providers[0].URL ||
		current.Document.Catalog.Providers[0].Name != want.Catalog.Providers[0].Name {
		t.Fatal("a snapshot shares provider state with the store")
	}
	context, output := 128000, 8192
	model := current.Document.Catalog.Providers[0].Models[0]
	if *model.Context != context || *model.Output != output {
		t.Fatal("a snapshot shares token limits with the store")
	}
	if current.Document.Catalog.Providers[0].Models[1].Request != "tts-a" {
		t.Fatal("a snapshot shares model state with the store")
	}
	if current.Document.Memories[0].Body != want.Memories[0].Body {
		t.Fatal("a snapshot shares memory state with the store")
	}
	if current.Document.Channels["telegram"]["enabled"] != true ||
		current.Document.Channels["telegram"]["scope"] != "1001,1002" {
		t.Fatal("a snapshot shares Bot channel state with the store")
	}
	if !slices.Equal(current.Configured, []string{"fictional"}) {
		t.Fatal("configured was changed through a snapshot")
	}
}

func TestSaveRejectsStaleVersion(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := fictionalDocument()
	mustSave(t, store, 0, doc, nil)
	if _, err := store.Save(0, doc, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save error = %v, want ErrConflict", err)
	}
	if _, err := store.Save(7, doc, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("unknown version error = %v, want ErrConflict", err)
	}
	if version := store.Snapshot().Version; version != 1 {
		t.Fatalf("version = %d after a conflicting save, want 1", version)
	}
	if _, err := store.Save(1, doc, nil); err != nil {
		t.Fatalf("save at the current version: %v", err)
	}
}

func TestConcurrentSavesAllowOneWinner(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	const writers = 8
	var succeeded, conflicted atomic.Int32
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(fontSize int) {
			defer wg.Done()
			doc := fictionalDocument()
			doc.Preferences.FontSize = fontSize
			switch _, err := store.Save(0, doc, nil); {
			case err == nil:
				succeeded.Add(1)
			case errors.Is(err, ErrConflict):
				conflicted.Add(1)
			default:
				t.Errorf("save settings: %v", err)
			}
		}(13 + i%4)
	}
	wg.Wait()
	if succeeded.Load() != 1 || conflicted.Load() != writers-1 {
		t.Fatalf("saves succeeded=%d conflicted=%d, want 1 and %d", succeeded.Load(), conflicted.Load(), writers-1)
	}
	if version := store.Snapshot().Version; version != 1 {
		t.Fatalf("version = %d, want 1", version)
	}
}

func TestSecretRetentionClearAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	doc := fictionalDocument()
	const endpoint = "https://example.invalid/v1"
	version := int64(0)
	save := func(doc Document, secrets map[string]string) Snapshot {
		t.Helper()
		snapshot := mustSave(t, store, version, doc, secrets)
		version = snapshot.Version
		return snapshot
	}

	save(doc, map[string]string{"fictional": fictionalCredential})
	requireSecret(t, store, "fictional", ProtocolCompatible, endpoint, fictionalCredential)

	// An omitted key keeps the stored credential.
	doc.Preferences.FontSize = 13
	snapshot := save(doc, nil)
	requireSecret(t, store, "fictional", ProtocolCompatible, endpoint, fictionalCredential)
	if !slices.Equal(snapshot.Configured, []string{"fictional"}) {
		t.Fatal("configured should still list the provider")
	}

	// An empty value clears it.
	snapshot = save(doc, map[string]string{"fictional": ""})
	requireSecret(t, store, "fictional", ProtocolCompatible, endpoint, "")
	if len(snapshot.Configured) != 0 {
		t.Fatalf("configured = %#v after clearing, want empty", snapshot.Configured)
	}

	// Changing the URL drops the credential: it must not follow the provider to
	// a different endpoint.
	save(doc, map[string]string{"fictional": fictionalCredential})
	doc.Catalog.Providers[0].URL = "https://other.invalid/v1"
	snapshot = save(doc, nil)
	requireSecret(t, store, "fictional", ProtocolCompatible, endpoint, "")
	requireSecret(t, store, "fictional", ProtocolCompatible, "https://other.invalid/v1", "")
	if len(snapshot.Configured) != 0 {
		t.Fatalf("configured = %#v after a URL change, want empty", snapshot.Configured)
	}

	// Changing the protocol does the same.
	save(doc, map[string]string{"fictional": fictionalCredential})
	doc.Catalog.Providers[0].Protocol = ProtocolAnthropic
	snapshot = save(doc, nil)
	requireSecret(t, store, "fictional", ProtocolAnthropic, "https://other.invalid/v1", "")
	if len(snapshot.Configured) != 0 {
		t.Fatalf("configured = %#v after a protocol change, want empty", snapshot.Configured)
	}

	// Removing the provider drops the credential too.
	save(doc, map[string]string{"fictional": fictionalCredential})
	doc.Catalog.Providers = nil
	snapshot = save(doc, nil)
	requireSecret(t, store, "fictional", ProtocolAnthropic, "https://other.invalid/v1", "")
	if len(snapshot.Configured) != 0 {
		t.Fatalf("configured = %#v after removing the provider, want empty", snapshot.Configured)
	}
}

func TestSecretIsNotReadForAnotherEndpoint(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	mustSave(t, store, 0, fictionalDocument(), map[string]string{"fictional": fictionalCredential})
	requireSecret(t, store, "fictional", ProtocolCompatible, "https://example.invalid/v1", fictionalCredential)
	// Same provider, different endpoint or protocol: nothing is returned.
	requireSecret(t, store, "fictional", ProtocolCompatible, "https://other.invalid/v1", "")
	requireSecret(t, store, "fictional", ProtocolCompatible, "https://example.invalid/v2", "")
	requireSecret(t, store, "fictional", ProtocolAnthropic, "https://example.invalid/v1", "")
	requireSecret(t, store, "missing", ProtocolCompatible, "https://example.invalid/v1", "")
	requireSecret(t, store, "", "", "", "")
}

func TestChannelCredentialsStayOutsideTheDocument(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	key := ChannelSecretKey("telegram", "botToken")
	snapshot := mustSave(t, store, 0, fictionalDocument(), map[string]string{key: fictionalToken})
	if !slices.Equal(snapshot.Configured, []string{}) {
		t.Fatalf("configured = %#v, Bot channels are not providers", snapshot.Configured)
	}
	requireSecret(t, store, key, "", "", fictionalToken)
	requireSecret(t, store, key, ProtocolCompatible, "https://example.invalid/v1", "")
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	if strings.Contains(string(raw), fictionalToken) {
		t.Fatal("a snapshot must never carry a credential")
	}
	// An explicit empty value clears the channel credential.
	mustSave(t, store, snapshot.Version, fictionalDocument(), map[string]string{key: ""})
	requireSecret(t, store, key, "", "", "")
}

func TestCredentialsAreNotStoredInClearText(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	mustSave(t, store, 0, fictionalDocument(), map[string]string{
		"fictional":                              fictionalCredential,
		ChannelSecretKey("telegram", "botToken"): fictionalToken,
	})
	settingsPath := filepath.Join(dir, settingsDir)
	secretFileSeen := false
	err := filepath.WalkDir(settingsPath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		for _, credential := range []string{fictionalCredential, fictionalToken} {
			if strings.Contains(string(raw), credential) {
				t.Errorf("%s holds a credential in clear text", entry.Name())
			}
		}
		if entry.Name() == secretsFile {
			secretFileSeen = true
		}
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("leftover temporary file %s", entry.Name())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk settings directory: %v", err)
	}
	if want := runtime.GOOS == "windows"; secretFileSeen != want {
		t.Fatalf("protected credential file present = %v, want %v", secretFileSeen, want)
	}
}

func TestSaveRejectsCredentialInsideTheDocument(t *testing.T) {
	dir := t.TempDir()
	base := fictionalDocument()
	first := openStore(t, dir)
	mustSave(t, first, 0, base, map[string]string{"fictional": fictionalCredential})

	t.Run("provider url", func(t *testing.T) {
		store := openStore(t, dir)
		doc := fictionalDocument()
		doc.Catalog.Providers[0].URL = "https://example.invalid/v1/" + fictionalCredential
		if _, err := store.Save(1, doc, nil); err == nil {
			t.Fatal("a credential in a provider URL must be refused")
		}
	})
	t.Run("bot channel field", func(t *testing.T) {
		store := openStore(t, dir)
		doc := fictionalDocument()
		doc.Channels["telegram"]["scope"] = fictionalCredential
		if _, err := store.Save(1, doc, nil); err == nil {
			t.Fatal("a credential in a Bot channel field must be refused")
		}
	})
	t.Run("secret field of a channel record", func(t *testing.T) {
		store := openStore(t, dir)
		doc := fictionalDocument()
		doc.Channels["telegram"]["botToken"] = fictionalToken
		if _, err := store.Save(1, doc, nil); err == nil {
			t.Fatal("a Bot credential in the document must be refused")
		}
	})
}

func TestSaveRejectsUnknownCredentialKey(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	if _, err := store.Save(0, fictionalDocument(), map[string]string{"nowhere": fictionalCredential}); err == nil {
		t.Fatal("a credential for an unknown provider must be refused")
	}
	if _, err := store.Save(0, fictionalDocument(), map[string]string{
		ChannelSecretKey("telegram", "scope"): fictionalToken,
	}); err == nil {
		t.Fatal("a credential for a public channel field must be refused")
	}
	if _, err := store.Save(0, fictionalDocument(), map[string]string{"": fictionalCredential}); err == nil {
		t.Fatal("an empty credential id must be refused")
	}
	if _, err := store.Save(0, fictionalDocument(), map[string]string{"fictional": " padded "}); err == nil {
		t.Fatal("a credential with surrounding whitespace must be refused")
	}
	if _, err := store.Save(0, fictionalDocument(), map[string]string{
		"fictional": strings.Repeat("a", maxSecretLength+1),
	}); err == nil {
		t.Fatal("an oversized credential must be refused")
	}
	if version := store.Snapshot().Version; version != 0 {
		t.Fatalf("version = %d after refused saves, want 0", version)
	}
}

func TestSaveRejectsInvalidDocuments(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Document)
	}{
		{"font size", func(d *Document) { d.Preferences.FontSize = 20 }},
		{"send key", func(d *Document) { d.Preferences.SendKey = "Cmd + Enter" }},
		{"permission", func(d *Document) { d.Preferences.Permission = "只读" }},
		{"conversation mode", func(d *Document) { d.Preferences.Mode = "项目连续对话" }},
		{"speech adapter", func(d *Document) { d.Preferences.ASRAdapter = "unregistered" }},
		{"speech rate", func(d *Document) { d.Preferences.Rate = "3×" }},
		{"role id", func(d *Document) { d.Preferences.Roles[0].ID = "角色 1" }},
		{"role duplicate id", func(d *Document) {
			d.Preferences.Roles = append(d.Preferences.Roles, d.Preferences.Roles[0])
		}},
		{"role name", func(d *Document) { d.Preferences.Roles[0].Name = "   " }},
		{"role limit", func(d *Document) { d.Preferences.Roles[0].Limit = "管理员" }},
		{"role prompt size", func(d *Document) {
			d.Preferences.Roles[0].Prompt = strings.Repeat("a", maxPromptLength+1)
		}},
		{"provider id", func(d *Document) { d.Catalog.Providers[0].ID = "虚构 提供商" }},
		{"provider id collision with model", func(d *Document) { d.Catalog.Providers[0].ID = "model-chat" }},
		{"provider name", func(d *Document) { d.Catalog.Providers[0].Name = "" }},
		{"provider protocol", func(d *Document) { d.Catalog.Providers[0].Protocol = "grpc" }},
		{"provider url empty", func(d *Document) { d.Catalog.Providers[0].URL = "" }},
		{"provider url remote http", func(d *Document) { d.Catalog.Providers[0].URL = "http://example.invalid/v1" }},
		{"provider url credentials", func(d *Document) {
			d.Catalog.Providers[0].URL = "https://user:pass@example.invalid/v1"
		}},
		{"provider url query", func(d *Document) { d.Catalog.Providers[0].URL = "https://example.invalid/v1?key=1" }},
		{"provider url fragment", func(d *Document) { d.Catalog.Providers[0].URL = "https://example.invalid/v1#x" }},
		{"provider url scheme", func(d *Document) { d.Catalog.Providers[0].URL = "ftp://example.invalid/v1" }},
		{"model kind", func(d *Document) { d.Catalog.Providers[0].Models[0].Kind = "video" }},
		{"model request", func(d *Document) { d.Catalog.Providers[0].Models[0].Request = "  " }},
		{"model duplicate request", func(d *Document) {
			d.Catalog.Providers[0].Models[1].Request = d.Catalog.Providers[0].Models[0].Request
		}},
		{"model duplicate id", func(d *Document) {
			d.Catalog.Providers[0].Models[1].ID = d.Catalog.Providers[0].Models[0].ID
		}},
		{"appearance mode", func(d *Document) { d.Appearance.Mode = "sepia" }},
		{"appearance density", func(d *Document) { d.Appearance.Density = "roomy" }},
		{"appearance accent", func(d *Document) { d.Appearance.Accent = "#12345" }},
		{"appearance radius", func(d *Document) { d.Appearance.Radius = 32 }},
		{"rail width below minimum", func(d *Document) { d.Appearance.RailWidth = 179 }},
		{"negative rail width", func(d *Document) { d.Appearance.RailWidth = -1 }},
		{"detail width below minimum", func(d *Document) { d.Appearance.DetailWidth = 239 }},
		{"negative detail width", func(d *Document) { d.Appearance.DetailWidth = -1 }},
		{"memory body", func(d *Document) { d.Memories[0].Body = " " }},
		{"memory scope", func(d *Document) { d.Memories[0].Scope = "" }},
		{"memory id", func(d *Document) { d.Memories[0].ID = "" }},
		{"memory duplicate id", func(d *Document) { d.Memories = append(d.Memories, d.Memories[0]) }},
		{"memory time", func(d *Document) { d.Memories[0].Time = -1 }},
		{"memory body size", func(d *Document) { d.Memories[0].Body = strings.Repeat("a", maxNoteLength+1) }},
		{"channel unknown id", func(d *Document) { d.Channels["slack"] = map[string]any{} }},
		{"channel mode", func(d *Document) { d.Channels["telegram"]["mode"] = "gateway" }},
		{"channel enabled type", func(d *Document) { d.Channels["telegram"]["enabled"] = "yes" }},
		{"channel unknown field", func(d *Document) { d.Channels["telegram"]["extra"] = "x" }},
		{"channel callback url", func(d *Document) {
			d.Channels["telegram"]["callback"] = "https://hook.invalid/callback"
		}},
		{"channel number field", func(d *Document) { d.Channels["qq"] = map[string]any{"appId": "not-a-number"} }},
		{"channel scope", func(d *Document) { d.Channels["telegram"]["scope"] = "1001; rm -rf" }},
		{"channel value size", func(d *Document) {
			d.Channels["telegram"]["scope"] = strings.Repeat("1", maxScopeLength+1)
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			store := openStore(t, t.TempDir())
			doc := fictionalDocument()
			test.mutate(&doc)
			if _, err := store.Save(0, doc, nil); err == nil {
				t.Fatal("an invalid document must be refused")
			}
			if version := store.Snapshot().Version; version != 0 {
				t.Fatalf("version = %d after a refused save, want 0", version)
			}
		})
	}
}

func TestSaveAcceptsLocalEndpointsAndNormalisesURLs(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"http://localhost:11434", "http://localhost:11434"},
		{"http://127.0.0.1:8080/v1/", "http://127.0.0.1:8080/v1"},
		{"http://[::1]:9000/v1", "http://[::1]:9000/v1"},
		{"https://Example.Invalid/V1/", "https://example.invalid/V1"},
	}
	for _, test := range cases {
		store := openStore(t, t.TempDir())
		doc := fictionalDocument()
		doc.Catalog.Providers[0].URL = test.raw
		snapshot := mustSave(t, store, 0, doc, nil)
		if got := snapshot.Document.Catalog.Providers[0].URL; got != test.want {
			t.Fatalf("provider URL %q normalised to %q, want %q", test.raw, got, test.want)
		}
	}
}

func TestSaveDropsStaleModelReferences(t *testing.T) {
	store := openStore(t, t.TempDir())
	doc := fictionalDocument()
	doc.Catalog.Providers[0].Enabled = false
	doc.Catalog.Providers[0].Models[0].Tools = true
	doc.Catalog.Providers[0].Models[1].Tools = true
	doc.Catalog.Providers[0].Models[1].Context = new(int)
	snapshot := mustSave(t, store, 0, doc, nil)
	catalog := snapshot.Document.Catalog
	if catalog.DefaultModel != "" {
		t.Fatalf("default model = %q, a disabled provider cannot be the default", catalog.DefaultModel)
	}
	if snapshot.Document.Preferences.ASRAdapter != "deepseek" || snapshot.Document.Preferences.TTS != "" {
		t.Fatal("disabling a model provider must not disable the independent ASR adapter")
	}
	tts := catalog.Providers[0].Models[1]
	if tts.Tools || tts.Context != nil {
		t.Fatal("a speech model must not keep chat capabilities or a token limit")
	}
	if output := catalog.Providers[0].Models[0].Output; output == nil || *output != 8192 {
		t.Fatalf("chat output limit = %v, want 8192", output)
	}
}

func TestFailedDocumentWriteRestoresCredentials(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	const endpoint = "https://example.invalid/v1"
	saved := mustSave(t, store, 0, fictionalDocument(), map[string]string{"fictional": fictionalCredential})
	// A directory cannot be replaced by a file, so the document write fails
	// after the credentials have already been written.
	docPath := filepath.Join(dir, settingsDir, documentFile)
	if err := os.Remove(docPath); err != nil {
		t.Fatalf("remove stored document: %v", err)
	}
	if err := os.Mkdir(docPath, 0o700); err != nil {
		t.Fatalf("block the stored document: %v", err)
	}
	if _, err := store.Save(saved.Version, fictionalDocument(), map[string]string{"fictional": ""}); err == nil {
		t.Fatal("a save that cannot write the document must fail")
	}
	// The document on disk still belongs to the previous version, so the
	// credential it refers to must still be there.
	requireSecret(t, store, "fictional", ProtocolCompatible, endpoint, fictionalCredential)
	if version := store.Snapshot().Version; version != saved.Version {
		t.Fatalf("version = %d after a failed save, want %d", version, saved.Version)
	}
}

func TestOversizedDocumentIsRefused(t *testing.T) {
	store := openStore(t, t.TempDir())
	doc := fictionalDocument()
	doc.Memories = nil
	for i := range 300 {
		doc.Memories = append(doc.Memories, Note{
			ID:    fmt.Sprintf("note-%d", i),
			Scope: "虚构项目",
			Body:  strings.Repeat("记", 6000),
			Time:  int64(i),
		})
	}
	if _, err := store.Save(0, doc, nil); err == nil {
		t.Fatal("a document too large to read back must not be written")
	}
	if version := store.Snapshot().Version; version != 0 {
		t.Fatalf("version = %d after a refused save, want 0", version)
	}
}

func TestOpenRejectsUnreadableStoredDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, settingsDir)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatalf("create settings directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, documentFile), []byte("{\"version\":"), 0o600); err != nil {
		t.Fatalf("write settings file: %v", err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("an unreadable stored document must be reported")
	}
	if err := os.WriteFile(filepath.Join(path, documentFile),
		[]byte(`{"version":3,"document":{"preferences":{"fontSize":99}}}`), 0o600); err != nil {
		t.Fatalf("write settings file: %v", err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("a stored document that fails validation must be reported")
	}
}

func TestOpenRejectsSymbolicLinks(t *testing.T) {
	dir := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), documentFile)
	doc := fictionalDocument()
	if err := os.MkdirAll(filepath.Dir(elsewhere), 0o700); err != nil {
		t.Fatalf("create target directory: %v", err)
	}
	store := openStore(t, dir)
	snapshot := mustSave(t, store, 0, doc, nil)
	raw, err := json.Marshal(documentRecord{Version: snapshot.Version, Document: snapshot.Document})
	if err != nil {
		t.Fatalf("encode document: %v", err)
	}
	if err = os.WriteFile(elsewhere, raw, 0o600); err != nil {
		t.Fatalf("write target document: %v", err)
	}
	link := filepath.Join(dir, settingsDir, documentFile)
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove stored document: %v", err)
	}
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("a symbolic link must not be followed as the settings document")
	}
}

func TestOpenRequiresDataDirectory(t *testing.T) {
	if _, err := Open(""); err == nil {
		t.Fatal("an empty data directory must be refused")
	}
}

func expectKeys(t *testing.T, label string, value map[string]any, want ...string) {
	t.Helper()
	got := make([]string, 0, len(value))
	for key := range value {
		got = append(got, key)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s keys = %v, want %v", label, got, want)
	}
}

func child(t *testing.T, parent map[string]any, key string) map[string]any {
	t.Helper()
	value, ok := parent[key].(map[string]any)
	if !ok {
		t.Fatalf("%s is not an object", key)
	}
	return value
}

func list(t *testing.T, parent map[string]any, key string) []any {
	t.Helper()
	value, ok := parent[key].([]any)
	if !ok || len(value) == 0 {
		t.Fatalf("%s is not a non-empty array", key)
	}
	return value
}
