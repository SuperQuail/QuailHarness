package workbench

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func TestFileReferenceParts(t *testing.T) {
	const first = `看😀 @"目录/我的 文件.go" 和 ` + uploadNotice // Literal pasted text before the next label.
	const text = first + `@"a\"b.ts"，再看 @plain`
	refs := []fileReference{{4, "目录/我的 文件.go"}, {textUnits(first), `a"b.ts`}}
	for _, files := range [][]uploadPart{nil, {textUpload("note.txt", "@hidden\nprivate upload"), sketchUpload(t, 8)}} {
		parts, images, err := uploadParts(request{Text: text, FileReferences: refs, Attachments: files})
		if err != nil {
			t.Fatal(err)
		}
		var raw strings.Builder
		for _, part := range parts {
			raw.WriteString(part.Text)
		}
		want := text
		if len(files) > 0 {
			want += "\n附件 · note.txt、草图.png"
			if len(images) != 1 || parts[images[0].Index].Kind != "image" || !strings.Contains(raw.String(), "private upload") {
				t.Fatal("lost mixed attachments")
			}
		} else if raw.String() != text {
			t.Fatal("reference changed the model input")
		}
		m := core.Message{Role: "user", Parts: parts, Text: raw.String()}
		line := messageLine(m, false)
		got, _ := line["fileReferences"].([]fileReference)
		if line["text"] != want || !slices.Equal(got, refs) {
			t.Fatalf("display %q, refs %#v", line["text"], got)
		}
		m.Role = "assistant"
		if messageLine(m, false)["fileReferences"] != nil {
			t.Fatal("assistant created file tags")
		}
	}
	if messageLine(core.Message{Role: "user", Text: "@plain"}, false)["fileReferences"] != nil {
		t.Fatal("unselected text created a file tag")
	}
}

func TestFileReferenceRejectInvalid(t *testing.T) {
	for _, path := range []string{"", ".", "..", "../file", "/etc/file", "C:/x", `dir\file`, "a//b", "x/../y", "x\nfile", "dir/\u202efile", strings.Repeat("a", 4097)} {
		if _, err := referenceParts("@"+path, []fileReference{{0, path}}); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("accepted unsafe path %.32q", path)
		}
	}
	for _, refs := range [][]fileReference{{{-1, "a"}}, {{1, "a"}}, {{2, "b"}}, {{9, "a"}}, {{2, "a"}, {2, "a"}}, {{5, "b"}, {2, "a"}}} {
		if _, err := referenceParts("😀@a @b", refs); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("accepted stale or overlapping reference %v", refs)
		}
	}
	if _, err := referenceParts("", make([]fileReference, 65)); !errors.Is(err, core.ErrLimit) {
		t.Fatal(err)
	}
}

func TestFileReferenceSendAndAppend(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	calls := make(chan core.Request, 3)
	finish := make(chan struct{})
	model := core.ModelFunc(func(ctx context.Context, req core.Request) (core.Reply, error) {
		calls <- req
		select {
		case <-ctx.Done():
			return core.Reply{}, ctx.Err()
		case <-finish:
			return core.Reply{Text: "done"}, nil
		}
	})
	next := func() core.Request {
		t.Helper()
		select {
		case req := <-calls:
			return req
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return core.Request{}
		}
	}
	h := &host{mode: core.ReadOnly, fallbackID: "local", fallback: model}
	e := uploadEngine(t, h, t.TempDir(), t.TempDir())
	s := uploadSession(t, e)
	p := probe{t: t, p: &endpoint{host: "127.0.0.1:4199", token: "offline", call: func(_ context.Context, q request, emit func(object) error) (object, error) {
		return h.call(context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{s.Scope: e}), q, emit)
	}}}
	const text = "@main.go 比较 @main.go"
	msg := object{"op": "send", "workspaceID": s.Scope, "sessionID": s.ID, "key": "initial", "text": text,
		"fileReferences": []fileReference{{0, "main.go"}}}
	runID := p.ok(msg)["runID"].(string)
	if got := next().Messages; len(got) != 1 || got[0].Text != text {
		t.Fatal("model input changed")
	}
	if p.ok(msg)["runID"] != runID {
		t.Fatal("replay created another run")
	}
	msg["fileReferences"] = []fileReference{{12, "main.go"}}
	p.fail(msg, 409, "") // same text, different selected occurrence
	r, err := e.Runs().Status(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	edit := object{"op": "runControl", "workspaceID": s.Scope, "runID": runID, "key": "correction", "version": r.Version,
		"action": "cancel", "text": "再看 @a/b.ts", "fileReferences": []fileReference{{3, "a/b.ts"}}}
	p.fail(edit, 400, "")
	edit["action"] = "append"
	p.ok(edit)
	p.ok(edit)
	got := next().Messages
	if len(got) != 2 || got[1].Text != edit["text"] || !slices.Equal(messageFileReferences(got[1]), []fileReference{{3, "a/b.ts"}}) {
		t.Fatal("lost or duplicated appended reference")
	}
	close(finish)
	if done, err := e.Runs().Wait(ctx, runID); err != nil || done.State != "Succeeded" {
		t.Fatal(done.State, err)
	}
	view := p.ok(object{"op": "messages", "workspaceID": s.Scope, "sessionID": s.ID})
	rows := view["messages"].([]any)
	for i, want := range []fileReference{{0, "main.go"}, {3, "a/b.ts"}} {
		refs := rows[i].(map[string]any)["fileReferences"].([]any)
		if len(refs) != 1 || refs[0].(map[string]any)["path"] != want.Path || refs[0].(map[string]any)["start"] != float64(want.Start) {
			t.Fatalf("missing persisted reference %d", i)
		}
	}
}
