package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/asr"
)

const (
	settingsDir  = "settings"
	documentFile = "settings.json"
	secretsFile  = "secrets.bin"
)

// Limits keep a document, or a credential, from growing without bound. They
// are deliberately generous: every field the settings pages can produce fits.
const (
	maxDocumentSize      = 4 << 20
	maxSecretFileSize    = 4 << 20
	maxSecretLength      = 8192
	minLeakCheckLength   = 8
	maxProviders         = 64
	maxModelsPerProvider = 500
	maxRoles             = 64
	maxMemories          = 2000
	maxIDLength          = 64
	maxNameLength        = 200
	maxURLLength         = 2048
	maxPromptLength      = 20000
	maxNoteLength        = 20000
	maxSkillsLength      = 2000
	maxChannelValue      = 512
	maxScopeLength       = 1024
	maxTokenLimit        = 10_000_000
	maxNoteIDLength      = 128
)

// Accepted enum values. Every list mirrors the options the settings pages can
// produce, so a value outside them is a caller bug rather than a newer UI.
var (
	fontSizes        = []int{13, 14, 15, 16}
	sendKeyValues    = []string{SendKeyEnter, SendKeyCtrlEnter}
	permissionValues = []string{PermissionReadOnly, PermissionReadWrite, PermissionAuto, PermissionFull}
	modeValues       = []string{ModeFresh, ModeProject, ModeHistory}
	rateValues       = []string{"0.75×", RateDefault, "1.25×", "1.5×", "2×"}
	protocolValues   = []string{ProtocolOpenAI, ProtocolCompatible, ProtocolAnthropic, ProtocolGemini, ProtocolOllama}
	kindValues       = []string{KindChat, KindTTS, KindEmbedding}
	appearanceModes  = []string{AppearanceLight, AppearanceDark, AppearanceSystem, AppearanceCustom}
	densityValues    = []string{DensityCompact, DensityStandard, DensityComfortable}
)

var (
	// idPattern is the identifier rule of cleanCatalog in src/lib/models.ts.
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	accentPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	digitsPattern = regexp.MustCompile(`^[0-9]+$`)
	// scopePattern matches the allowed-user list rule of validateField in
	// src/settings/channelData.tsx.
	scopePattern = regexp.MustCompile(`^[\w@.:-]+(?:[,，\s]+[\w@.:-]+)*$`)
)

// documentRecord is the on-disk shape of the settings document.
type documentRecord struct {
	Version  int64    `json:"version"`
	Document Document `json:"document"`
}

// Store persists one data directory's settings. The data directory belongs to
// the trusted host, which already serializes access with its own lock, so the
// store only guards its own state and its own version counter.
type Store struct {
	loginMu     sync.Mutex
	logins      map[string]loginAdapter
	modelsDev   *modelsDevCache
	environment atomic.Pointer[Environment]
	mu          sync.Mutex
	dir         string
	secrets     secretBox

	version int64
	doc     Document
	entries map[string]secretEntry
}

// Open prepares the settings store under dataDir. It owns only the "settings"
// subdirectory: everything it writes stays inside it, and a data directory
// that does not exist yet is created with it. A store that has never been
// saved reads as [DefaultSnapshot]; a stored document that cannot be parsed or
// validated is reported as an error instead of being replaced with defaults.
func Open(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("settings: data directory is required")
	}
	root := filepath.Clean(dataDir)
	dir := filepath.Join(root, settingsDir)
	for _, path := range []string{root, dir} {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("settings: inspect %s: %w", filepath.Base(path), err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("settings: %s must not be a symbolic link", filepath.Base(path))
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("settings: %s is not a directory", filepath.Base(path))
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("settings: create settings directory: %w", err)
	}
	if err := protectPath(dir); err != nil {
		return nil, err
	}
	s := &Store{logins: loginAdapters(), dir: dir, secrets: newSecretBox(dir), doc: DefaultDocument(), entries: map[string]secretEntry{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.environment.Store(s.doc.Preferences.Environment)
	return s, nil
}

func (s *Store) load() error {
	raw, ok, err := readFileLimited(filepath.Join(s.dir, documentFile), maxDocumentSize)
	if err != nil {
		return err
	}
	if ok {
		var record documentRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return errors.New("settings: stored settings are not readable")
		}
		if record.Version < 0 {
			return errors.New("settings: stored settings version is invalid")
		}
		doc, err := cleanDocument(record.Document)
		if err != nil {
			return fmt.Errorf("settings: stored settings are invalid: %w", err)
		}
		s.doc, s.version = doc, record.Version
	}
	entries, err := s.secrets.load()
	if err != nil {
		return err
	}
	s.entries = s.bindEntries(entries)
	// On systems with process-only secret storage the connection can outlive
	// its login. Keep the imported models editable without allowing a stale
	// default to issue requests or blocking unrelated preference changes.
	lostLogin := false
	for i := range s.doc.Catalog.Providers {
		p := &s.doc.Catalog.Providers[i]
		if p.Enabled && loginType(p.Preset) != "" && !s.loginState(s.entries[p.ID]).granted {
			p.Enabled, lostLogin = false, true
		}
	}
	if lostLogin {
		s.doc, err = cleanDocument(s.doc)
	}
	return err
}

// Snapshot returns the current version, document and IDs with a configured
// credential. The result is a deep copy; mutating it never reaches the
// store, and it never contains credential bodies.
func (s *Store) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

// LockVersion holds the sampled settings steady for a short admission write.
// Acquire it only after model resolution. Never call Store while holding it.
func (s *Store) LockVersion(version int64) (func(), error) {
	s.mu.Lock()
	if version != s.version {
		s.mu.Unlock()
		return nil, ErrConflict
	}
	return s.mu.Unlock, nil
}

// Save stores doc and the credential changes in secrets as the next version.
// version must be the version the caller read, otherwise Save returns
// [ErrConflict] and changes nothing. A key omitted from secrets keeps the
// credential already stored, and an empty value clears it; a credential is also
// dropped when its provider is removed or its protocol or URL changes.
func (s *Store) Save(version int64, doc Document, secrets map[string]string) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if version != s.version {
		return Snapshot{}, ErrConflict
	}
	clean, err := cleanDocument(doc)
	if err != nil {
		return Snapshot{}, err
	}
	entries, err := s.mergeSecrets(clean, secrets)
	if err != nil {
		return Snapshot{}, err
	}
	if err := checkCredentialLeak(clean, credentialValues(s.entries, entries, secrets)); err != nil {
		return Snapshot{}, err
	}
	for id, current := range s.entries {
		if current.Preset != "" && entries[id] != current && s.loginState(current).access != "" {
			return Snapshot{}, ErrSignOut
		}
	}
	for _, p := range clean.Catalog.Providers {
		if loginType(p.Preset) != "" && p.Enabled && !s.loginState(entries[p.ID]).granted {
			return Snapshot{}, ErrSignIn
		}
	}
	return s.commitLocked(clean, entries)
}

func (s *Store) commitLocked(clean Document, entries map[string]secretEntry) (Snapshot, error) {
	raw, err := json.MarshalIndent(documentRecord{Version: s.version + 1, Document: clean}, "", "  ")
	if err != nil {
		return Snapshot{}, fmt.Errorf("settings: encode settings: %w", err)
	}
	raw = append(raw, '\n')
	// A document that cannot be read back must not be written, or the store
	// would refuse to reopen after a successful save.
	if len(raw) > maxDocumentSize {
		return Snapshot{}, fmt.Errorf("settings: document is larger than %d bytes", maxDocumentSize)
	}
	// Credentials first: the document version is the commit point, so a failed
	// document write leaves the previous version readable.
	if err := s.secrets.save(entries); err != nil {
		return Snapshot{}, err
	}
	if err := writeFileAtomic(filepath.Join(s.dir, documentFile), raw); err != nil {
		// Put the stored credentials back in step with the document that is
		// still on disk.
		if restore := s.secrets.save(s.entries); restore != nil {
			return Snapshot{}, fmt.Errorf("%w (and stored credentials could not be restored: %v)", err, restore)
		}
		return Snapshot{}, err
	}
	s.version++
	s.doc = clean
	s.environment.Store(clean.Preferences.Environment)
	s.entries = entries
	return s.snapshotLocked(), nil
}

// Secret returns the credential stored for id, or an empty string when none is
// stored. It is meant for the backend only. A provider credential is released
// only when protocol and url still match the ones it was saved with, so a
// credential can never be read for a different endpoint; a Bot channel
// credential, keyed by [ChannelSecretKey], is released only for a lookup that
// names no endpoint.
func (s *Store) Secret(id, protocol, url string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[strings.TrimSpace(id)]
	if !ok || entry.Preset != "" {
		return "", nil
	}
	if entry.Channel != "" {
		if protocol != "" || strings.TrimSpace(url) != "" {
			return "", nil
		}
		return entry.Value, nil
	}
	if entry.Protocol != protocol || entry.URL != normalizeURL(url) {
		return "", nil
	}
	return entry.Value, nil
}

// SecretsEphemeral reports whether credentials are held only in memory for
// this process. On Windows DPAPI keeps them across restarts and this is false;
// elsewhere a host should tell the user that credentials must be entered again
// after a restart.
func (s *Store) SecretsEphemeral() bool { return s.secrets.ephemeral() }

func (s *Store) snapshotLocked() Snapshot {
	var signedIn []string
	for _, p := range s.doc.Catalog.Providers {
		if entry := s.entries[p.ID]; entry.Preset != "" && s.loginState(entry).access != "" {
			signedIn = append(signedIn, p.ID)
		}
	}
	return Snapshot{
		SignedIn:   signedIn,
		Version:    s.version,
		Document:   cloneDocument(s.doc),
		Configured: s.configuredLocked(),
	}
}

// configuredLocked lists the IDs with a usable credential, sorted so
// two reads of the same state compare equal.
func (s *Store) configuredLocked() []string {
	ids := make([]string, 0, len(s.entries))
	for id, binding := range credentialBindings(s.doc.Catalog) {
		if entry, ok := s.entries[id]; ok && entry.Channel == "" && entry.Protocol == binding.Protocol && entry.URL == binding.URL && entry.Preset == binding.Preset &&
			(entry.Preset == "" || s.loginState(entry).granted) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// ASR keys have their own namespace and are bound to the registered endpoint.
// Disabling recognition leaves the key available until the user clears it.
func credentialBindings(catalog Catalog) map[string]secretEntry {
	bindings := make(map[string]secretEntry, len(catalog.Providers))
	for _, provider := range catalog.Providers {
		binding := secretEntry{Protocol: provider.Protocol, URL: normalizeURL(provider.URL)}
		if loginType(provider.Preset) != "" {
			binding.Preset = provider.Preset
		}
		bindings[provider.ID] = binding
	}
	for _, adapter := range asr.List() {
		bindings[adapter.SecretKey()] = secretEntry{Protocol: "asr", URL: adapter.Endpoint}
	}
	return bindings
}

func (s *Store) bindEntries(entries map[string]secretEntry) map[string]secretEntry {
	providers := credentialBindings(s.doc.Catalog)
	out := make(map[string]secretEntry, len(entries))
	for key, entry := range entries {
		if entry.Channel != "" {
			if _, ok := channelSecretField(entry.Channel, entry.Field); ok {
				out[key] = entry
			}
			continue
		}
		if key == hostKeyPrefix+entry.Preset && s.loginAdapter(entry.Preset) != nil {
			out[key] = entry
			continue
		}
		provider, ok := providers[key]
		if !ok || provider.Preset != entry.Preset || provider.Protocol != entry.Protocol || provider.URL != entry.URL {
			continue
		}
		out[key] = entry
	}
	return out
}

// mergeSecrets folds the requested credential changes into the stored ones.
func (s *Store) mergeSecrets(doc Document, secrets map[string]string) (map[string]secretEntry, error) {
	bindings := credentialBindings(doc.Catalog)
	next := make(map[string]secretEntry, len(s.entries)+len(secrets))
	// Omitted keys keep their credential, but only while the provider they were
	// saved for is still there with the same protocol and endpoint.
	for key, entry := range s.entries {
		if entry.Channel != "" {
			if _, ok := channelSecretField(entry.Channel, entry.Field); ok {
				next[key] = entry
			}
			continue
		}
		if key == hostKeyPrefix+entry.Preset && s.loginAdapter(entry.Preset) != nil {
			next[key] = entry
			continue
		}
		binding, ok := bindings[key]
		if !ok || binding.Preset != entry.Preset || binding.Protocol != entry.Protocol || binding.URL != entry.URL {
			continue
		}
		next[key] = entry
	}
	for key, value := range secrets {
		id := strings.TrimSpace(key)
		if id == "" || strings.HasPrefix(id, hostKeyPrefix) || bindings[id].Preset != "" {
			return nil, errors.New("settings: invalid credential target")
		}
		if strings.TrimSpace(value) == "" {
			// An explicit empty value clears the credential.
			delete(next, id)
			continue
		}
		if err := checkSecretValue(id, value); err != nil {
			return nil, err
		}
		if binding, ok := bindings[id]; ok {
			next[id] = secretEntry{Value: value, Protocol: binding.Protocol, URL: binding.URL}
			continue
		}
		channel, field, ok := parseChannelSecretKey(id)
		if !ok {
			return nil, fmt.Errorf("settings: credential %s does not belong to a provider, ASR adapter or Bot channel field", id)
		}
		if _, ok := channelSecretField(channel, field); !ok {
			return nil, fmt.Errorf("settings: credential %s does not belong to a Bot channel secret field", id)
		}
		next[id] = secretEntry{Value: value, Channel: channel, Field: field}
	}
	return next, nil
}

func checkSecretValue(id, value string) error {
	if len(value) > maxSecretLength {
		return fmt.Errorf("settings: credential %s is too long", id)
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("settings: credential %s must not start or end with whitespace", id)
	}
	if hasControl(value) {
		return fmt.Errorf("settings: credential %s must not contain control characters", id)
	}
	return nil
}

// credentialValues lists every credential value the store holds or is about to
// hold, so a document cannot carry one of them in clear text. Values that are
// about to be replaced are included: a credential that is leaving the store
// must not be written into the document on the way out.
func credentialValues(previous, next map[string]secretEntry, secrets map[string]string) []string {
	seen := make(map[string]bool, len(next))
	values := make([]string, 0, len(next)+len(secrets))
	add := func(value string) {
		if len(value) < minLeakCheckLength || seen[value] {
			return
		}
		seen[value] = true
		values = append(values, value)
	}
	for _, entries := range []map[string]secretEntry{previous, next} {
		for _, entry := range entries {
			add(entry.Value)
		}
	}
	for _, value := range secrets {
		add(strings.TrimSpace(value))
	}
	return values
}

// checkCredentialLeak refuses a document that carries a credential in a
// provider URL, a model name or a Bot channel record, where it would be stored
// in clear text.
func checkCredentialLeak(doc Document, values []string) error {
	for _, value := range values {
		for _, provider := range doc.Catalog.Providers {
			if strings.Contains(provider.URL, value) {
				return fmt.Errorf("settings: provider %s URL contains a credential", provider.ID)
			}
			for _, model := range provider.Models {
				if strings.Contains(model.Request, value) || strings.Contains(model.Name, value) {
					return fmt.Errorf("settings: provider %s model entry contains a credential", provider.ID)
				}
			}
		}
		for id, record := range doc.Channels {
			for field, raw := range record {
				if text, ok := raw.(string); ok && strings.Contains(text, value) {
					return fmt.Errorf("settings: Bot channel %s field %s contains a credential", id, field)
				}
			}
		}
	}
	return nil
}

func parseChannelSecretKey(key string) (channel, field string, ok bool) {
	rest, found := strings.CutPrefix(key, "channel:")
	if !found {
		return "", "", false
	}
	channel, field, found = strings.Cut(rest, ":")
	if !found || channel == "" || field == "" {
		return "", "", false
	}
	return channel, field, true
}

// channelSpec lists the public record fields of one Bot channel, from
// src/settings/channelData.tsx. Secret and callback URL fields are not part of
// the settings document at all.
type channelSpec struct {
	modes  []string
	public map[string]string
}

var channelSpecs = map[string]channelSpec{
	"qq": {
		modes:  []string{"socket", "webhook"},
		public: map[string]string{"appId": "number"},
	},
	"telegram": {
		modes:  []string{"polling", "webhook"},
		public: map[string]string{},
	},
	"discord": {
		modes:  []string{"gateway"},
		public: map[string]string{"appId": "number", "guildId": "number", "channelId": "number"},
	},
	"feishu": {
		modes:  []string{"long", "callback"},
		public: map[string]string{"appId": "text"},
	},
	"dingtalk": {
		modes:  []string{"stream"},
		public: map[string]string{"clientId": "text", "robotCode": "text"},
	},
}

var channelSecrets = map[string][]string{
	"qq":       {"appSecret"},
	"telegram": {"botToken", "secretToken"},
	"discord":  {"botToken"},
	"feishu":   {"appSecret", "verificationToken", "encryptKey"},
	"dingtalk": {"clientSecret"},
}

func channelSecretField(channel, field string) (string, bool) {
	fields, ok := channelSecrets[channel]
	if !ok || !slices.Contains(fields, field) {
		return "", false
	}
	return field, true
}

func cleanDocument(doc Document) (Document, error) {
	catalog, err := cleanCatalog(doc.Catalog)
	if err != nil {
		return Document{}, err
	}
	preferences, err := cleanPreferences(doc.Preferences, catalog)
	if err != nil {
		return Document{}, err
	}
	appearance, err := cleanAppearance(doc.Appearance)
	if err != nil {
		return Document{}, err
	}
	memories, err := cleanMemories(doc.Memories)
	if err != nil {
		return Document{}, err
	}
	channels, err := cleanChannels(doc.Channels)
	if err != nil {
		return Document{}, err
	}
	return Document{
		Preferences: preferences,
		Catalog:     catalog,
		Appearance:  appearance,
		Memories:    memories,
		Channels:    channels,
	}, nil
}

func cleanPreferences(p Preferences, catalog Catalog) (Preferences, error) {
	env, err := cleanEnvironment(p.Environment)
	if err != nil {
		return Preferences{}, err
	}
	switch p.WindowsShell {
	case "", "git-bash", "wsl", "powershell":
	default:
		return Preferences{}, fmt.Errorf("settings: unsupported Windows shell %q", p.WindowsShell)
	}
	if !slices.Contains(fontSizes, p.FontSize) {
		return Preferences{}, fmt.Errorf("settings: unsupported font size %d", p.FontSize)
	}
	if !slices.Contains(sendKeyValues, p.SendKey) {
		return Preferences{}, fmt.Errorf("settings: unsupported send key %q", p.SendKey)
	}
	if !slices.Contains(permissionValues, p.Permission) {
		return Preferences{}, fmt.Errorf("settings: unsupported permission %q", p.Permission)
	}
	if !slices.Contains(modeValues, p.Mode) {
		return Preferences{}, fmt.Errorf("settings: unsupported conversation mode %q", p.Mode)
	}
	if p.ASRAdapter != "" && asr.Lookup(p.ASRAdapter) == nil {
		return Preferences{}, errors.New("settings: unsupported speech recognition adapter")
	}
	if !slices.Contains(rateValues, p.Rate) {
		return Preferences{}, fmt.Errorf("settings: unsupported speech rate %q", p.Rate)
	}
	voice, err := cleanText("voiceId", p.VoiceID, maxNameLength)
	if err != nil {
		return Preferences{}, err
	}
	roles, err := cleanRoles(p.Roles)
	if err != nil {
		return Preferences{}, err
	}
	var effort string
	for _, provider := range catalog.Providers {
		for _, model := range provider.Models {
			if model.ID == catalog.DefaultModel && slices.Contains(model.ReasoningLevels, p.ReasoningEffort) {
				effort = p.ReasoningEffort
			}
		}
	}
	return Preferences{
		Environment:     env,
		WindowsShell:    p.WindowsShell,
		ReasoningEffort: effort,
		FontSize:        p.FontSize,
		SendKey:         p.SendKey,
		Permission:      p.Permission,
		Mode:            p.Mode,
		Roles:           roles,
		Memory:          p.Memory,
		ASRAdapter:      p.ASRAdapter,
		TTS:             activeModelID(catalog, KindTTS, p.TTS),
		VoiceID:         voice,
		Rate:            p.Rate,
	}, nil
}

// Only exact, unedited defaults are migrated. A customized prompt belongs
// to its author, including the author's choice of language.
var legacyRolePrompts = map[string]string{
	"dev":      "在授权的工作树内实现改动，报告修改范围和实际运行的验证结果。",
	"review":   "检查当前差异，按严重程度列出问题、文件位置和复现条件。",
	"research": "定位一手资料，标明出处和未核实的结论。",
}

// cleanRoles fills in the built-in roles for an empty list, matching the
// frontend, which always shows the built-in roles when none were saved.
func cleanRoles(roles []Agent) ([]Agent, error) {
	if len(roles) == 0 {
		return BuiltInRoles(), nil
	}
	if len(roles) > maxRoles {
		return nil, fmt.Errorf("settings: at most %d roles are supported", maxRoles)
	}
	out := make([]Agent, 0, len(roles))
	seen := make(map[string]bool, len(roles))
	for _, role := range roles {
		id, err := cleanID("role", role.ID)
		if err != nil {
			return nil, err
		}
		if seen[id] {
			return nil, fmt.Errorf("settings: duplicate role id %q", id)
		}
		seen[id] = true
		name, err := cleanText("role name", role.Name, maxNameLength)
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, fmt.Errorf("settings: role %q needs a name", id)
		}
		job, err := cleanText("role job", role.Job, maxNameLength)
		if err != nil {
			return nil, err
		}
		model, err := cleanText("role model", role.Model, maxIDLength)
		if err != nil {
			return nil, err
		}
		// A role can follow different models. Check support only at spawn.
		if effort := role.ReasoningEffort; effort != nil {
			if *effort != "" && !core.ValidReasoningLevel(*effort) {
				return nil, fmt.Errorf("settings: role %q has an invalid reasoning effort", id)
			}
			role.ReasoningEffort = new(*effort)
		}
		prompt, err := cleanText("role prompt", role.Prompt, maxPromptLength)
		if err != nil {
			return nil, err
		}
		if old, ok := legacyRolePrompts[id]; ok && role.Prompt == old {
			prompt = workbench.BuiltinRolePrompt(id)
		}
		skills, err := cleanText("role skills", role.Skills, maxSkillsLength)
		if err != nil {
			return nil, err
		}
		limit := strings.TrimSpace(role.Limit)
		if limit != "" && !slices.Contains(permissionValues, limit) {
			return nil, fmt.Errorf("settings: role %q has an unsupported permission limit %q", id, role.Limit)
		}
		role.ID, role.Name, role.Job, role.Model = id, name, job, model
		role.Prompt, role.Skills, role.Limit = prompt, skills, limit
		out = append(out, role)
	}
	return out, nil
}

func cleanCatalog(c Catalog) (Catalog, error) {
	if len(c.Providers) > maxProviders {
		return Catalog{}, fmt.Errorf("settings: at most %d providers are supported", maxProviders)
	}
	ids := make(map[string]bool, len(c.Providers))
	providers := make([]Provider, 0, len(c.Providers))
	for _, provider := range c.Providers {
		clean, err := cleanProvider(provider, ids)
		if err != nil {
			return Catalog{}, err
		}
		providers = append(providers, clean)
	}
	// An empty reviewer follows the conversation. Keep a manual choice even
	// if disabled or deleted so it cannot silently route reviews elsewhere.
	approval := c.ApprovalModel
	if approval != "" {
		var err error
		if approval, err = cleanID("approval model", approval); err != nil {
			return Catalog{}, err
		}
	}
	saved := Catalog{Providers: providers}
	return Catalog{
		Providers:      providers,
		DefaultModel:   chatDefaultID(saved, c.DefaultModel),
		ToolModel:      activeModelID(saved, KindChat, c.ToolModel),
		ApprovalModel:  approval,
		EmbeddingModel: activeModelID(saved, KindEmbedding, c.EmbeddingModel),
	}, nil
}

func cleanProvider(p Provider, ids map[string]bool) (Provider, error) {
	id, err := cleanID("provider", p.ID)
	if err != nil {
		return Provider{}, err
	}
	if ids[id] {
		return Provider{}, fmt.Errorf("settings: duplicate provider or model id %q", id)
	}
	ids[id] = true
	name, err := cleanText("provider name", p.Name, maxNameLength)
	if err != nil {
		return Provider{}, err
	}
	if name == "" {
		return Provider{}, fmt.Errorf("settings: provider %q needs a name", id)
	}
	if !slices.Contains(protocolValues, p.Protocol) {
		return Provider{}, fmt.Errorf("settings: provider %q has an unsupported protocol %q", id, p.Protocol)
	}
	connection, err := modelProvider(p.Protocol, p.URL, p.Preset)
	endpoint := connection.Endpoint
	if err != nil {
		return Provider{}, fmt.Errorf("settings: provider %q: %w", id, err)
	}
	if len(p.Models) > maxModelsPerProvider {
		return Provider{}, fmt.Errorf("settings: provider %q has more than %d models", id, maxModelsPerProvider)
	}
	models := make([]Model, 0, len(p.Models))
	requests := make(map[string]bool, len(p.Models))
	for _, model := range p.Models {
		clean, err := cleanModel(model, id, ids, requests)
		if err != nil {
			return Provider{}, err
		}
		if connection.Adapter().Descriptor().ChatOnly && clean.Kind != KindChat {
			return Provider{}, errors.New("settings: expected a chat model")
		}
		if !connection.AcceptsModelRoute(clean.Route) {
			return Provider{}, errors.New("settings: incompatible model route")
		}
		if clean.Reasoning {
			clean.ReasoningLevels = connection.ReasoningLevels(clean.Request, clean.Route, model.ReasoningLevels)
		}
		models = append(models, clean)
	}
	return Provider{
		ID:       id,
		Name:     name,
		Protocol: p.Protocol,
		Preset:   p.Preset,
		URL:      endpoint,
		Enabled:  p.Enabled,
		Models:   models,
	}, nil
}

func cleanModel(m Model, provider string, ids, requests map[string]bool) (Model, error) {
	id, err := cleanID("model", m.ID)
	if err != nil {
		return Model{}, err
	}
	if ids[id] {
		return Model{}, fmt.Errorf("settings: duplicate provider or model id %q", id)
	}
	ids[id] = true
	if !slices.Contains(kindValues, m.Kind) {
		return Model{}, fmt.Errorf("settings: model %q has an unsupported kind %q", id, m.Kind)
	}
	request, err := cleanText("model request", m.Request, maxNameLength)
	if err != nil {
		return Model{}, err
	}
	if request == "" {
		return Model{}, fmt.Errorf("settings: model %q needs a request name", id)
	}
	if requests[request] {
		return Model{}, fmt.Errorf("settings: provider %q repeats the model request %q", provider, request)
	}
	requests[request] = true
	name, err := cleanText("model name", m.Name, maxNameLength)
	if err != nil {
		return Model{}, err
	}
	chat := m.Kind == KindChat
	if !chat {
		m.Route = ""
	}
	var overrides []string
	if chat {
		for _, field := range []string{"tools", "vision", "reasoning", "reasoningLevels", "context", "output"} {
			if slices.Contains(m.Overrides, field) {
				overrides = append(overrides, field)
			}
		}
	}
	return Model{
		Overrides: overrides,
		Route:     m.Route,
		ID:        id,
		Request:   request,
		Name:      name,
		Kind:      m.Kind,
		Enabled:   m.Enabled,
		Tools:     chat && m.Tools,
		Vision:    chat && m.Vision,
		Reasoning: chat && m.Reasoning,
		Context:   cleanTokenLimit(m.Context, m.Kind == KindChat || m.Kind == KindEmbedding, "context", id),
		Output:    cleanTokenLimit(m.Output, chat, "output", id),
	}, nil
}

// cleanTokenLimit keeps a token limit only for the kinds that have one and
// copies the value, so snapshots never share an integer with stored state.
func cleanTokenLimit(value *int, allowed bool, field, id string) *int {
	if !allowed || value == nil {
		return nil
	}
	limit := *value
	if limit <= 0 || limit > maxTokenLimit {
		limit = 0
	}
	if limit == 0 {
		return nil
	}
	return &limit
}

func cleanAppearance(a Appearance) (Appearance, error) {
	if !slices.Contains(appearanceModes, a.Mode) {
		return Appearance{}, fmt.Errorf("settings: unsupported appearance mode %q", a.Mode)
	}
	if !slices.Contains(densityValues, a.Density) {
		return Appearance{}, fmt.Errorf("settings: unsupported interface density %q", a.Density)
	}
	if !accentPattern.MatchString(a.Accent) {
		return Appearance{}, fmt.Errorf("settings: accent colour %q must be #rrggbb", a.Accent)
	}
	if a.Radius < 0 || a.Radius > 16 {
		return Appearance{}, fmt.Errorf("settings: control radius %d is out of range", a.Radius)
	}
	if a.RailWidth != 0 && a.RailWidth < 180 {
		return Appearance{}, fmt.Errorf("settings: rail width %d is out of range", a.RailWidth)
	}
	if a.DetailWidth != 0 && a.DetailWidth < 240 {
		return Appearance{}, fmt.Errorf("settings: detail width %d is out of range", a.DetailWidth)
	}
	a.Accent = strings.ToLower(a.Accent)
	return a, nil
}

func cleanMemories(notes []Note) ([]Note, error) {
	if len(notes) > maxMemories {
		return nil, fmt.Errorf("settings: at most %d memories are supported", maxMemories)
	}
	out := make([]Note, 0, len(notes))
	seen := make(map[string]bool, len(notes))
	for _, note := range notes {
		id := strings.TrimSpace(note.ID)
		if id == "" || len(id) > maxNoteIDLength || hasControl(id) {
			return nil, errors.New("settings: memory entry needs a usable id")
		}
		if seen[id] {
			return nil, fmt.Errorf("settings: duplicate memory id %q", id)
		}
		seen[id] = true
		scope, err := cleanText("memory scope", note.Scope, maxNameLength)
		if err != nil {
			return nil, err
		}
		if scope == "" {
			return nil, fmt.Errorf("settings: memory %q needs a scope", id)
		}
		body, err := cleanText("memory body", note.Body, maxNoteLength)
		if err != nil {
			return nil, err
		}
		if body == "" {
			return nil, fmt.Errorf("settings: memory %q has no content", id)
		}
		if note.Time < 0 {
			return nil, fmt.Errorf("settings: memory %q has a negative timestamp", id)
		}
		out = append(out, Note{ID: id, Scope: scope, Body: body, Time: note.Time})
	}
	return out, nil
}

// cleanChannels validates the Bot channel records. Only the public fields
// src/settings/channelData.tsx persists are accepted; a secret or a callback
// URL belongs elsewhere and is rejected rather than written in clear text.
func cleanChannels(records map[string]map[string]any) (map[string]map[string]any, error) {
	out := make(map[string]map[string]any, len(records))
	for id, record := range records {
		clean, err := cleanChannel(id, record)
		if err != nil {
			return nil, err
		}
		out[id] = clean
	}
	return out, nil
}

func cleanChannel(id string, record map[string]any) (map[string]any, error) {
	spec, ok := channelSpecs[id]
	if !ok {
		return nil, fmt.Errorf("settings: unknown Bot channel %q", id)
	}
	out := make(map[string]any, len(record))
	for key, raw := range record {
		switch key {
		case "enabled", "configured":
			flag, ok := raw.(bool)
			if !ok {
				return nil, fmt.Errorf("settings: Bot channel %q field %s must be a boolean", id, key)
			}
			out[key] = flag
		case "mode":
			mode, ok := raw.(string)
			if !ok || !slices.Contains(spec.modes, strings.TrimSpace(mode)) {
				return nil, fmt.Errorf("settings: Bot channel %q has an unsupported mode", id)
			}
			out[key] = strings.TrimSpace(mode)
		case "scope":
			scope, ok := raw.(string)
			if !ok {
				return nil, fmt.Errorf("settings: Bot channel %q scope must be a string", id)
			}
			scope = strings.TrimSpace(scope)
			if len(scope) > maxScopeLength || hasControl(scope) {
				return nil, fmt.Errorf("settings: Bot channel %q scope is too long", id)
			}
			if scope != "" && !scopePattern.MatchString(scope) {
				return nil, fmt.Errorf("settings: Bot channel %q scope must be a comma separated ID list", id)
			}
			out[key] = scope
		default:
			kind, ok := spec.public[key]
			if !ok {
				if slices.Contains(channelSecrets[id], key) || key == "callback" {
					return nil, fmt.Errorf("settings: Bot channel %q field %s is not stored in the settings document", id, key)
				}
				return nil, fmt.Errorf("settings: Bot channel %q has no field %s", id, key)
			}
			value, ok := raw.(string)
			if !ok {
				return nil, fmt.Errorf("settings: Bot channel %q field %s must be a string", id, key)
			}
			value = strings.TrimSpace(value)
			if len(value) > maxChannelValue || hasControl(value) {
				return nil, fmt.Errorf("settings: Bot channel %q field %s is too long", id, key)
			}
			if kind == "number" && value != "" && !digitsPattern.MatchString(value) {
				return nil, fmt.Errorf("settings: Bot channel %q field %s must be numeric", id, key)
			}
			out[key] = value
		}
	}
	return out, nil
}

// Preserve a valid selection even if a new provider appears earlier in the list.
func chatDefaultID(catalog Catalog, selected string) string {
	var first string
	for _, provider := range catalog.Providers {
		if !provider.Enabled {
			continue
		}
		for _, model := range provider.Models {
			if !model.Enabled || model.Kind != KindChat {
				continue
			}
			if model.ID == selected {
				return selected
			}
			if first == "" {
				first = model.ID
			}
		}
	}
	return first
}

// Explicit bindings are dropped if the model is unavailable or changes kind.
func activeModelID(catalog Catalog, kind, id string) string {
	if id == "" {
		return ""
	}
	for _, provider := range catalog.Providers {
		if !provider.Enabled {
			continue
		}
		for _, model := range provider.Models {
			if model.ID == id && model.Kind == kind && model.Enabled {
				return id
			}
		}
	}
	return ""
}

func cleanID(kind, raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > maxIDLength || !idPattern.MatchString(id) {
		return "", fmt.Errorf("settings: invalid %s id", kind)
	}
	return id, nil
}

func cleanText(field, raw string, limit int) (string, error) {
	value := strings.TrimSpace(raw)
	if len(value) > limit {
		return "", fmt.Errorf("settings: %s is longer than %d characters", field, limit)
	}
	if hasControl(value) {
		return "", fmt.Errorf("settings: %s must not contain control characters", field)
	}
	return value, nil
}

// cleanProviderURL accepts an https endpoint, or plain http for a loopback
// host such as a local Ollama. Credentials in the URL, a query or a fragment
// are refused, because the endpoint is stored in clear text.
func cleanProviderURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > maxURLLength {
		return "", errors.New("URL is required")
	}
	if hasControl(value) || strings.ContainsAny(value, " \\?#") {
		return "", errors.New("URL must not contain spaces, a query, a fragment or a user name")
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("URL is not usable")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	switch parsed.Scheme {
	case "https":
	case "http":
		if !loopbackHost(parsed.Hostname()) {
			return "", errors.New("URL must use https unless it points at this machine")
		}
	default:
		return "", errors.New("URL must use https")
	}
	return normalizeURL(value), nil
}

func loopbackHost(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return true
	}
	ip := net.ParseIP(lower)
	return ip != nil && ip.IsLoopback()
}

// normalizeURL compares endpoints by scheme, host and path so a cosmetic
// difference does not lose a credential, while a different host or path does.
func normalizeURL(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return value
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String()
}

func hasControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func cloneDocument(doc Document) Document {
	memories := make([]Note, 0, len(doc.Memories))
	memories = append(memories, doc.Memories...)
	channels := make(map[string]map[string]any, len(doc.Channels))
	for id, record := range doc.Channels {
		copied := make(map[string]any, len(record))
		for key, value := range record {
			copied[key] = value
		}
		channels[id] = copied
	}
	providers := make([]Provider, 0, len(doc.Catalog.Providers))
	for _, provider := range doc.Catalog.Providers {
		models := make([]Model, 0, len(provider.Models))
		for _, model := range provider.Models {
			copied := model
			copied.Overrides = slices.Clone(model.Overrides)
			copied.Context = cloneInt(model.Context)
			copied.ReasoningLevels = slices.Clone(model.ReasoningLevels)
			copied.Output = cloneInt(model.Output)
			models = append(models, copied)
		}
		copied := provider
		copied.Models = models
		providers = append(providers, copied)
	}
	roles := make([]Agent, 0, len(doc.Preferences.Roles))
	for _, role := range doc.Preferences.Roles {
		if role.ReasoningEffort != nil {
			role.ReasoningEffort = new(*role.ReasoningEffort)
		}
		roles = append(roles, role)
	}
	preferences := doc.Preferences
	preferences.Roles = roles
	preferences.Environment = preferences.Environment.clone()
	catalog := doc.Catalog
	catalog.Providers = providers
	return Document{
		Preferences: preferences,
		Catalog:     catalog,
		Appearance:  doc.Appearance,
		Memories:    memories,
		Channels:    channels,
	}
}

func cloneInt(value *int) *int {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

// readFileLimited reads a small file without following a symbolic link. It
// reports false when the file does not exist yet.
func readFileLimited(path string, limit int64) ([]byte, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("settings: inspect %s: %w", filepath.Base(path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("settings: %s must not be a symbolic link", filepath.Base(path))
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("settings: %s is not a regular file", filepath.Base(path))
	}
	if info.Size() > limit {
		return nil, false, fmt.Errorf("settings: %s is too large", filepath.Base(path))
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("settings: open %s: %w", filepath.Base(path), err)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, false, fmt.Errorf("settings: read %s: %w", filepath.Base(path), err)
	}
	if int64(len(raw)) > limit {
		return nil, false, fmt.Errorf("settings: %s is too large", filepath.Base(path))
	}
	return raw, true, nil
}

// writeFileAtomic writes data next to dest, flushes it, then swaps it in, so a
// reader either sees the previous file or the complete new one.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("settings: %s must not be a symbolic link", filepath.Base(path))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("settings: inspect %s: %w", filepath.Base(path), err)
	}
	temp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("settings: create temporary file: %w", err)
	}
	name := temp.Name()
	defer func() {
		if name != "" {
			os.Remove(name)
		}
	}()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return fmt.Errorf("settings: write %s: %w", filepath.Base(path), err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("settings: flush %s: %w", filepath.Base(path), err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("settings: close %s: %w", filepath.Base(path), err)
	}
	if err := protectPath(name); err != nil {
		return err
	}
	if err := replaceFile(name, path); err != nil {
		return err
	}
	name = ""
	return nil
}

// zeroBytes clears a plaintext buffer that is no longer needed. It is a
// best-effort measure, not a guarantee.
func zeroBytes(data []byte) {
	for i := range data {
		data[i] = 0
	}
}

// String keeps a credential out of logs and error messages.
func (e secretEntry) String() string { return "secretEntry(" + e.Protocol + " " + e.URL + ")" }
