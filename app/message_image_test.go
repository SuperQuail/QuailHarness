package app

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

func TestMessageImageOnlyCurrentUserUpload(t *testing.T) {
	ctx := t.Context()
	e := mustOpen(t, Config{Store: NewMemoryStore(), Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
		t.Error("image lookup contacted a model")
		return core.Reply{}, core.ErrDenied
	})})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	peer := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	data := sessionPNG(t, 17)
	var ref string
	if err := e.update(ctx, func(tx Transaction) error {
		im := sessionImage{Name: "paste.png", Digest: digest(data), data: data}
		var err error
		ref, err = im.store(tx, taskRow{Scope: s.Scope, SessionID: s.ID})
		if err != nil {
			return err
		}
		ordinary := artifactRow{Artifact: Artifact{ID: "report", Ref: "report@v1", Version: 1, Digest: digest(data)},
			resourceOwner: resourceOwner{Scope: s.Scope, SessionID: s.ID}, Name: `C:\private\report.png`, Kind: "png"}
		if err := put(tx, "artifacts", ordinary.ID, ordinary); err != nil {
			return err
		}
		if err := tx.Put("artifact_data", ordinary.ID, data); err != nil {
			return err
		}
		parts := []core.Part{{Kind: "image", Ref: ref}, {Kind: "text", Text: ref}, {Kind: "image", Ref: ordinary.Ref},
			{Kind: "image", Ref: strings.TrimSuffix(ref, "@v1")}, {Kind: "image", Ref: ref + "0"}}
		// A fork can contain the same logical message ID and the same ref.
		for _, id := range []string{s.ID, peer.ID} {
			if err := put(tx, "messages", id, []core.Message{{ID: "user", Role: "user", Parts: parts},
				{ID: "answer", Role: "assistant", Parts: parts}, {ID: "tool", Role: "tool", Parts: parts}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refs := []string{ref, "report@v1", "missing@v1", strings.TrimSuffix(ref, "@v1")}
	names, err := s.UploadedImageNames(ctx, s.Scope, refs)
	if err != nil || len(names) != 1 || names[ref] != "paste.png" {
		t.Fatal("metadata must be limited to exact session uploads", err)
	}
	if names, err := peer.UploadedImageNames(ctx, peer.Scope, refs); err != nil || len(names) != 0 {
		t.Fatal("cross-session metadata", err)
	}
	image, err := s.ReadMessageImage(ctx, s.Scope, "user", 0)
	if err != nil || image.Name != "paste.png" || !bytes.Equal(image.Data, data) {
		t.Fatal("missing visible upload", err)
	}
	deny := func(handle *Session, workspace, message string, index int) {
		t.Helper()
		file, err := handle.ReadMessageImage(ctx, workspace, message, index)
		if err == nil || file.Name != "" || file.Data != nil {
			t.Fatalf("exposed %s part %d", message, index)
		}
	}
	deny(peer, s.Scope, "user", 0)
	deny(s, "another", "user", 0)
	for _, id := range []string{"", "answer", "tool", "missing", ref} {
		deny(s, s.Scope, id, 0)
	}
	for _, index := range []int{-1, 1, 2, 3, 4, 5} {
		deny(s, s.Scope, "user", index)
	}
	e.displayOnly.Store(s.ID, s.Version)
	deny(s, s.Scope, "user", 0)
	if _, err := s.UploadedImageNames(ctx, s.Scope, refs); !errors.Is(err, ErrHistoryOnly) {
		t.Fatal("stale handle exposed history-only metadata", err)
	}
	e.displayOnly.Delete(s.ID)
	if err := e.update(ctx, func(tx Transaction) error {
		return put(tx, "bot_dispatch", "hidden", struct{ Run Run }{Run{SessionID: s.ID}})
	}); err != nil {
		t.Fatal(err)
	}
	deny(s, s.Scope, "user", 0)
	if err := e.update(ctx, func(tx Transaction) error {
		if err := tx.Delete("bot_dispatch", "hidden"); err != nil {
			return err
		}
		return tx.Put("artifact_data", strings.TrimSuffix(ref, "@v1"), []byte("corrupt"))
	}); err != nil {
		t.Fatal(err)
	}
	deny(s, s.Scope, "user", 0)
	if err := e.update(ctx, func(tx Transaction) error {
		if err := tx.Put("artifact_data", strings.TrimSuffix(ref, "@v1"), data); err != nil {
			return err
		}
		return put(tx, "messages", s.ID, []core.Message{{ID: "user", Role: "user", Text: "revised"}})
	}); err != nil {
		t.Fatal(err)
	}
	deny(s, s.Scope, "user", 0)
}
