package app

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestSessionIndexPageMatchesLatestRuns(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	e := mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo", Mode: core.WorkspaceWrite})
	for _, id := range []string{"a", "b", "d", "e"} {
		mustCreate(t, e, SessionConfig{ID: id, Title: "title " + id, Scope: "scope-" + id})
	}
	if _, err := e.Policy().Set(ctx, "scope-b", core.ReadOnly); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := e.update(ctx, func(tx Transaction) error {
		s, err := get[sessionRow](tx, "sessions", "a")
		if err != nil {
			return err
		}
		s.Version, s.Busy = 17, "old-busy"
		if err = put(tx, "sessions", s.ID, s); err != nil {
			return err
		}
		for _, row := range []runRow{
			{Run: Run{ID: "old-busy", SessionID: "a", TaskID: "task", State: "Running", WaitReason: "approval", ApprovalID: "pending", Version: 4, Cursor: 99}, Started: now.Add(-time.Hour)},
			{Run: Run{ID: "new-active", SessionID: "a", State: "Running"}, Started: now},
			{Run: Run{ID: "new-finished", SessionID: "a", State: "Succeeded"}, Started: now.Add(time.Hour)},
			{Run: Run{ID: "finished-a", SessionID: "b", State: "Failed"}, Started: now},
			{Run: Run{ID: "finished-b", SessionID: "b", State: "Unknown", Version: 5, Cursor: 6}, Started: now},
			{Run: Run{ID: "other-page", SessionID: "e", State: "Succeeded"}, Started: now},
		} {
			if err := put(tx, "runs", row.ID, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	latest, err := e.LatestRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var next string
	for _, engine := range []*Engine{nil, e} {
		page, err := ReadSessionIndex(ctx, dir, engine, "", Page{Limit: 2})
		if err != nil || len(page.Items) != 2 || page.Next == "" {
			t.Fatal(page, err)
		}
		a, b := page.Items[0], page.Items[1]
		if a.ID != "a" || a.Run != latest["a"] || a.Run.ID != "old-busy" || a.Run.Version != 4 || a.Run.Cursor != 99 || a.Run.ApprovalID != "pending" || a.Version != 17 || a.UpdatedAt.IsZero() {
			t.Fatalf("busy projection: %+v", a)
		}
		if b.ID != "b" || b.Run != latest["b"] || b.Run.ID != "finished-b" || b.Scope != "scope-b" || b.Verified != (engine != nil) {
			t.Fatalf("tie projection: %+v", b)
		}
		if engine == nil && b.AccessMode != "" || engine != nil && b.AccessMode != core.ReadOnly {
			t.Fatalf("incorrect permission ceiling: %+v", b)
		}
		next = page.Next
	}
	// Inserting before the cursor and removing its own row cannot shift d/e.
	mustCreate(t, e, SessionConfig{ID: "aa"})
	if err := e.update(ctx, func(tx Transaction) error { return tx.Delete("sessions", "b") }); err != nil {
		t.Fatal(err)
	}
	page, err := ReadSessionIndex(ctx, dir, nil, "", Page{After: next, Limit: 2})
	if err != nil || len(page.Items) != 2 || page.Items[0].ID != "d" || page.Items[0].Run.ID != "" || page.Items[1].Run != latest["e"] || page.Next != "" {
		t.Fatal(page, err)
	}
	for _, p := range []Page{{Limit: -1}, {Limit: 201}, {After: "2"}, {After: "s1.!"}, {After: "s1."}} {
		if _, err = ReadSessionIndex(ctx, dir, nil, "", p); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("accepted %+v: %v", p, err)
		}
	}
}

func TestSessionIndexDoesNotOpenTranscript(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	e := mustOpen(t, Config{DataDir: dir, ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{ID: "bot", Scope: "bot:other"})
	if result, err := s.Chat(ctx, "example"); err != nil || result.State != "Succeeded" {
		t.Fatal(result, err)
	}
	path := transcriptPath(t, e, s.ID)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".offline"); err != nil {
		t.Fatal(err)
	}
	p, err := ReadSessionIndex(ctx, dir, nil, s.ID, Page{})
	if err != nil || len(p.Items) != 1 || p.Items[0].Run.State != "Succeeded" || p.Items[0].Run.Cursor == 0 || p.Items[0].Verified {
		t.Fatal(p, err)
	}
	if pending, err := LocalRecoveryCandidate(ctx, dir); err != nil || pending != nil {
		t.Fatalf("idle transcript: %v %v", pending, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recreated transcript", err)
	}
}
