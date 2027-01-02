package workbench

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app/bot"
	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/providerhttp"
	"github.com/superquail/quailharness/internal/settings"
)

// probeHost builds a host the way Serve does, without the loopback listener and
// without any provider on the machine.
func probeHost(t *testing.T, write bool) (*host, *probe) {
	t.Helper()
	t.Setenv("QH_API_KEY", "")
	t.Setenv("QH_MODEL", "")
	t.Setenv("QH_ENDPOINT", "")
	lm, id, _, err := model(false)
	if err != nil || lm != nil || id != "" {
		t.Fatalf("unconfigured environment must still open (lm=%v id=%q err=%v)", lm, id, err)
	}
	data := t.TempDir()
	if err := privateDir(data); err != nil {
		t.Fatal(err)
	}
	h := &host{mode: core.ReadOnly, life: t.Context(), dataDir: data}
	if write {
		h.mode = core.WorkspaceWrite
	}
	cfg := catalog.Config{DataDir: data, Engine: h.engineConfig(), WindowsShell: h.windowsShell, LocalPreferences: h.localPreferences}
	h.manager, err = catalog.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.manager.Close() })
	store, err := settings.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	h.setSettings(store)
	h.refreshLabel()
	h.bot, err = bot.Open(t.Context(), bot.Config{DataDir: data, Model: h.botModel(), Targets: h.targets, Engine: h.engine, ReadRun: h.readBotRun, OnChange: h.botChanged})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.bot.Close() })
	return h, &probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "probe-token", files: map[string][]byte{"/": []byte("index")}, call: h.call}}
}

// probe drives the authenticated endpoint exactly as the window does.
type probe struct {
	t *testing.T
	p *endpoint
}

func (c *probe) post(body object) (int, object) {
	c.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		c.t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/workbench", bytes.NewReader(raw))
	authorize(r, c.p.host, c.p.token)
	w := httptest.NewRecorder()
	c.p.ServeHTTP(w, r)
	var out object
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (c *probe) ok(body object) object {
	c.t.Helper()
	status, out := c.post(body)
	if status != http.StatusOK {
		c.t.Fatalf("%v: status %d %v", body["op"], status, out)
	}
	return out
}

func (c *probe) fail(body object, want int, contains string) string {
	c.t.Helper()
	status, out := c.post(body)
	if status != want {
		c.t.Fatalf("%v: status %d, want %d (%v)", body["op"], status, want, out)
	}
	msg, _ := out["error"].(string)
	if msg == "" || !strings.Contains(msg, contains) {
		c.t.Fatalf("%v: reason %q, want %q", body["op"], msg, contains)
	}
	return msg
}

// addProvider appends one enabled provider holding one chat model.
func addProvider(doc settings.Document, providerID, endpoint, modelID, name string) settings.Document {
	doc.Catalog.Providers = append(doc.Catalog.Providers, settings.Provider{
		ID: providerID, Name: providerID, Protocol: settings.ProtocolCompatible, URL: endpoint, Enabled: true,
		Models: []settings.Model{{ID: modelID, Request: modelID, Name: name, Kind: settings.KindChat, Enabled: true}},
	})
	return doc
}

// providerDocument is one enabled provider with its model selected.
func providerDocument(providerID, endpoint, modelID, name string) settings.Document {
	doc := addProvider(settings.DefaultDocument(), providerID, endpoint, modelID, name)
	doc.Catalog.DefaultModel = modelID
	return doc
}

// fakeProvider answers one chat completion per request and records the calls.
func fakeProvider(t *testing.T, reply string) (*httptest.Server, chan string) {
	t.Helper()
	seen := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		seen <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + reply + `"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(server.Close)
	return server, seen
}

// TestSettingsUnconfigured opens a host that has no provider at all: it serves
// the settings page and refuses to start work with a reason the window can show.
func TestSettingsUnconfigured(t *testing.T) {
	_, c := probeHost(t, false)
	got := c.ok(object{"op": "settingsGet"})
	if got["version"] != float64(0) || got["maxPermission"] != settings.PermissionReadOnly || got["demo"] != false || got["model"] != unconfiguredLabel {
		t.Fatalf("unexpected settings state %v", got)
	}
	if rows, ok := got["configured"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("configured %v", got["configured"])
	}
	if rows, ok := got["projects"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("projects %v", got["projects"])
	}
	doc, _ := got["document"].(object)
	if doc == nil || doc["catalog"] == nil {
		t.Fatalf("missing document %v", got["document"])
	}
	root := t.TempDir()
	space := c.ok(object{"op": "open", "root": root, "name": "alpha"})["id"].(string)
	c.fail(object{"op": "create", "workspaceID": space, "title": "direct"}, http.StatusConflict, "尚未配置模型")
	c.fail(object{"op": "bot", "key": rand.Text(), "text": "你好"}, http.StatusConflict, "尚未配置模型")
}

func TestSettingsModelHintsAndManualOverride(t *testing.T) {
	h, c := probeHost(t, false)
	// Use a saved preset with an unreachable endpoint. Manual entry must
	// consult the local metadata resolver without contacting that provider.
	doc := providerDocument("account", "https://provider.invalid/v1", "m", "custom")
	p := &doc.Catalog.Providers[0]
	p.Preset = "deepseek"
	p.Models[0].Request = "deepseek-flash"
	p.Models[0].Tools = false
	p.Models[0].Overrides = []string{"tools"}
	c.ok(object{"op": "settingsSave", "document": doc, "version": 0})
	q := object{"op": "settingsModelHints", "providerID": p.ID, "name": "deepseek-flash"}
	result := c.ok(q)["detail"].(object)
	if result["id"] != "deepseek-flash" || result["tools"] != true {
		t.Fatalf("missing automatic hint: %v", result)
	}
	snapshot := h.store().Snapshot()
	snapshot.Document.Catalog.Providers[0].Models[0].Overrides[0] = "vision"
	persisted := h.store().Snapshot().Document.Catalog.Providers[0].Models[0]
	if persisted.Tools || len(persisted.Overrides) != 1 || persisted.Overrides[0] != "tools" || snapshot.Version != 1 {
		t.Fatal("reading a hint changed the saved override")
	}
	q["secret"] = ""
	c.fail(q, http.StatusBadRequest, "请求内容无效")
	delete(q, "secret")
	q["name"] = "   "
	c.fail(q, http.StatusBadRequest, "请求内容无效")
}

func TestRecognitionSharedProviderIsVisibleWithoutSharingTheSecret(t *testing.T) {
	_, c := probeHost(t, false)
	doc := settings.DefaultDocument()
	doc.Catalog.Providers = []settings.Provider{{
		ID: "account", Name: "工作账号", Preset: "deepseek", Enabled: true,
		URL: "https://api.deepseek.com/v1", Protocol: settings.ProtocolCompatible,
	}}
	secret := rand.Text()
	saved := c.ok(object{"op": "settingsSave", "version": 0, "document": doc, "secrets": object{"account": secret}})
	for _, state := range []object{saved, c.ok(object{"op": "settingsGet"})} {
		raw, _ := json.Marshal(state)
		ids := state["configured"].([]any)
		if strings.Contains(string(raw), secret) || len(ids) != 1 || ids[0] != "account" {
			t.Fatal("shared credential was exposed or duplicated")
		}
		found := false
		for _, item := range state["speechAdapters"].([]any) {
			d := item.(object)
			if d["id"] == "deepseek" {
				found = d["sharedProvider"] == "工作账号"
			}
		}
		if !found {
			t.Fatal("missing shared provider name")
		}
	}
}

func TestRecognitionSettingsWithoutProviders(t *testing.T) {
	_, c := probeHost(t, false)
	initial := c.ok(object{"op": "settingsGet"})
	rows, ok := initial["speechAdapters"].([]any)
	if !ok || len(rows) == 0 {
		t.Fatal("missing adapter list")
	}
	var service object
	for _, value := range rows {
		row := value.(object)
		if row["id"] == "deepseek" {
			service = row
		}
	}
	if service["name"] != "DeepSeek" || service["kind"] != "asr" || service["maxSeconds"] != float64(120) ||
		service["captureSeconds"] != float64(maxCaptureSeconds) || service["secretKey"] != "asr:deepseek" || service["endpoint"] != nil {
		t.Fatalf("incorrect service descriptor: %v", service)
	}
	doc := settings.DefaultDocument()
	doc.Preferences.ASRAdapter = service["id"].(string)
	secret := rand.Text()
	saved := c.ok(object{"op": "settingsSave", "version": 0, "document": doc, "secrets": object{service["secretKey"].(string): secret}})
	raw, _ := json.Marshal(saved)
	if strings.Contains(string(raw), secret) || saved["model"] != unconfiguredLabel || saved["speechAdapters"] == nil ||
		saved["document"].(object)["preferences"].(object)["asrAdapter"] != service["id"] {
		t.Fatal("adapter was not saved independently of the catalog")
	}
	c.fail(object{"op": "transcribe", "modelID": "deepseek", "action": "audio/wav", "text": "AQID"}, http.StatusBadRequest, "请求无效")
	c.fail(object{"op": "transcribe", "adapterID": "other", "action": "audio/wav", "text": "AQID"}, http.StatusConflict, "设置")
	c.fail(object{"op": "transcribe", "adapterID": "deepseek", "action": "audio/wav", "text": "AQID"}, http.StatusBadRequest, "录音")
}

// TestSettingsSaveConflict stores one provider and rejects a stale document, so
// two windows can never overwrite each other.
func TestSettingsSaveConflict(t *testing.T) {
	_, c := probeHost(t, false)
	secret := "sk-probe-" + rand.Text()
	doc := providerDocument("p1", "https://provider.invalid/v1", "m1", "本地模型")
	saved := c.ok(object{"op": "settingsSave", "version": 0, "document": doc, "secrets": map[string]string{"p1": secret}})
	if saved["version"] != float64(1) {
		t.Fatalf("version %v", saved["version"])
	}
	if rows, _ := saved["configured"].([]any); len(rows) != 1 || rows[0] != "p1" {
		t.Fatalf("configured %v", saved["configured"])
	}
	if saved["model"] != "本地模型" {
		t.Fatalf("label %v", saved["model"])
	}
	raw, _ := json.Marshal(saved)
	if strings.Contains(string(raw), secret) {
		t.Fatal("credential reached the window")
	}
	// The same base version is refused, so a second window must reload first.
	c.fail(object{"op": "settingsSave", "version": 0, "document": doc}, http.StatusConflict, "重新载入")
	next := c.ok(object{"op": "settingsSave", "version": 1, "document": doc})
	if next["version"] != float64(2) {
		t.Fatalf("version %v", next["version"])
	}
	// Unknown fields are refused at any depth, so a document the host does not
	// understand never reaches the store.
	c.fail(object{"op": "settingsSave", "version": 2, "document": doc, "extra": true}, http.StatusBadRequest, "请求无效")
	c.fail(object{"op": "settingsSave", "version": 2, "document": map[string]any{"preferences": map[string]any{"hack": true}}}, http.StatusBadRequest, "请求无效")
	c.fail(object{"op": "settingsDiscover", "providerID": "p1", "url": "https://provider.invalid/v1", "protocol": settings.ProtocolOpenAI, "mode": "full_access"}, http.StatusBadRequest, "请求无效")
	denied := c.ok(object{"op": "settingsGet"})
	if denied["version"] != float64(2) {
		t.Fatalf("rejected save changed version %v", denied["version"])
	}
}

// TestSettingsDiscover lists models of a local provider and hides its failures.
func TestSettingsDiscover(t *testing.T) {
	_, c := probeHost(t, false)
	secret := "sk-discover-" + rand.Text()
	models := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m2"},{"id":"m1"}]}`))
	}))
	defer models.Close()
	got := c.ok(object{"op": "settingsDiscover", "providerID": "p1", "protocol": settings.ProtocolCompatible, "url": models.URL + "/v1", "secret": secret})
	found := map[string]bool{}
	for _, row := range got["models"].([]any) {
		found[row.(string)] = true
	}
	if len(found) != 2 || !found["m1"] || !found["m2"] {
		t.Fatalf("models %v", got["models"])
	}
	// A refusal keeps the address and the credential inside the host.
	msg := c.fail(object{"op": "settingsDiscover", "providerID": "p1", "protocol": settings.ProtocolCompatible, "url": models.URL + "/v1", "secret": "wrong-" + secret}, http.StatusConflict, "无法读取")
	raw, _ := json.Marshal(msg)
	if strings.Contains(string(raw), "127.0.0.1") || strings.Contains(string(raw), secret) {
		t.Fatalf("discovery leaked %s", raw)
	}
}

func TestSettingsDiscoverProxyFailure(t *testing.T) {
	models := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private response", http.StatusProxyAuthRequired)
	}))
	defer models.Close()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &host{settings: store}
	_, err = h.settingsDiscover(t.Context(), request{ProviderID: "p1", Protocol: settings.ProtocolCompatible, URL: models.URL + "/v1", Secret: new("private-token")})
	if err != providerhttp.ErrProxy {
		t.Fatal("discovery lost the proxy error or exposed provider details")
	}
}

// TestWindowContract lets only the allow-listed actions reach the window host.
func TestWindowContract(t *testing.T) {
	h, c := probeHost(t, false)
	// A browser launch has no window host: nothing may reach it.
	for _, body := range []object{
		{"op": "window", "action": "main.close"},
		{"op": "window", "action": "settings.open", "section": "model"},
	} {
		c.fail(body, http.StatusForbidden, "未开放")
	}
	var got [][2]string
	h.window = func(action, section string) error {
		got = append(got, [2]string{action, section})
		return nil
	}
	for _, body := range []object{
		{"op": "window", "action": "main.close"},
		{"op": "window", "action": "main.minimize"},
		{"op": "window", "action": "main.maximize"},
		{"op": "window", "action": "main.drag"},
		{"op": "window", "action": "settings.open", "section": "general"},
		{"op": "window", "action": "settings.close"},
		{"op": "window", "action": "settings.minimize"},
		{"op": "window", "action": "settings.maximize"},
		{"op": "window", "action": "settings.drag"},
	} {
		if out := c.ok(body); out["action"] != body["action"] {
			t.Fatalf("unexpected answer %v", out)
		}
	}
	for _, section := range windowSections {
		c.ok(object{"op": "window", "action": "settings.open", "section": section})
	}
	if len(got) != 9+len(windowSections) {
		t.Fatalf("callback ran %d times", len(got))
	}
	// Anything outside the allow-lists never reaches the window host.
	for _, body := range []object{
		{"op": "window", "action": "main.eval", "section": "general"},
		{"op": "window", "action": "window.open", "section": "general"},
		{"op": "window", "action": ""},
		{"op": "window", "action": "settings.exec", "section": "model"},
	} {
		c.fail(body, http.StatusForbidden, "未开放")
	}
	for _, body := range []object{
		{"op": "window", "action": "settings.open"},
		{"op": "window", "action": "settings.open", "section": "shell"},
		{"op": "window", "action": "main.close", "section": "general"},
	} {
		c.fail(body, http.StatusBadRequest, "请求内容无效")
	}
	if len(got) != 9+len(windowSections) {
		t.Fatalf("denied action reached the window host")
	}
	// A failing window host never reports its own address.
	h.window = func(string, string) error {
		return &json.UnsupportedValueError{Str: "http://127.0.0.1:9999/#workbench/token"}
	}
	msg := c.fail(object{"op": "window", "action": "main.close"}, http.StatusConflict, "原生窗口暂不可用")
	if strings.Contains(msg, "127.0.0.1") || strings.Contains(msg, "token") {
		t.Fatalf("window failure leaked %q", msg)
	}
}

// TestSettingsModelDrivesSessions saves a provider while the host runs and
// proves that new sessions call it, that an existing session keeps its own
// provider, and that the credential never leaves the host.
func TestSettingsModelDrivesSessions(t *testing.T) {
	ctx := t.Context()
	_, c := probeHost(t, false)
	first, firstSeen := fakeProvider(t, "first-provider-reply")
	second, secondSeen := fakeProvider(t, "second-provider-reply")
	secretOne, secretTwo := "sk-first-"+rand.Text(), "sk-second-"+rand.Text()
	doc := providerDocument("p1", first.URL+"/v1", "m1", "一号模型")
	saved := c.ok(object{"op": "settingsSave", "version": 0, "document": doc, "secrets": map[string]string{"p1": secretOne}})
	root := t.TempDir()
	space := c.ok(object{"op": "open", "root": root, "name": "alpha"})["id"].(string)
	one := c.ok(object{"op": "create", "workspaceID": space, "title": "一号会话"})["id"].(string)
	run := func(session string) string {
		t.Helper()
		reply := c.ok(object{"op": "send", "workspaceID": space, "sessionID": session, "text": "hello", "key": rand.Text()})
		deadline := time.Now().Add(60 * time.Second)
		for {
			out := c.ok(object{"op": "messages", "workspaceID": space, "sessionID": session})
			switch out["state"] {
			case "Succeeded", "Partial":
				return out["runID"].(string)
			case "Failed", "Cancelled":
				t.Fatalf("run failed: %v", out)
			}
			if time.Now().After(deadline) {
				t.Fatalf("run did not finish: %v / %v", reply, out)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	run(one)
	select {
	case header := <-firstSeen:
		if header != "Bearer "+secretOne {
			t.Fatalf("provider credential %q", header)
		}
	default:
		t.Fatal("first provider was never called")
	}
	// Switching the default while the host runs must reach new sessions only:
	// both providers stay in the catalog, only the selected model changes.
	switched := addProvider(doc, "p2", second.URL+"/v1", "m2", "二号模型")
	switched.Catalog.DefaultModel = "m2"
	c.ok(object{"op": "settingsSave", "version": saved["version"], "document": switched, "secrets": map[string]string{"p2": secretTwo}})
	run(one)
	select {
	case <-secondSeen:
		t.Fatal("a running session switched provider")
	default:
	}
	select {
	case header := <-firstSeen:
		if header != "Bearer "+secretOne {
			t.Fatalf("existing session credential %q", header)
		}
	default:
		t.Fatal("existing session stopped calling its own provider")
	}
	two := c.ok(object{"op": "create", "workspaceID": space, "title": "二号会话"})["id"].(string)
	run(two)
	select {
	case header := <-secondSeen:
		if header != "Bearer "+secretTwo {
			t.Fatalf("new session credential %q", header)
		}
	default:
		t.Fatal("new session did not use the saved model")
	}
	// The window never sees a credential, in any answer it can ask for.
	state := c.ok(object{"op": "bootstrap"})
	raw, _ := json.Marshal([]object{state,
		c.ok(object{"op": "workspaceSessions", "workspaceID": space}),
		c.ok(object{"op": "searchSessions", "text": "会话"}),
		c.ok(object{"op": "botSnapshot"}),
	})
	if strings.Contains(string(raw), secretOne) || strings.Contains(string(raw), secretTwo) {
		t.Fatalf("a display response leaked a credential")
	}
	if state["model"] != "二号模型" {
		t.Fatalf("bootstrap label did not follow the saved model: %v", state["model"])
	}
	if err := ctx.Err(); err != nil {
		t.Fatal(err)
	}
}
