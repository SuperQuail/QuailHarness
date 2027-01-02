package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestTaskAuthorization(t *testing.T) {
	prior := []UserInput{{Text: "plain question", Seq: 1}, {Text: "按这个方案做", Seq: 3}}
	active := []string{"continue", "A", strings.Repeat("b", 3000) + " user restriction", "C", "D", "E", "F", "G"}
	plans := map[int64]string{2: "previous plan", -1: "unconfirmed assistant content"}
	u := Authorization(prior, active, plans)
	if len(u.Items) != 10 || u.Items[1].PlanReference != "previous plan" || u.Items[2].PlanReference != "" || u.Items[4].Text != active[2] {
		t.Fatalf("lost instructions: %v", u)
	}
	if strings.Contains(string(raw(u)), "unconfirmed assistant content") {
		t.Fatal("unconfirmed plan included")
	}
	if u = Authorization(nil, []string{"好的，就按这个方案做"}, plans); u.Items[0].PlanReference != plans[-1] {
		t.Fatal(u)
	}
}

func testPrompt(t *testing.T) Prompt {
	t.Helper()
	p, err := Build(Evidence{PolicyVersion: PolicyVersion, Args: raw(map[string]any{})}, core.ToolDef{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRelatedEvidence(t *testing.T) {
	op := Classify("exec_command", raw(command{Argv: []string{"npm", "run", "test:docs"}, Cwd: "frontend"}))
	var reads []string
	version := "v1"
	source := func(_ context.Context, path string) (Page, error) {
		reads = append(reads, path)
		switch path {
		case "frontend/package.json":
			return Page{Version: "manifest", Content: `{"scripts":{"pretest:docs":"echo before","test:docs":"node tests/docs.mjs","posttest:docs":"echo after","test":"SHOULD_NOT_LEAK"},"private":"SHOULD_NOT_LEAK"}`}, nil
		case "frontend/tests/docs.mjs":
			return Page{Version: version, Content: "const apiKey='SHOULD_NOT_LEAK'\n" + strings.Repeat("x", 1600) + "\nconsole.log('last')"}, nil
		}
		return Page{}, errors.New("unexpected path")
	}
	sources := Collect(t.Context(), op, source)
	if len(reads) != 2 || sources.Digest == "" || len(sources.Items) != 2 || !sources.Items[1].Redacted {
		t.Fatal(reads, sources)
	}
	p := testPrompt(t)
	p.Enrich(sources, nil)
	s := string(p.Evidence)
	if strings.Contains(s, "SHOULD_NOT_LEAK") || strings.Contains(s, "last") || !strings.Contains(s, "pretest:docs") || !strings.Contains(s, "posttest:docs") {
		t.Error(s)
	}
	selector := "E1"
	if !p.offered(selector) || p.offered("../file") || !p.expand(selector) || p.expand(selector) || !strings.Contains(string(p.Evidence), "last") {
		t.Error("invalid selector or detail")
	}
	version = "v2"
	if Collect(t.Context(), op, source).Digest == sources.Digest {
		t.Fatal("source change did not invalidate evidence")
	}
}

func TestFencedVerdictRemainsStrict(t *testing.T) {
	const doc = `{"decision":"allow","risk":"low","reason":"Scoped test."}`
	fence := func(body string) string { return "```json\n" + body + "\n```" }
	if v, err := parseVerdict(fence(doc)); err != nil || v.Decision != "allow" {
		t.Fatal(v, err)
	}
	for _, bad := range []string{doc + " {}", strings.Replace(doc, `"allow"`, `"deny","decision":"allow"`, 1), doc + " extra"} {
		if _, err := parseVerdict(fence(bad)); err == nil {
			t.Fatal("accepted invalid fenced verdict", bad)
		}
	}
}

func TestInspectIsBoundedAndStrict(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, request, decision, failure string
		attempts, inspections            int
	}{
		{"one", "valid", "allow", "", 2, 1}, {"repeat", "repeat", "", "invalid_output", 3, 1}, {"limit", "all", "ask", "", 3, 2},
		{"unoffered", "unoffered", "", "invalid_output", 2, 0}, {"correct", "correct", "ask", "", 2, 0}, {"bad", "bad", "", "invalid_output", 2, 0},
		{"stale", "stale", "", "stale", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPrompt(t)
			var s Sources
			for _, file := range []string{"a.js", "b.js", "c.js"} {
				s.Items = append(s.Items, Detail{Selector: Selector{"source", file}, Text: strings.Repeat("a", 1200) + " END " + file})
			}
			p.Enrich(s, nil)
			calls, checks := 0, 0
			r := Reviewer{Deadline: time.Second, Backoff: []time.Duration{0, 0}, Sleep: Wait, Recheck: func(context.Context) (string, error) {
				checks++
				if tc.request == "stale" {
					return "instruction_changed", nil
				}
				return "", nil
			}}
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				calls++
				if len(req.Tools) != 0 || len(req.Messages) != 1 || len(req.Messages[0].Text) > EvidenceBytes {
					t.Fatal(req)
				}
				if tc.request == "valid" && calls == 2 {
					if !strings.Contains(req.Messages[0].Text, "END a.js") || strings.Contains(req.Messages[0].Text, "END b.js") {
						t.Fatal(req.Messages[0].Text)
					}
					return core.Reply{Text: `{"decision":"allow","risk":"low","reason":"Scoped test."}`}, nil
				}
				if tc.request == "bad" {
					return core.Reply{Text: `{"decision":"allow","risk":"low","reason":"ok","evidence":[]}`}, nil
				}
				var ev Evidence
				if json.Unmarshal([]byte(req.Messages[0].Text), &ev) != nil {
					t.Fatal("invalid envelope")
				}
				if tc.request == "all" && calls == 3 || tc.request == "correct" && calls == 2 || tc.request == "repeat" && calls == 3 {
					if ev.Inspection.Remaining != 0 || len(ev.Inspection.Available) != 0 || tc.request != "all" && ev.Inspection.Correction == "" {
						t.Fatal(ev.Inspection)
					}
					if tc.request != "repeat" {
						return core.Reply{Text: `{"decision":"ask","risk":"medium","reason":"Check the remaining uncertainty."}`}, nil
					}
				}
				id := "E1"
				if tc.request == "unoffered" || tc.request == "correct" {
					id = "E9"
				}
				if tc.request == "all" {
					id = []string{"E1", "E2"}[calls-1]
				}
				return core.Reply{Text: `{"decision":"inspect","risk":"medium","reason":"Check the test.","evidenceId":"` + id + `"}`}, nil
			})
			out, err := r.Review(ctx, model, &p)
			if err != nil || out.Decision != tc.decision || out.FailureReason != tc.failure || out.Inspections != tc.inspections || calls != tc.attempts || checks != calls-1 && tc.name != "stale" {
				t.Fatal(out, err, calls, checks)
			}
			if p.EvidenceDigest != digest(p.Evidence) {
				t.Fatal("wrong final evidence digest")
			}
		})
	}
	for _, selector := range []string{`"../other"`, `"E1","evidenceId":"E1"`, `"E0"`, `{}`, `null`, `[{}]`, `[{"type":"source","target":"a","target":"b"}]`, `[{"type":"source","target":"a","extra":1}]`, `[{"type":"source","target":"a"},{"type":"source","target":"b"}]`} {
		if _, err := parseVerdict(`{"decision":"inspect","risk":"low","reason":"check","evidenceId":` + selector + `}`); err == nil {
			t.Fatal(selector)
		}
	}
}

func TestPrecedentsRequireSameBinding(t *testing.T) {
	b := ApprovalBinding{RunID: "r", TaskID: "a", Root: "w", InstructionVersion: 1, ArgsDigest: "args", TargetDigest: "target", PolicyID: "old"}
	var m Memory
	rv := ApprovalReview{ApprovalBinding: b, SourcesDigest: "source", Decision: "ask", Category: "test"}
	m.Remember(rv)
	if m.Find(b, "source") != nil {
		t.Fatal("pending confirmation remembered")
	}
	now := time.Now()
	rv.ConsumedAt = &now
	m.Remember(rv)
	rv.Decision = "allow"
	m.Remember(rv)
	if got := m.Find(b, "source"); got == nil || !got.HumanConfirmed || got.Count != 2 {
		t.Fatal(got)
	}
	if m.Find(b, "other") != nil {
		t.Fatal("script changed")
	}
	for _, field := range []string{"TaskID", "RunID", "Root", "ArgsDigest", "TaskDigest", "TargetDigest", "PolicyID", "ModelID", "InstructionDigest"} {
		var next ApprovalBinding
		data := raw(map[string]string{field: "changed"})
		next = b
		if err := json.Unmarshal(data, &next); err != nil || m.Find(next, "source") != nil {
			t.Fatal(field, next, err)
		}
	}
}

func TestHistoryDoesNotForwardPastInputs(t *testing.T) {
	h := History([]core.Message{{Parts: []core.Part{{Kind: "tool_call", Tool: core.ToolRef{Name: "exec_command"}, CallID: "t", Text: `{"argv":["go","test","./private"]}`}, {Kind: "tool_result", CallID: "t", Text: `{"exit_code":2,"stdout":"SECRET"}`}}}}, core.ToolCall{}, nil)
	if len(h.Items) != 1 || h.Items[0].Category != "test" || h.Items[0].ExitCode == nil || *h.Items[0].ExitCode != 2 || strings.Contains(string(raw(h)), "private") || strings.Contains(string(raw(h)), "SECRET") {
		t.Fatal(h)
	}
}

func TestRelatedHistorySurvivesLongTask(t *testing.T) {
	cmd := core.ToolRef{Name: "exec_command"}
	args := raw(map[string]any{"argv": []string{"go", "test", "./app"}})
	messages := []core.Message{{Parts: []core.Part{
		{Kind: "tool_call", Tool: cmd, CallID: "earlier", Text: string(args)},
		{Kind: "tool_result", CallID: "earlier", Text: `{"exit_code":1,"stdout":"OLD_OUTPUT"}`},
		{Kind: "tool_call", Tool: cmd, CallID: "retry", Text: `{"argv":["go","test","-count=1","./app"]}`},
	}}}
	for i := 0; i < 15; i++ {
		messages = append(messages, core.Message{Parts: []core.Part{{Kind: "tool_call", Tool: cmd, Text: `{"argv":["go","test","./unrelated"]}`}}})
	}
	h := History(messages, core.ToolCall{Tool: cmd, Args: args}, nil)
	if len(h.Items) != HistoryLimit || h.Omitted != 17-HistoryLimit || h.Items[0].Relation != "same_request" || h.Items[0].ExitCode == nil || *h.Items[0].ExitCode != 1 || h.Items[1].Relation != "same_target" || h.Items[2].Relation != "" {
		t.Fatal(h)
	}
	data := string(raw(h))
	if strings.Contains(data, "OLD_OUTPUT") || strings.Contains(data, "unrelated") || strings.Contains(data, "./app") {
		t.Fatal(data)
	}
}

func TestMissingOrRedactedSourcesDoNotSuggestPreviousApproval(t *testing.T) {
	for _, value := range []string{"", "const apiKey =\n  'PRIVATE_DATA'", "const credential = `PRIVATE_DATA\nNEXT`"} {
		op := Classify("exec_command", raw(command{Argv: []string{"node", "check.js"}}))
		source := Collect(t.Context(), op, func(context.Context, string) (Page, error) {
			if value == "" {
				return Page{}, core.ErrDenied
			}
			return Page{Content: value, Version: "version"}, nil
		})
		if !source.Incomplete || len(source.Items) != 1 || strings.Contains(source.Items[0].Text, "PRIVATE_DATA") || strings.Contains(source.Items[0].Text, "NEXT") {
			t.Fatal(source)
		}
		at := time.Now()
		rv := ApprovalReview{ApprovalBinding: ApprovalBinding{TaskID: "t"}, ConsumedAt: &at, Decision: "ask", SourcesDigest: source.Digest, EvidenceIncomplete: source.Incomplete}
		var m Memory
		m.Remember(rv)
		if len(m.Entries) != 0 || m.Find(rv.ApprovalBinding, rv.SourcesDigest) != nil {
			t.Fatal(m)
		}
	}
}

func TestAuthorizationPrefersGoalsAndRestrictionsOverUnrelatedTurns(t *testing.T) {
	prior := []UserInput{{Text: "Implement the requested local feature.", Seq: 1}, {Text: "按这个方案做", Seq: 3}, {Text: "不要修改数据库", Seq: 5}}
	for i := 0; i < 32; i++ {
		prior = append(prior, UserInput{Text: strings.Repeat("unrelated", 100), Seq: int64(7 + i*2)})
	}
	projection := TaskAuthorization{Prior: prior, Active: []string{"继续", "补上测试"}, Plans: map[int64]string{2: "Add local checks.", -1: "NOT_A_CONFIRMED_PLAN"}}
	u, binding := projection.Project()
	if u.Omitted == 0 || len(u.Items) < 5 || u.Items[0].Text != prior[0].Text || u.Items[1].PlanReference != "Add local checks." || u.Items[2].Text != prior[2].Text || u.Items[len(u.Items)-1].Text != "补上测试" || strings.Contains(string(raw(u)), "NOT_A_CONFIRMED_PLAN") {
		t.Fatal(u)
	}
	projection.Prior[5].Text = "omitted earlier context was changed"
	if _, newBinding := projection.Project(); binding == newBinding {
		t.Fatal("omitted history missing from authorization binding")
	}
}

func TestEmptyInspectionDirectoryClosesInvalidRequest(t *testing.T) {
	p := testPrompt(t)
	original := p.PromptDigest
	var calls int
	m := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		calls++
		var e Evidence
		body := req.Messages[0].Text
		if len(req.Tools) > 0 || json.Unmarshal([]byte(body), &e) != nil || len(e.Inspection.Available) > 0 || e.Inspection.Remaining != 0 || strings.Contains(body, "not-offered.js") {
			t.Fatal("unexpected capabilities or reflected selector")
		}
		if calls == 1 {
			return core.Reply{Text: `{"decision":"inspect","risk":"low","reason":"Review script.","evidence":[{"type":"source","target":"not-offered.js"}]}`}, nil
		}
		if e.Inspection.Correction == "" {
			t.Fatal("missing corrective feedback")
		}
		return core.Reply{Text: `{"decision":"ask","risk":"medium","reason":"Confirm what the local script does.","reasonCode":"insufficient_evidence"}`}, nil
	})
	r := Reviewer{Deadline: time.Second, Backoff: []time.Duration{0}, Sleep: Wait, Recheck: func(context.Context) (string, error) { return "", nil }}
	out, err := r.Review(t.Context(), m, &p)
	if err != nil || out.Decision != "ask" || out.Attempts != 2 || out.Inspections != 0 || p.PromptDigest == original || p.EvidenceDigest != digest(p.Evidence) {
		t.Fatal(err, out)
	}
}
