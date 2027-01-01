package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func TestMessageImageReload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var calls atomic.Int32
	mock := uploadVisionModel{func(context.Context, core.Request) (core.Reply, error) {
		if calls.Add(1) == 1 {
			return core.Reply{}, errors.New("private failure")
		}
		return core.Reply{Text: "ok"}, nil
	}}
	h := &host{mode: core.ReadOnly, fallbackID: "offline", fallback: mock}
	dir, root := t.TempDir(), t.TempDir()
	e := uploadEngine(t, h, dir, root)
	s := uploadSession(t, e)
	a, b := sketchUpload(t, 10), sketchUpload(t, 20)
	a.Name, b.Name = "粘贴图片.png", "粘贴图片.png"
	for _, state := range []string{"Failed", "Succeeded"} {
		out, err := h.direct(ctx, e, request{Op: "send", WorkspaceID: s.Scope, SessionID: s.ID, Key: state,
			Text: state, Attachments: []uploadPart{a, textUpload("a.txt", "private content"), b}})
		if err != nil {
			t.Fatal(err)
		}
		if result, err := e.Runs().Wait(ctx, out["runID"].(string)); err != nil || result.State != state {
			t.Fatal(result.State, err)
		}
	}
	ms, only, err := s.DisplayHistory(ctx)
	if err != nil || only || len(ms) != 3 || ms[0].Seq != 0 || ms[1].Seq == 0 {
		t.Fatal("expected a failed input and a committed turn", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = uploadEngine(t, h, dir, root)
	ctx = context.WithValue(ctx, stateEngines{}, map[string]*app.Engine{s.Scope: e, "other": e})
	p := endpoint{host: "127.0.0.1:4000", token: "offline", call: h.call}
	post := func(body object, status int) []byte {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequestWithContext(ctx, "POST", "/api/workbench", bytes.NewReader(data))
		authorize(r, p.host, p.token)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s got %d, want %d", body["op"], w.Code, status)
		}
		for _, secret := range []string{root, dir, "private content", "private failure", "@v1", "data:image"} {
			escaped, _ := json.Marshal(secret)
			if bytes.Contains(w.Body.Bytes(), escaped[1:len(escaped)-1]) {
				t.Fatal("private input, path or internal reference in response")
			}
		}
		if status != 200 || body["op"] == "messages" {
			if strings.Contains(w.Body.String(), a.Data) || strings.Contains(w.Body.String(), b.Data) {
				t.Fatal("image bytes in history or error response")
			}
		}
		return w.Body.Bytes()
	}
	history := object{"op": "messages", "workspaceID": s.Scope, "sessionID": s.ID}
	var view struct {
		Messages []struct {
			Role, Text string
			Images     []struct {
				MessageID, Name string
				PartIndex       int
			}
		}
	}
	if err := json.Unmarshal(post(history, 200), &view); err != nil {
		t.Fatal(err)
	}
	history["limit"] = 1
	var window object
	if err := json.Unmarshal(post(history, 200), &window); err != nil || len(window["messages"].([]any)) != 1 || window["messages"].([]any)[0].(object)["images"] != nil || window["previous"] == nil {
		t.Fatal("reply-only window exposed an earlier image", err)
	}
	history["before"] = window["previous"]
	var older object
	if err := json.Unmarshal(post(history, 200), &older); err != nil || older["latest"] != false || len(older["messages"].([]any)[0].(object)["images"].([]any)) != 2 {
		t.Fatal("missing images on the original input page", err)
	}
	users := 0
	for _, line := range view.Messages {
		if line.Role != "user" {
			if len(line.Images) != 0 {
				t.Fatal("non-user images exposed")
			}
			continue
		}
		if len(line.Images) != 2 || !strings.Contains(line.Text, "附件 · 粘贴图片.png、a.txt、粘贴图片.png") {
			t.Fatal("missing image metadata or text labels")
		}
		for i, im := range line.Images {
			want := []uploadPart{a, b}[i]
			if im.MessageID == "" || im.MessageID != ms[users].ID || im.Name != want.Name || im.PartIndex != []int{2, 5}[i] {
				t.Fatal("wrong message or part index")
			}
			body := object{"op": "messageImage", "workspaceID": s.Scope, "sessionID": s.ID, "messageID": im.MessageID, "partIndex": im.PartIndex}
			var got uploadPart
			if err := json.Unmarshal(post(body, 200), &got); err != nil || got != want {
				t.Fatal("reloaded image cannot be reused as an upload", err)
			}
		}
		users++
	}
	if users != 2 || calls.Load() != 2 {
		t.Fatal("missing failed/successful input or model call during lookup")
	}
	// Both test workspaces resolve to the same engine. Reject the foreign
	// scope before exposing even the transcript or its attachment labels.
	history["workspaceID"] = "other"
	if reply := post(history, 403); bytes.Contains(reply, []byte(`"messages"`)) ||
		bytes.Contains(reply, []byte(`"images"`)) || bytes.Contains(reply, []byte(a.Name)) {
		t.Fatal("foreign workspace received history or image metadata")
	}
	body := object{"op": "messageImage", "workspaceID": "other", "sessionID": s.ID, "messageID": ms[0].ID, "partIndex": 2}
	post(body, 403)
	body["workspaceID"], body["partIndex"] = s.Scope, 3
	post(body, 409)
	delete(body, "partIndex")
	post(body, 400)
	body["partIndex"], body["ref"] = 2, ms[0].Parts[2].Ref
	post(body, 400)
}

func TestMessageImageInvalidDataAndHistoryOnly(t *testing.T) {
	ctx := t.Context()
	cfg := app.Config{DataDir: t.TempDir(), Root: t.TempDir(), Toolset: toolset.Only("read_file"),
		Model: uploadVisionModel{func(context.Context, core.Request) (core.Reply, error) {
			return core.Reply{Text: "ok"}, nil
		}}}
	e, err := app.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s := uploadSession(t, e)
	// Simulate an upload from a different host that checked only the signature.
	parts := []core.Part{{Kind: "text", Text: "keep this text"}, {Kind: "image"}}
	img := app.ImageUpload{Index: 1, Name: "invalid.png", Data: []byte("\x89PNG\r\n\x1a\n")}
	run, err := s.SendPartsWithUploads(ctx, parts[0].Text, parts, []app.ImageUpload{img})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := e.Runs().Wait(ctx, run.ID); err != nil || result.State != "Succeeded" {
		t.Fatal(result.State, err)
	}
	q := request{WorkspaceID: s.Scope, SessionID: s.ID}
	view, err := (&host{}).sessionMessages(ctx, e, q)
	if err != nil {
		t.Fatal(err)
	}
	line := view["messages"].([]object)[0]
	if line["text"] != "keep this text" || line["images"] == nil {
		t.Fatal("reading metadata tried to decode a broken image")
	}
	q.MessageID, q.PartIndex = line["images"].([]object)[0]["messageID"].(string), &img.Index
	if out, err := messageImage(ctx, e, q); !errors.Is(err, errUploadImage) || out != nil {
		t.Fatal("invalid data was returned to the window", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Toolset = toolset.None()
	e, err = app.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	view, err = (&host{}).sessionMessages(ctx, e, q)
	if err != nil || view["historyOnly"] != true {
		t.Fatal("expected history-only session", err)
	}
	line = view["messages"].([]object)[0]
	if line["text"] != "keep this text" || line["images"] != nil {
		t.Fatal("history-only projection must keep text and omit images")
	}
	if out, err := messageImage(ctx, e, q); !errors.Is(err, app.ErrHistoryOnly) || out != nil {
		t.Fatal("image lookup on history-only session", err)
	}
}
