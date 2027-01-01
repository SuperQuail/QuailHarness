//go:build live

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// TestLiveMagpieCompaction is an opt-in smoke test for the local Magpie
// gateway. Run: $env:QUAIL_LIVE_MAGPIE='1'; go test -tags live ./app -run TestLiveMagpieCompaction -v
func TestLiveMagpieCompaction(t *testing.T) {
	if os.Getenv("QUAIL_LIVE_MAGPIE") != "1" {
		t.Skip("set QUAIL_LIVE_MAGPIE=1 to run the live Magpie smoke test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	engine, err := app.Open(ctx, app.Config{DataDir: t.TempDir(), ContextWindow: 8000})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	provider, err := engine.Models().SaveProvider(ctx, app.Provider{Preset: "magpie"})
	if err != nil {
		t.Fatal(err)
	}
	items, err := engine.Models().Discover(ctx, provider.ID)
	if err != nil {
		t.Fatal(err)
	}
	var selected *core.ModelInfo
	for i := range items {
		if items[i].RemoteID == "auto/deepseek-v4.1-flash" {
			selected = &items[i]
			break
		}
	}
	if selected == nil {
		t.Fatalf("Magpie did not offer auto/deepseek-v4.1-flash; got %d models", len(items))
	}
	saved, err := engine.Models().Save(ctx, *selected)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "live-compaction"
	if _, err = engine.Models().Bind(ctx, app.Binding{Scope: scope, Purpose: "chat", ModelID: saved.ID}); err != nil {
		t.Fatal(err)
	}

	session, err := engine.Sessions().Create(ctx, app.SessionConfig{Scope: scope, Title: "Magpie compaction smoke"})
	if err != nil {
		t.Fatal(err)
	}
	const marker = "ALMA-SMOKE-7F3K"
	var history strings.Builder
	history.WriteString("这是上下文压缩的真实模型冒烟测试。最终回答必须原样说出唯一标记 " + marker + "。下面每一条记录都必须保留这一个标记：\n")
	for i := 1; i <= 180; i++ {
		fmt.Fprintf(&history, "第 %03d 条记录：必须保留的唯一标记是 %s；最终回答要原样说出它。\n", i, marker)
	}
	history.WriteString("本轮请只回复“已记录”；若之后我问起唯一标记，必须原样回答它。不要调用工具。")
	first, err := session.Chat(ctx, history.String())
	if err != nil || first.State != "Succeeded" {
		t.Fatalf("first live chat: state=%s reason=%s err=%v", first.State, first.Reason, err)
	}
	second, err := session.Chat(ctx, "请只输出上一轮要求你记住的唯一标记，不要解释。")
	if err != nil || second.State != "Succeeded" {
		t.Fatalf("second live chat: state=%s reason=%s err=%v", second.State, second.Reason, err)
	}
	if second.Compaction == nil || second.CompactionInfo == nil {
		t.Fatalf("expected automatic compaction on the second turn; state=%s text=%q", second.State, second.Text)
	}
	summary, err := engine.Context().Summary(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if summary.ArchiveRef == "" {
		t.Fatal("compaction has no archive reference")
	}
	archived, err := engine.Artifacts().Read(ctx, summary.ArchiveRef)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(archived), marker) {
		t.Fatal("archive does not contain the original marker")
	}
	if !strings.Contains(summary.Summary, marker) {
		t.Errorf("summary did not retain the marker: %.500s", summary.Summary)
	}
	if !strings.Contains(second.Text, marker) {
		t.Errorf("follow-up answer did not recall the marker: %q", second.Text)
	}

	trace, err := engine.Events().Trace(ctx, second.RunID, app.Page{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	var started, compacted bool
	for _, ev := range trace.Items {
		switch ev.Kind {
		case "context.compaction.started":
			var data app.CompactionStarted
			if json.Unmarshal(ev.Data, &data) == nil && data.Trigger == "auto" {
				started = true
			}
		case "context.compacted":
			var data app.CompactionResult
			if json.Unmarshal(ev.Data, &data) == nil && data.Trigger == "auto" && data.ArchiveRef != "" {
				compacted = true
			}
		}
	}
	if !started || !compacted {
		t.Fatalf("missing live compaction events: started=%v compacted=%v", started, compacted)
	}
	t.Logf("live compaction succeeded: summaryChars=%d tokens=%d->%d summaryCalls=%d archive=%s", len(summary.Summary), second.CompactionInfo.TokensBefore, second.CompactionInfo.TokensAfter, second.CompactionInfo.Usage.Calls, summary.ArchiveRef)
}
