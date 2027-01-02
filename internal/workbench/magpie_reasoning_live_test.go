//go:build live

package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/internal/settings"
)

// Run only on explicit opt-in. The temporary host contains no user projects,
// credentials or history. Only one synthetic chat goes to the local gateway.
func TestLiveMagpieReasoning(t *testing.T) {
	magpieReasoning(t, false)
}

func TestLiveMagpieProjectReasoning(t *testing.T) {
	magpieReasoning(t, true)
}

// Reproduce a saved catalog entry whose output ceiling spans the entire window.
// Use the normal workbench send path with an empty, read-only temporary project.
func TestLiveMagpieKimiFirstMessage(t *testing.T) {
	if os.Getenv("QUAIL_LIVE_MAGPIE") != "1" {
		t.Skip("set QUAIL_LIVE_MAGPIE=1 with a local Magpie gateway")
	}
	const endpoint = "http://127.0.0.1:3425/v1"
	const remote = "auto/kimi-k3.2-flash"
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	h, c := probeHost(t, false)
	catalog, err := h.store().DiscoverDetails(ctx, "", settings.ProtocolCompatible, endpoint, "magpie", nil)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(catalog, func(m settings.ModelDetail) bool { return m.ID == remote })
	if index < 0 || !slices.Contains(catalog[index].ReasoningLevels, "high") {
		t.Fatal("Kimi K3.2 Flash with high effort unavailable in local Magpie catalog")
	}
	detail := catalog[index]
	if detail.Context != nil && detail.Output != nil {
		t.Logf("catalog context=%d output=%d", *detail.Context, *detail.Output)
	}
	doc := providerDocument("local-magpie", endpoint, "probe", "Kimi K3.2 Flash")
	p := &doc.Catalog.Providers[0]
	p.Preset = "magpie"
	m := &p.Models[0]
	m.Request, m.Route = remote, detail.Route
	m.Reasoning, m.ReasoningLevels, m.Tools = true, detail.ReasoningLevels, true
	m.Context, m.Output = new(1<<20), new(1<<20)
	doc.Preferences.ReasoningEffort = "high"
	if _, err = h.store().Save(0, doc, nil); err != nil {
		t.Fatal(err)
	}
	wid := c.ok(object{"op": "open", "root": t.TempDir(), "name": "probe"})["id"].(string)
	sid := c.ok(object{"op": "create", "workspaceID": wid, "title": "probe"})["id"].(string)
	e, err := h.engine(ctx, wid)
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Get(ctx, sid)
	if err != nil || s.ReasoningEffort != "high" {
		t.Fatal("missing high effort in test session", err)
	}
	rid := c.ok(object{"op": "send", "workspaceID": wid, "sessionID": sid, "key": "first", "text": "1"})["runID"].(string)
	result, err := e.Runs().Wait(ctx, rid)
	if err != nil || result.State != "Succeeded" || strings.TrimSpace(result.Text) == "" {
		t.Fatalf("first message state=%s reason=%s err=%v", result.State, runFailureReason(result), err)
	}
	t.Logf("model=%s effort=high state=%s replyChars=%d", remote, result.State, len([]rune(result.Text)))
}

func magpieReasoning(t *testing.T, project bool) {
	t.Helper()
	if os.Getenv("QUAIL_LIVE_MAGPIE") != "1" {
		t.Skip("set QUAIL_LIVE_MAGPIE=1 with a local Magpie gateway and Chrome")
	}
	const endpoint = "http://127.0.0.1:3425/v1"
	const remote = "auto/deepseek-v4.1-flash"
	h, _ := probeHost(t, false)
	if project {
		dir := t.TempDir()
		h.pickDirectory = func() (string, error) { return dir, nil }
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	catalog, err := h.store().DiscoverDetails(ctx, "", settings.ProtocolCompatible, endpoint, "magpie", nil)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(catalog, func(m settings.ModelDetail) bool { return m.ID == remote })
	if index < 0 {
		t.Fatal("DeepSeek 4.1 Flash missing from local Magpie catalog")
	}
	detail := catalog[index]
	doc := providerDocument("local-magpie", endpoint, "probe", "DeepSeek 4.1 Flash")
	p := &doc.Catalog.Providers[0]
	p.Preset = "magpie"
	model := &p.Models[0]
	model.Request, model.Route = detail.ID, detail.Route
	model.Reasoning, model.ReasoningLevels = true, detail.ReasoningLevels
	if !slices.Contains(model.ReasoningLevels, "high") {
		t.Fatal("missing high effort level")
	}
	doc.Preferences.ReasoningEffort = "high"
	if _, err = h.store().Save(0, doc, nil); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Stage                        string
		Updates, Bytes, Length       int
		BeforeText, Folded, Reloaded bool
	}
	err = serve(ctx, filepath.Join("..", "..", "dist"), func(link string) error {
		defer cancel()
		input, _ := json.Marshal(object{"link": link, "project": project})
		command := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "tests", "magpie-reasoning-live.cjs"))
		command.Stdin = bytes.NewReader(input)
		data, err := command.Output()
		if json.Unmarshal(data, &result) != nil || err != nil {
			return errors.New("failed browser check")
		}
		return nil
	}, h.call)
	history, herr := h.bot.History(t.Context())
	if herr != nil {
		t.Fatal(herr)
	}
	if project {
		t.Logf("project model=%s effort=high stage=%s updates=%d chars=%d beforeText=%v folded=%v reloaded=%v", remote, result.Stage, result.Updates, result.Length, result.BeforeText, result.Folded, result.Reloaded)
		if err != nil || len(history) != 0 || result.Length == 0 || result.Updates < 1 || !result.BeforeText || !result.Folded || !result.Reloaded {
			t.Fatal("incomplete project reasoning stream or history", err)
		}
		return
	}
	if len(history) == 1 {
		result.Bytes = len(history[0].Reply.ReasoningSummary)
	}
	t.Logf("model=%s effort=high stage=%s updates=%d summaryBytes=%d beforeText=%v folded=%v reloaded=%v turns=%d", remote, result.Stage, result.Updates, result.Bytes, result.BeforeText, result.Folded, result.Reloaded, len(history))
	if err != nil || len(history) != 1 || result.Bytes == 0 || result.Updates < 1 || !result.BeforeText || !result.Folded || !result.Reloaded {
		t.Fatal("incomplete Magpie reasoning stream or history", err)
	}
}
