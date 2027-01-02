// Package settings persists QuailHarness settings for a trusted desktop host.
//
// A [Store] owns the settings subdirectory of the data directory given to
// [Open]: one versioned snapshot document plus a separate credential store
// protected by the platform (DPAPI on Windows). Callers always receive deep
// copies, so a snapshot can be handed to a window without letting it mutate
// stored state, and every write is checked against the version it was read
// from.
package settings

import (
	"errors"

	"github.com/superquail/quailharness/app/workbench"
)

// ErrConflict reports that [Store.Save] was called with a version that is no
// longer the stored one. Callers should re-read the latest [Snapshot] before
// retrying.
var ErrConflict = errors.New("settings: snapshot version conflict")

// Persisted permission values, matching the keys of `permissions` in
// src/lib/preferences.ts. The values are part of the stored document.
const (
	PermissionReadOnly  = "工作区只读"
	PermissionReadWrite = "工作区读写"
	PermissionAuto      = "自动审批"
	PermissionFull      = "完全权限"
)

// Persisted conversation reference modes, matching `modes` in
// src/lib/preferences.ts.
const (
	ModeFresh   = "从零会话"
	ModeProject = "独立会话"
	ModeHistory = "项目连续"
)

// Persisted send key values.
const (
	SendKeyEnter     = "Enter"
	SendKeyCtrlEnter = "Ctrl + Enter"
)

// Speech rate labels offered by the voice settings page.
const RateDefault = "1×"

// Persisted provider protocols, matching `protocols` in src/lib/models.ts.
const (
	ProtocolOpenAI     = "openai"
	ProtocolCompatible = "compatible"
	ProtocolAnthropic  = "anthropic"
	ProtocolGemini     = "gemini"
	ProtocolOllama     = "ollama"
)

// Persisted model kinds, matching `kinds` in src/lib/models.ts.
const (
	KindChat      = "chat"
	KindTTS       = "tts"
	KindEmbedding = "embedding"
)

// Persisted appearance modes and densities, matching src/Appearance.tsx.
const (
	AppearanceLight  = "light"
	AppearanceDark   = "dark"
	AppearanceSystem = "system"
	AppearanceCustom = "custom"

	DensityCompact     = "compact"
	DensityStandard    = "standard"
	DensityComfortable = "comfortable"
)

// Snapshot is one consistent read of the persisted settings. Version increases
// by one on every successful [Store.Save]. Configured lists provider IDs and ASR credential keys
// that currently have a stored credential; it never carries credential bodies.
type Snapshot struct {
	Version    int64    `json:"version"`
	Document   Document `json:"document"`
	Configured []string `json:"configured"`
	SignedIn   []string `json:"signedIn,omitempty"`
}

// Document is the persisted settings document, aligned field by field with the
// TypeScript types in src/lib/preferences.ts, src/lib/models.ts and
// src/Appearance.tsx.
type Document struct {
	Preferences Preferences               `json:"preferences"`
	Catalog     Catalog                   `json:"catalog"`
	Appearance  Appearance                `json:"appearance"`
	Memories    []Note                    `json:"memories"`
	Channels    map[string]map[string]any `json:"channels"`
}

// Preferences mirrors the `Preferences` interface. Rate is the speech rate
// label the frontend stores, such as "1×".
type Preferences struct {
	Environment     *Environment `json:"environment,omitempty"`
	WindowsShell    string       `json:"windowsShell,omitempty"`
	ReasoningEffort string       `json:"reasoningEffort,omitempty"`
	FontSize        int          `json:"fontSize"`
	SendKey         string       `json:"sendKey"`
	Permission      string       `json:"permission"`
	Mode            string       `json:"mode"`
	Roles           []Agent      `json:"roles"`
	Memory          bool         `json:"memory"`
	ASRAdapter      string       `json:"asrAdapter"`
	TTS             string       `json:"tts"`
	VoiceID         string       `json:"voiceId"`
	Rate            string       `json:"rate"`
}

// Agent is one role in the Agents page. Limit is a permission value or the
// empty string for no extra restriction.
type Agent struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Job             string  `json:"job"`
	Model           string  `json:"model"`
	ReasoningEffort *string `json:"reasoningEffort,omitempty"`
	Prompt          string  `json:"prompt"`
	Skills          string  `json:"skills"`
	Limit           string  `json:"limit"`
	Delegate        bool    `json:"delegate"`
}

// Catalog is the provider and model catalog.
type Catalog struct {
	Providers      []Provider `json:"providers"`
	DefaultModel   string     `json:"defaultModel"`
	ToolModel      string     `json:"toolModel,omitempty"`
	ApprovalModel  string     `json:"approvalModel,omitempty"`
	EmbeddingModel string     `json:"embeddingModel,omitempty"`
}

// Provider is one model provider. Credentials are never part of it: they are
// passed separately to [Store.Save] and read back with [Store.Secret].
type Provider struct {
	// UI hints only appear on host-provided templates, never in a saved connection.
	Auth       string  `json:"auth,omitempty"`
	LoginLabel string  `json:"loginLabel,omitempty"`
	LoginHint  string  `json:"loginHint,omitempty"`
	ChatOnly   bool    `json:"chatOnly,omitempty"`
	After      string  `json:"after,omitempty"`
	Preset     string  `json:"preset,omitempty"`
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Protocol   string  `json:"protocol"`
	URL        string  `json:"url"`
	Enabled    bool    `json:"enabled"`
	Models     []Model `json:"models"`
}

// Model is one model entry. Context and Output are pointers so an absent limit
// round-trips as JSON null like the frontend's `number | null`.
type Model struct {
	// Overrides names the fields explicitly set by the user, including false
	// and cleared limits. The normal fields contain the effective values.
	Overrides       []string `json:"overrides,omitempty"`
	ReasoningLevels []string `json:"reasoningLevels,omitempty"`
	Route           string   `json:"route,omitempty"`
	ID              string   `json:"id"`
	Request         string   `json:"request"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Enabled         bool     `json:"enabled"`
	Tools           bool     `json:"tools"`
	Vision          bool     `json:"vision"`
	Reasoning       bool     `json:"reasoning"`
	Context         *int     `json:"context"`
	Output          *int     `json:"output"`
}

// Appearance mirrors the appearance settings stored by src/Appearance.tsx.
type Appearance struct {
	Mode    string `json:"mode"`
	Density string `json:"density"`
	Accent  string `json:"accent"`
	Radius  int    `json:"radius"`
	// Zero leaves the panel width at the client's default.
	RailWidth   int `json:"railWidth,omitempty"`
	DetailWidth int `json:"detailWidth,omitempty"`
}

// Note is one memory entry.
type Note struct {
	ID    string `json:"id"`
	Scope string `json:"scope"`
	Body  string `json:"body"`
	Time  int64  `json:"time"`
}

// BuiltInRoles returns fresh copies of the roles the frontend ships with, from
// `builtInRoles` in src/lib/preferences.ts.
func BuiltInRoles() []Agent {
	return []Agent{
		{
			ID:     "dev",
			Name:   "开发工程师",
			Job:    "实现改动，运行验证",
			Prompt: workbench.BuiltinRolePrompt("dev"),
			Limit:  PermissionReadWrite,
		},
		{
			ID:     "review",
			Name:   "代码审阅",
			Job:    "检查差异与回归风险",
			Prompt: workbench.BuiltinRolePrompt("review"),
			Limit:  PermissionReadOnly,
		},
		{
			ID:     "research",
			Name:   "研究员",
			Job:    "查阅资料，核对来源",
			Prompt: workbench.BuiltinRolePrompt("research"),
			Limit:  PermissionReadOnly,
		},
	}
}

// DefaultPreferences mirrors `defaults` in src/lib/preferences.ts. The default
// permission is read-write; a host may still cap the effective permission it
// grants at startup.
func DefaultPreferences() Preferences {
	return Preferences{
		Environment: DefaultEnvironment(),
		FontSize:    14,
		SendKey:     SendKeyEnter,
		Permission:  PermissionReadWrite,
		Mode:        ModeProject,
		Roles:       BuiltInRoles(),
		Memory:      false,
		TTS:         "",
		VoiceID:     "",
		Rate:        RateDefault,
	}
}

// DefaultAppearance mirrors `defaults` in src/Appearance.tsx.
func DefaultAppearance() Appearance {
	return Appearance{
		Mode:    AppearanceLight,
		Density: DensityStandard,
		Accent:  "#3756b9",
		Radius:  6,
	}
}

// DefaultDocument is the document a fresh data directory starts with. The
// catalog is empty: no sample providers or models are invented.
func DefaultDocument() Document {
	return Document{
		Preferences: DefaultPreferences(),
		Catalog:     Catalog{Providers: []Provider{}, DefaultModel: ""},
		Appearance:  DefaultAppearance(),
		Memories:    []Note{},
		Channels:    map[string]map[string]any{},
	}
}

// DefaultSnapshot is the snapshot of a data directory that has never been
// saved.
func DefaultSnapshot() Snapshot {
	return Snapshot{Version: 0, Document: DefaultDocument(), Configured: []string{}}
}

// ChannelSecretKey is the key to use in the secrets map passed to
// [Store.Save] for a Bot channel credential. Channel records in the document
// hold only public fields, so any field typed as a secret in
// src/settings/channelData.tsx belongs here instead; the backend reads it back
// with Secret(key, "", "") because a Bot credential is not bound to an
// endpoint.
func ChannelSecretKey(channel, field string) string {
	return "channel:" + channel + ":" + field
}
