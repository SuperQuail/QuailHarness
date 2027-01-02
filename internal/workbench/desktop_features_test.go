package workbench

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/superquail/quailharness/app"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestWorkspaceIssueDoesNotExposeDiagnostics(t *testing.T) {
	for cause, want := range map[error]string{
		app.ErrToolSchemaConflict: "工具版本冲突",
		os.ErrPermission:          "工作区访问权限不足",
		os.ErrNotExist:            "找不到工作区文件或目录",
		core.ErrConflict:          "工作区加载失败",
	} {
		if got := workspaceIssue(errors.Join(cause, errors.New("sensitive diagnostic"))); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

// The list visible in Settings must not create accounts, models or grants.
func TestDesktopPresetsAndDirectory(t *testing.T) {
	h, p := probeHost(t, false)
	initial := p.ok(object{"op": "settingsGet"})
	templates := initial["presets"].([]any)
	if len(templates) != 16 || len(h.store().Snapshot().Document.Catalog.Providers) != 0 {
		t.Fatal("fresh host did not separate templates from saved providers")
	}
	subscription := templates[1].(object)
	if templates[0].(object)["id"] != "magpie" || subscription["id"] != app.ChatGPTSubscription ||
		subscription["after"] != "magpie" || subscription["auth"] != "siwc" || subscription["loginLabel"] != "Continue with ChatGPT" {
		t.Fatal("missing subscription metadata after Magpie")
	}
	for _, op := range []string{"settingsSignIn", "settingsSignOut"} {
		p.fail(object{"op": op, "preset": "openai", "providerID": "test"}, http.StatusBadRequest, "无效")
		p.fail(object{"op": op, "preset": app.ChatGPTSubscription, "providerID": "test", "url": "https://example.invalid"}, http.StatusBadRequest, "无效")
		p.fail(object{"op": op, "preset": app.ChatGPTSubscription, "providerID": "test", "secret": "fake"}, http.StatusBadRequest, "无效")
	}
	seen := map[string]bool{}
	for _, raw := range templates {
		preset := raw.(object)
		id := preset["id"].(string)
		if id == "" || seen[id] || preset["enabled"] != false || preset["preset"] != id || preset["protocol"] == "openai-compatible" {
			t.Fatalf("invalid preset %q", id)
		}
		seen[id] = true
	}
	if !seen["magpie"] || !seen["ollama"] || !seen["deepseek"] {
		t.Fatal("missing local or remote presets")
	}
	p.fail(object{"op": "pickDirectory"}, http.StatusForbidden, "未开放")
	p.fail(object{"op": "sshHosts"}, http.StatusForbidden, "未开放")
	p.fail(object{"op": "clone", "url": "https://example.invalid/sample.git"}, http.StatusForbidden, "未开放")
	h.pickDirectory = func() (string, error) { return "", nil }
	if result := p.ok(object{"op": "pickDirectory"}); result["root"] != "" {
		t.Fatal("cancelled picker returned a path")
	}
	h.pickDirectory = func() (string, error) { return "", errors.New("private detail") }
	p.fail(object{"op": "pickDirectory"}, http.StatusConflict, "原生窗口")
	root := t.TempDir()
	h.pickDirectory = func() (string, error) { return root, nil }
	chosen := p.ok(object{"op": "pickDirectory"})
	opened := p.ok(object{"op": "open", "root": chosen["root"]})
	if opened["workspaceID"] == "" || opened["workspaceID"] != p.ok(object{"op": "open", "root": root})["workspaceID"] {
		t.Fatal("reopening the same folder created a duplicate workspace")
	}
	state := p.ok(object{"op": "bootstrap"})
	projects := state["projects"].([]any)
	if len(projects) != 1 || projects[0].(object)["name"] != filepath.Base(root) || state["directoryPicker"] != true || state["cloneEnabled"] != false || state["sshEnabled"] != false || state["botStreaming"] != true {
		t.Fatal("directory selection, automatic naming or advertised host limits disagree")
	}
}

func TestDesktopModelPurposesSurviveReopen(t *testing.T) {
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc := providerDocument("gateway", "http://127.0.0.1:3425/v1", "talk", "Chat")
	provider := &doc.Catalog.Providers[0]
	provider.Preset = "magpie"
	provider.Models[0].Route = "openai-responses"
	provider.Models = append(provider.Models,
		settings.Model{ID: "helper", Request: "summary", Kind: settings.KindChat, Enabled: true},
		settings.Model{ID: "review", Request: "approve", Kind: settings.KindChat, Enabled: true},
		settings.Model{ID: "vector", Request: "embed", Kind: settings.KindEmbedding, Enabled: true})
	doc.Catalog.ToolModel, doc.Catalog.ApprovalModel, doc.Catalog.EmbeddingModel = "helper", "review", "vector"
	if _, err = store.Save(0, doc, nil); err != nil {
		t.Fatal(err)
	}
	store, err = settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	snap := store.Snapshot()
	cat := snap.Document.Catalog
	if cat.DefaultModel != "talk" || cat.ToolModel != "helper" || cat.ApprovalModel != "review" || cat.EmbeddingModel != "vector" || cat.Providers[0].Preset != "magpie" || cat.Providers[0].Models[0].Route != "openai-responses" {
		t.Fatal("a model purpose or route was lost on save, read, or snapshot copy")
	}
	snap.Document.Catalog.Providers[0].Models[2].Enabled = false
	snap.Document.Catalog.ToolModel = "vector"
	next, err := store.Save(snap.Version, snap.Document, nil)
	if err != nil {
		t.Fatal(err)
	}
	cat = next.Document.Catalog
	if cat.ApprovalModel != "review" || cat.ToolModel != "" || cat.DefaultModel != "talk" || cat.EmbeddingModel != "vector" {
		t.Fatal("disabled reviewer must stay explicit without affecting other purposes")
	}
	if reviewer := (catalog.SessionPolicy{}).Catalog(catalogSettings(cat)).Approval; reviewer.ModelID != "" || reviewer.FollowSession {
		t.Fatal("disabled reviewer was selected or silently replaced", reviewer)
	}
	for _, edit := range []func(*settings.Provider){
		func(p *settings.Provider) { p.Preset = "unknown" },
		func(p *settings.Provider) { p.Protocol = settings.ProtocolAnthropic },
		func(p *settings.Provider) { p.Models[0].Route = "https://example.invalid" },
		func(p *settings.Provider) { p.Preset = "openrouter" },
		func(p *settings.Provider) { p.Models[0].Route = "anthropic" },
	} {
		bad := store.Snapshot()
		edit(&bad.Document.Catalog.Providers[0])
		if _, err := store.Save(bad.Version, bad.Document, nil); err == nil {
			t.Fatal("invalid route was accepted")
		}
	}
}

func TestDesktopAttachmentSummary(t *testing.T) {
	parts, _, err := uploadParts(request{Text: "检查附件", Attachments: []uploadPart{
		textUpload("模块.go", "package example"), textUpload("README.md", "local body"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := displayMessage(core.Message{Role: "user", Parts: parts}); got != "检查附件\n附件 · 模块.go、README.md" {
		t.Fatalf("unexpected attachment presentation %q", got)
	}
	if got := displayMessage(core.Message{Role: "assistant", Text: "normal", Parts: parts}); got != "normal" {
		t.Fatal("non-user messages must not be rewritten")
	}
}

func TestDesktopPermissionBounds(t *testing.T) {
	for _, mode := range []core.AccessMode{core.ReadOnly, core.WorkspaceWrite, core.AutoApprove, core.FullAccess} {
		h, p := probeHost(t, false)
		h.mode = mode
		if h.maxPermission() != permissionName(mode) || h.allowsWrite() != (mode != core.ReadOnly) {
			t.Fatalf("incorrect ceiling %s", mode)
		}
		p.ok(object{"op": "open", "root": t.TempDir()})
		targets, err := h.targets(t.Context())
		if err != nil || len(targets) != 1 || targets[0].Mode != h.sessionMode() || (targets[0].Mode != core.ReadOnly && targets[0].Mode != core.WorkspaceWrite) {
			t.Fatalf("Bot inherited elevated session grant, host mode %s", mode)
		}
		p.fail(object{"op": "bootstrap", "mode": "full_access"}, http.StatusBadRequest, "请求无效")
		p.fail(object{"op": "send", "permission": "完全权限"}, http.StatusBadRequest, "请求无效")
	}
}
