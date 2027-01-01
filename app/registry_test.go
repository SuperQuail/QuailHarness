package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func echoToolForTest() core.ToolDef {
	return core.ToolDef{Ref: core.ToolRef{Name: "echo", Version: "1"}, Description: "Echo text", Schema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`)}
}

func echoHandlerForTest(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	return args, nil
}

func TestToolSchemaRequiresNewRevision(t *testing.T) {
	e := mustOpen(t, Config{ModelID: "mock/demo", Toolset: toolset.Only("read_file")})
	def, _ := core.BuiltinTool("read_file")
	def.Schema = json.RawMessage(`{"type":"object","properties":{}}`)
	err := e.update(t.Context(), func(tx Transaction) error { return ensureTool(tx, def) })
	if !errors.Is(err, core.ErrConflict) || !errors.Is(err, ErrToolSchemaConflict) {
		t.Fatalf("changed schema under the same revision: %v", err)
	}
}

func TestSessionToolBindingRespectsCatalog(t *testing.T) {
	cmd, _ := core.BuiltinTool("exec_command")
	custom := echoToolForTest()
	e := &Engine{defs: map[core.ToolRef]core.ToolDef{cmd.Ref: cmd, custom.Ref: custom}}
	for _, ref := range []core.ToolRef{
		{Name: "read_file", Version: "1"},     // disabled by the host
		{Name: "exec_command", Version: "99"}, // newer workspace
		{Name: "exec_command", Version: "other"},
		{Name: "echo", Version: "other"}, // host tools stay pinned
	} {
		if e.sessionToolsAvailable(sessionRow{Allowed: []core.ToolRef{ref}}) {
			t.Fatalf("accepted unavailable tool %v", ref)
		}
	}
}

func TestUnavailableToolRevisionCannotBeRebound(t *testing.T) {
	ctx := t.Context()
	cfg := Config{DataDir: t.TempDir(), Model: answerModel("answer"), Toolset: toolset.Only("read_file")}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "test"})
	if result, err := s.Chat(ctx, "question"); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	if err := e.update(ctx, func(tx Transaction) error {
		row, err := get[sessionRow](tx, "sessions", s.ID)
		if err != nil {
			return err
		}
		row.Allowed[0].Version, row.Main[0].Version = "unavailable", "unavailable"
		return put(tx, "sessions", s.ID, row)
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	opened, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || !opened.HistoryOnly {
		t.Fatal(opened, err)
	}
	if history, err := opened.Messages(ctx, Page{}); err != nil || len(history.Items) != 2 || history.Items[1].Text != "answer" {
		t.Fatal("missing verified history", err)
	}
	if _, err := opened.Send(ctx, "continue"); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal("accepted different tool revision", err)
	}
}
