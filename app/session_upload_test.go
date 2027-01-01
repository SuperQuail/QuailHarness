package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

type sessionVisionModel struct{ core.ModelFunc }

func (sessionVisionModel) SupportsVision() bool { return true }

func sessionPNG(t *testing.T, gray byte) []byte {
	t.Helper()
	var b bytes.Buffer
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.Pix[0] = gray
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSessionUploadFirstTurnAtomicReplay(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	model := sessionVisionModel{func(_ context.Context, req core.Request) (core.Reply, error) {
		calls.Add(1)
		if len(req.Messages) != 1 || req.Messages[0].Text != "" || len(req.Messages[0].Parts) != 2 {
			t.Error("expected one image-only turn")
		}
		return core.Reply{Text: "seen"}, nil
	}}
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: model})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	other, err := e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	parts := []core.Part{{Kind: "image"}, {Kind: "image"}}
	a := ImageUpload{Index: 0, Name: "a.png", Data: sessionPNG(t, 1)}
	b := ImageUpload{Index: 1, Name: "b.png", Data: sessionPNG(t, 2)}
	opts := []Option{Key("first"), Expect(1)}
	type result struct {
		run Run
		err error
	}
	results := make(chan result, 2)
	for _, handle := range []*Session{s, other} {
		go func() {
			r, err := handle.SendPartsWithUploads(ctx, "", parts, []ImageUpload{a, b}, opts...)
			results <- result{r, err}
		}()
	}
	x, y := <-results, <-results
	if x.err != nil || y.err != nil || x.run.ID == "" || x.run.ID != y.run.ID || parts[0].Ref != "" || parts[1].Ref != "" {
		t.Fatal("concurrent admission or caller input mutation", x.err, y.err)
	}
	if got, err := e.Runs().Wait(ctx, x.run.ID); err != nil || got.State != "Succeeded" {
		t.Fatal(got.State, err)
	}
	replay, err := s.SendPartsWithUploads(ctx, "", parts, []ImageUpload{b, a}, opts...)
	if err != nil || replay.ID != x.run.ID || calls.Load() != 1 {
		t.Fatal("keyed replay repeated work", err)
	}
	for _, pair := range [][]ImageUpload{
		{{Index: 0, Name: "new.png", Data: a.Data}, b},
		{{Index: 0, Name: a.Name, Data: b.Data}, b},
		{{Index: 1, Name: a.Name, Data: a.Data}, {Index: 0, Name: b.Name, Data: b.Data}},
	} {
		if _, err := s.SendPartsWithUploads(ctx, "", parts, pair, opts...); !errors.Is(err, core.ErrConflict) {
			t.Fatal("key accepted changed image metadata or content", err)
		}
	}
	page, err := s.Messages(ctx, Page{})
	if err != nil || len(page.Items) != 2 || len(page.Items[0].Parts) != 2 || len(bucketRows[artifactRow](t, e, "artifacts")) != 2 {
		t.Fatal("wrong transcript or artifact count", err)
	}
	for i, upload := range []ImageUpload{a, b} {
		ref := page.Items[0].Parts[i].Ref
		row, data, err := (artifactsService{e}).readArtifact(ctx, nil, ref, 1)
		if err != nil || !bytes.Equal(data, upload.Data) || row.Name != upload.Name || row.TaskID != x.run.TaskID || row.SessionID != s.ID || row.Scope != s.Scope {
			t.Fatal("wrong image, order or owner", err)
		}
		receipt, err := read[operation](ctx, e, "requests", "first")
		if err != nil || strings.Contains(string(raw([]any{receipt, page.Items})), base64.StdEncoding.EncodeToString(data)) {
			t.Fatal("encoded image in receipt or messages", err)
		}
	}
	ref := page.Items[0].Parts[0].Ref
	peer := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	if _, err := peer.SendParts(ctx, []core.Part{{Kind: "image", Ref: ref}}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("same-scope session reused a private upload", err)
	}
	if _, err := e.GrantSource(ctx, SourceGrant{SessionID: peer.ID, Kind: "artifact", Purpose: "read", Ref: ref}); !errors.Is(err, core.ErrDenied) {
		t.Fatal("same-scope source grant exposed a private upload", err)
	}
	shared, err := e.Publish(ctx, x.run.TaskID, "report.txt", []byte("project"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.GrantSource(ctx, SourceGrant{SessionID: peer.ID, Kind: "artifact", Purpose: "read", Ref: shared.Ref}); err != nil {
		t.Fatal("ordinary artifact visibility changed", err)
	}
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Artifacts().Read(ctx, ref); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("deleted upload still readable", err)
	}
}

func TestSessionUploadUserTextBindsReceipt(t *testing.T) {
	ctx := integrationContext(t)
	var calls atomic.Int32
	model := sessionVisionModel{func(context.Context, core.Request) (core.Reply, error) {
		if calls.Add(1) == 1 {
			return core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"Which image?"}`)}}, nil
		}
		return core.Reply{Text: "seen"}, nil
	}}
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: model, Toolset: toolset.Of(toolset.Questions)})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	const typed, full = "原文", "原文\n附件内容"
	parts := []core.Part{{Kind: "text", Text: full}, {Kind: "image"}}
	check := func(key string, count int, submit func(string) (string, error)) string {
		t.Helper()
		// A byte prefix ending inside a UTF-8 character is invalid too.
		for _, forged := range []string{"附件内容", typed[:1]} {
			if _, err := submit(forged); !errors.Is(err, core.ErrInvalid) {
				t.Fatal(key, "accepted a forged user text boundary", err)
			}
		}
		if _, err := read[operation](ctx, e, "requests", key); !errors.Is(err, core.ErrNotFound) ||
			len(bucketRows[artifactRow](t, e, "artifacts")) != count || calls.Load() != int32(count) {
			t.Fatal(key, "rejected input wrote a receipt, stored an image or ran the model", err)
		}
		id, err := submit(typed)
		if err != nil || id == "" {
			t.Fatal(key, err)
		}
		// All other fields, including the parts and key, remain identical.
		for _, changed := range []string{"", "原", full} {
			if _, err := submit(changed); !errors.Is(err, core.ErrConflict) {
				t.Fatal(key, "accepted a changed user text boundary", err)
			}
		}
		if replay, err := submit(typed); err != nil || replay != id ||
			len(bucketRows[artifactRow](t, e, "artifacts")) != count+1 || parts[1].Ref != "" {
			t.Fatal(key, "replay changed the original operation", err)
		}
		return id
	}
	first := []ImageUpload{{Index: 1, Name: "first.png", Data: sessionPNG(t, 1)}}
	id := check("first", 0, func(text string) (string, error) {
		run, err := s.SendPartsWithUploads(ctx, text, parts, first, Key("first"), Expect(1))
		return run.ID, err
	})
	if result, err := e.waitRun(ctx, id, true); err != nil || result.WaitReason != "input" {
		t.Fatal(result, err)
	}
	run, err := e.Runs().Status(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	second := []ImageUpload{{Index: 1, Name: "second.png", Data: sessionPNG(t, 2)}}
	check("second", 1, func(text string) (string, error) {
		rec, err := s.AppendPartsWithUploads(ctx, id, text, parts, second, Key("second"), Expect(run.Version))
		return rec.ID, err
	})
	if result, err := e.Runs().Wait(ctx, id); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	rows := bucketRows[runRow](t, e, "runs")
	if len(rows) != 1 || len(rows[0].Timeline) != 1 || rows[0].UserTextBytes == nil || *rows[0].UserTextBytes != len(typed) ||
		rows[0].Timeline[0].UserTextBytes == nil || *rows[0].Timeline[0].UserTextBytes != len(typed) || s.Version != 2 || calls.Load() != 2 {
		t.Fatal("unexpected run, append, boundary, version or model call count", len(rows), s.Version, calls.Load())
	}
}

func TestSessionUploadAppendToQuestion(t *testing.T) {
	ctx := integrationContext(t)
	store := &compactionBucketFailureStore{Store: NewMemoryStore(), bucket: "requests"}
	model := sessionVisionModel{func(_ context.Context, req core.Request) (core.Reply, error) {
		if len(req.Messages) == 1 {
			return core.Reply{Calls: []core.ProposedCall{callForTest("q", "ask_user", `{"question":"Which image?"}`)}}, nil
		}
		ms := req.Messages
		if len(ms) != 4 || ms[2].Role != "tool" || ms[2].Parts[0].CallID != "q" || ms[2].Parts[0].Failed ||
			ms[3].Role != "user" || !modelInputHasImage(ms[3]) || ms[3].Parts[0].Ref == "" {
			t.Error("expected a question receipt followed by the uploaded image")
		}
		return core.Reply{Text: "seen"}, nil
	}}
	e := mustOpen(t, Config{Store: store, Model: model, Toolset: toolset.Of(toolset.Questions)})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	peer := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	r, err := s.Chat(ctx, "inspect")
	if err != nil || r.WaitReason != "input" {
		t.Fatal(r, err)
	}
	run, err := e.Runs().Status(ctx, r.RunID)
	if err != nil {
		t.Fatal(err)
	}
	parts := []core.Part{{Kind: "image"}}
	images := []ImageUpload{{Name: "screenshot.png", Data: sessionPNG(t, 10)}}
	opts := []Option{Expect(run.Version), Key("answer")}
	if _, err := peer.AppendPartsWithUploads(ctx, run.ID, "", parts, images, opts...); !errors.Is(err, core.ErrConflict) {
		t.Fatal("accepted another session's run", err)
	}
	store.fail.Store(true)
	if _, err := s.AppendPartsWithUploads(ctx, run.ID, "", parts, images, opts...); err == nil {
		t.Fatal("expected receipt write failure")
	}
	store.fail.Store(false)
	if got, err := e.Runs().Status(ctx, run.ID); err != nil || got.WaitReason != "input" || got.Version != run.Version ||
		len(bucketRows[artifactRow](t, e, "artifacts")) != 0 || parts[0].Ref != "" {
		t.Fatal("failed append changed state", got, err)
	}
	if _, err := s.AppendPartsWithUploads(ctx, run.ID, "", parts, images, opts...); err != nil {
		t.Fatal(err)
	}
	if got, err := e.Runs().Wait(ctx, run.ID); err != nil || got.State != "Succeeded" || got.Text != "seen" {
		t.Fatal(got, err)
	}
}

func TestSessionUploadManualBinding(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{DataDir: t.TempDir(), Model: answerModel("ok")})
	in := botDispatch("hidden", "read", core.ReadOnly)
	in.Scope = in.WorkspaceID
	r, err := e.StartBotSession(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Runs().Wait(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckManual(ctx, in.WorkspaceID); !errors.Is(err, core.ErrDenied) {
		t.Fatal("same-scope Bot dispatch appeared manual", err)
	}
}

func TestSessionUploadRollbackAndGuards(t *testing.T) {
	ctx := integrationContext(t)
	store := &compactionBucketFailureStore{Store: NewMemoryStore(), bucket: "requests"}
	e := mustOpen(t, Config{Store: store, Model: sessionVisionModel{func(context.Context, core.Request) (core.Reply, error) {
		return core.Reply{Text: "ok"}, nil
	}}})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	parts := []core.Part{{Kind: "image"}}
	valid := ImageUpload{Index: 0, Name: "one.png", Data: sessionPNG(t, 3)}
	for _, bad := range [][]ImageUpload{
		nil, {valid, valid}, {{Index: 1, Name: valid.Name, Data: valid.Data}},
		{{Name: `C:\secret.png`, Data: valid.Data}}, {{Name: "x", Data: []byte("not an image")}},
		{{Name: "large.png", Data: make([]byte, (4<<20)+1)}}, make([]ImageUpload, 13),
	} {
		if _, err := s.SendPartsWithUploads(ctx, "", parts, bad); err == nil {
			t.Fatal("invalid image admitted")
		}
	}
	if _, err := s.SendPartsWithUploads(ctx, "", []core.Part{{Kind: "image", Ref: "forged"}}, []ImageUpload{valid}); !errors.Is(err, core.ErrInvalid) {
		t.Fatal("upload replaced an existing reference", err)
	}
	if _, err := s.SendPartsWithUploads(ctx, "", parts, []ImageUpload{valid}, Expect(2)); !errors.Is(err, core.ErrConflict) {
		t.Fatal("stale version", err)
	}
	store.fail.Store(true)
	if _, err := s.SendPartsWithUploads(ctx, "", parts, []ImageUpload{valid}, Key("fail")); err == nil {
		t.Fatal("expected the final receipt write to fail")
	}
	store.fail.Store(false)
	requireNoArchiveRows(t, ctx, e)
	if runs, err := e.LatestRuns(ctx); err != nil || len(runs) != 0 || s.Version != 1 {
		t.Fatal("transaction left a run or advanced the session", err)
	}
	if _, err := e.Runs().ByKey(ctx, "fail"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal("failed transaction left a receipt", err)
	}
	if encoded, err := json.Marshal(valid); err != nil || bytes.Contains(encoded, []byte("Data")) {
		t.Fatal("image bytes were serializable", err)
	}
	r, err := s.SendPartsWithUploads(ctx, "", parts, []ImageUpload{valid}, Key("fail"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.Runs().Wait(ctx, r.ID); err != nil || got.State != "Succeeded" {
		t.Fatal("retry after rollback", got.State, err)
	}
}
