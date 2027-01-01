package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/core/prompt"
)

func TestBuiltinPromptLanguageAndDelegation(t *testing.T) {
	ctx := integrationContext(t)
	calls := make(agentTestModel)
	e := mustOpen(t, Config{Model: core.ModelFunc(calls.generate), Toolset: toolset.Reviewer().With(toolset.Delegation)})
	custom := Delegate{Name: "audit", When: "核查引用", Prompt: "只列出证据。", Toolset: toolset.None()}
	s := mustCreate(t, e, SessionConfig{Delegates: []Delegate{Reviewer(), Researcher(), custom}})
	run, err := s.Send(ctx, "Inspect the project")
	if err != nil {
		t.Fatal(err)
	}
	parent := calls.next(t, ctx, false)
	text := prompt.Result{Instructions: parent.req.Instructions}.Text()
	han := func(r rune) bool { return unicode.Is(unicode.Han, r) }
	if strings.ContainsFunc(text, han) || !strings.Contains(text, "agent_spawn") || strings.Contains(text, custom.Prompt) {
		t.Fatal(text)
	}
	idx := slices.IndexFunc(parent.req.Tools, func(d core.ToolDef) bool { return d.Ref.Name == "agent_spawn" })
	if idx < 0 {
		t.Fatal("missing agent_spawn")
	}
	spawn := parent.req.Tools[idx]
	for _, hint := range []string{defaultWhen, Reviewer().When, Researcher().When, custom.When} {
		if !strings.Contains(spawn.Description, hint) {
			t.Fatal(spawn.Description)
		}
	}
	if strings.ContainsFunc(strings.ReplaceAll(spawn.Description, custom.When, ""), han) {
		t.Fatal(spawn.Description)
	}
	var schema struct {
		Properties map[string]struct {
			Description string
			Enum        []string
		}
	}
	if err = json.Unmarshal(spawn.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	role := schema.Properties["role"]
	if role.Description == "" || !slices.Equal(role.Enum, []string{"audit", "default", "researcher", "reviewer"}) {
		t.Fatal(role)
	}
	if _, err = (agentsService{e}).hostSpawn(ctx, run.TaskID, "audit", SpawnOptions{Task: "verify"}, false); err != nil {
		t.Fatal(err)
	}
	child := calls.next(t, ctx, true)
	text = prompt.Result{Instructions: child.req.Instructions}.Text()
	if !strings.Contains(text, custom.Prompt) || strings.ContainsFunc(strings.ReplaceAll(text, custom.Prompt, ""), han) || strings.Contains(text, "agent_spawn") || len(child.req.Tools) > 0 {
		t.Fatal(text, child.req.Tools)
	}
	child.answer <- core.Reply{Text: "done"}
	finishAgentRun(t, ctx, e, calls, run, parent, "done", "Succeeded")
}

func TestContextBindingsAndSnapshot(t *testing.T) {
	ctx := t.Context()
	var count atomic.Int32
	e, err := Open(ctx, Config{
		Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			text := prompt.Result{Instructions: req.Instructions}.Text()
			return core.Reply{Text: text}, nil
		}),
		Instructions: InstructionFunc(func(_ context.Context, in InstructionInput) ([]prompt.Block, error) {
			if in.TaskID == "" || in.SessionID == "" || in.Scope != "qa" || in.ModelID != "host" || in.Role != "main" {
				return nil, core.ErrInvalid
			}
			count.Add(1)
			return []prompt.Block{{ID: "project", Source: "app", Content: "private-guidance"}}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	service := e.Context()
	if _, err := service.SaveTemplate(ctx, Template{Name: "bad", Source: "{{.Message}}"}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
	old, err := service.SaveTemplate(ctx, Template{Name: "audit", Source: "{{.Role}}/{{.Mode}}/{{.Scope}}/{{.ModelID}}"})
	if err != nil {
		t.Fatal(err)
	}
	newer, err := service.SaveTemplate(ctx, Template{Name: "audit", Source: "revised"})
	if err != nil || newer.ID != old.ID || newer.Version == old.Version {
		t.Fatal(newer, old, err)
	}
	if _, err := e.Sessions().Create(ctx, SessionConfig{Prompt: TemplateRef{ID: old.ID, Version: "missing"}}); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	session, err := e.Sessions().Create(ctx, SessionConfig{Prompt: old, Scope: "qa"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Send(ctx, "private-user")
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Runs().Wait(ctx, run.ID)
	if err != nil || result.State != "Succeeded" || !strings.Contains(result.Text, "main/read_only/qa/host") || !strings.Contains(result.Text, "private-guidance") || strings.Contains(result.Text, "private-user") || strings.Contains(result.Text, "revised") {
		t.Fatal(result, err)
	}
	events, err := e.Events().Trace(ctx, run.ID, Page{})
	if err != nil {
		t.Fatal(err)
	}
	var turnID string
	for _, ev := range events.Items {
		if ev.Kind == "model.started" {
			turnID = ev.TurnID
		}
	}
	if turnID == "" {
		t.Fatal(events)
	}
	before := count.Load()
	snapshot, err := service.Snapshot(ctx, turnID)
	if err != nil || snapshot.TurnID != turnID || snapshot.ModelID != "host" || snapshot.Hash == "" || strings.Contains(string(raw(snapshot)), "private-") || count.Load() != before {
		t.Fatal(snapshot, err)
	}
	preview, err := service.Preview(ctx, run.TaskID)
	if err != nil || preview.Hash == snapshot.Hash || preview.ID == snapshot.ID || count.Load() != before+1 {
		t.Fatal(preview, snapshot, err)
	}
	// Reproduce the exact inputs as they were when the model was called,
	// before the assistant reply became visible to subsequent previews.
	r, err := read[runRow](ctx, e, "runs", run.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := read[taskRow](ctx, e, "tasks", run.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	_, replay, err := e.buildInstructions(ctx, task, nil)
	if err != nil {
		t.Fatal(err)
	}
	finalizeSnapshot(&replay, []core.Message{r.Input})
	if replay.Hash != snapshot.Hash {
		t.Fatal(replay, snapshot)
	}
}

type contextCatalog struct {
	ExtensionSource
	items []Skill
}

func (c *contextCatalog) Skills(context.Context, string) ([]Skill, error) { return c.items, nil }

func TestContextChildSkillAndReservedBlocks(t *testing.T) {
	ctx := t.Context()
	catalog := &contextCatalog{}
	e, err := Open(ctx, Config{Extensions: catalog, Instructions: InstructionFunc(func(_ context.Context, in InstructionInput) ([]prompt.Block, error) {
		if in.Role != "reviewer" || len(in.Tools) != 1 || in.Tools[0].Name != "agent_result" {
			return nil, core.ErrInvalid
		}
		in.Tools[0].Name = "spoof"
		return []prompt.Block{{ID: "guidance", Layer: prompt.L4, Content: "late"}}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	task := taskRow{Task: Task{ID: "t", Goal: "private-task"}, Role: "reviewer", InstanceID: "child", ModelID: "mock/demo", Prompt: "literal {{.Role}}", Mode: core.WorkspaceWrite, Skills: []Skill{{Name: "audit", Version: "v1", Body: "use evidence"}}}
	if err := e.update(ctx, func(tx Transaction) error { return put(tx, "tasks", task.ID, task) }); err != nil {
		t.Fatal(err)
	}
	catalog.items = task.Skills
	defs := []core.ToolDef{{Ref: core.ToolRef{Name: "agent_result", Version: "1"}}}
	blocks, report, err := e.buildInstructions(ctx, task, defs)
	if err != nil {
		t.Fatal(err)
	}
	text := prompt.Result{Instructions: blocks}.Text()
	if strings.Contains(text, "private-task") || !strings.Contains(text, "literal {{.Role}}") || !strings.Contains(text, "agent_result") || !strings.Contains(text, "read_only") || report.Tools[0] != defs[0].Ref || blocks[len(blocks)-2].Source != "audit" || blocks[len(blocks)-1].ID != "guidance" {
		t.Fatal(blocks, report)
	}
	for _, items := range [][]Skill{nil, {{Name: "audit", Version: "v1", Body: "replaced"}}, {{Name: "audit", Version: "v2", Body: "use evidence"}}} {
		catalog.items = items
		if _, _, err := e.buildInstructions(ctx, task, defs); !errors.Is(err, core.ErrDenied) {
			t.Fatal(err)
		}
	}
	catalog.items = task.Skills
	e.cfg.Instructions = InstructionFunc(func(context.Context, InstructionInput) ([]prompt.Block, error) {
		return []prompt.Block{{ID: "core.role", Content: "override"}}, nil
	})
	if _, _, err := e.buildInstructions(ctx, task, defs); !errors.Is(err, core.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestContextCompactAndFork(t *testing.T) {
	ctx := t.Context()
	e, err := Open(ctx, Config{ModelID: "mock/demo"})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	session, err := e.Sessions().Create(ctx, SessionConfig{})
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("长", 600)
	for _, txt := range []string{large, "final"} {
		if r, err := session.Chat(ctx, txt); err != nil || r.Text != txt {
			t.Fatal(r, err)
		}
	}
	if _, err := e.Context().Compact(ctx, session.ID); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatal(err)
	}
	point, err := e.Context().Compact(ctx, session.ID, Expect(session.Version), Key("compact"))
	if err != nil || point.CheckpointID == "" {
		t.Fatal(point, err)
	}
	if replay, err := e.Context().Compact(ctx, session.ID, Expect(session.Version), Key("compact")); err != nil || replay != point {
		t.Fatal(replay, err)
	}
	if _, err := e.Context().Compact(ctx, session.ID, Expect(session.Version)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	newer, err := e.Context().Compact(ctx, session.ID, Expect(session.Version+1))
	if err != nil || newer.CheckpointID == point.CheckpointID || newer.EventSeq <= point.EventSeq || newer.MessageID != point.MessageID {
		t.Fatal(point, newer, err)
	}
	session, err = e.Sessions().Get(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := session.Chat(ctx, "later"); err != nil || r.Text != "later" {
		t.Fatal(r, err)
	}
	forged := point
	forged.EventSeq++
	if _, err := session.Fork(ctx, forged); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	branch, err := session.Fork(ctx, point)
	if err != nil {
		t.Fatal(err)
	}
	transcript, err := branch.Messages(ctx, Page{})
	if err != nil || len(transcript.Items) != 4 || transcript.Items[1].Text != large || transcript.Items[3].Text != "final" {
		t.Fatal(err)
	}
	row, err := read[sessionRow](ctx, e, "sessions", branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	visible, err := e.contextHistory(ctx, row)
	if err != nil || len(visible) != 3 || !strings.Contains(visible[0].Text, "Offline mock handoff") || visible[0].Parts[0].Text != visible[0].Text || visible[1].Text != "final" || visible[2].Text != "final" {
		t.Fatal(visible, err)
	}
}

func TestContextCheckpoint(t *testing.T) {
	ctx := t.Context()
	e, err := Open(ctx, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	err = e.update(ctx, func(tx Transaction) error {
		if err := put(tx, "runs", "r", runRow{Run: Run{ID: "r", TaskID: "t", Cursor: 7}}); err != nil {
			return err
		}
		if err := put(tx, "tasks", "t", taskRow{Task: Task{ID: "t", RunID: "r", State: "Running"}}); err != nil {
			return err
		}
		return put(tx, "frames", "t", executionFrame{TurnID: "a", InFlight: true})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Context().Checkpoint(ctx, "t"); !errors.Is(err, core.ErrBusy) {
		t.Fatal(err)
	}
	if err = e.saveFrame(ctx, "t", &executionFrame{TurnID: "a"}); err != nil {
		t.Fatal(err)
	}
	cp, err := e.Context().Checkpoint(ctx, "t")
	if err != nil || cp.ID == "" || cp.TurnID != "a" || cp.Cursor != 7 || cp.Digest == "" {
		t.Fatal(cp, err)
	}
	if again, err := e.Context().Checkpoint(ctx, "t"); err != nil || again != cp {
		t.Fatal(again, err)
	}
	if err = e.saveFrame(ctx, "t", &executionFrame{TurnID: "b"}); err != nil {
		t.Fatal(err)
	}
	if next, err := e.Context().Checkpoint(ctx, "t"); err != nil || next.ID == cp.ID || next.Digest == cp.Digest {
		t.Fatal(next, err)
	}
}
