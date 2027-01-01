package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/superquail/quailharness/core"
)

// A fork inherits every mark in its source compaction chain, not only the
// active head. Deleting the source must retain every archive in that chain,
// including manifest chunks belonging to an older compaction.
func TestCompactionArchiveRetentionKeepsEntireInheritedChain(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{
		Model: core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
			if isSummary(req) {
				return core.Reply{Text: "handoff"}, nil
			}
			return core.Reply{Text: "answer"}, nil
		}),
		// Leave enough room for the large first turn so the test exercises
		// archive chunking instead of failing the context limit.
		ContextWindow: 16 << 20,
	})
	s := mustCreate(t, e, SessionConfig{})
	if got, err := s.Chat(ctx, "OLD_CHAIN_MARKER "+strings.Repeat("a", 1<<20)); err != nil || got.State != "Succeeded" {
		t.Fatalf("first chat: %+v err=%v", got, err)
	}
	if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version), Key("compact-chain-old")); err != nil {
		t.Fatal(err)
	}
	s, err := e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldHead, err := e.Context().Summary(ctx, s.ID)
	if err != nil || oldHead.ArchiveRef == "" {
		t.Fatalf("first compaction archive: %+v err=%v", oldHead, err)
	}
	if got, err := s.Chat(ctx, "NEW_CHAIN_MARKER"); err != nil || got.State != "Succeeded" {
		t.Fatalf("second chat: %+v err=%v", got, err)
	}
	if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version), Key("compact-chain-new")); err != nil {
		t.Fatal(err)
	}
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	newHead, err := e.Context().Summary(ctx, s.ID)
	if err != nil || newHead.ArchiveRef == "" || newHead.ArchiveRef == oldHead.ArchiveRef {
		t.Fatalf("second compaction archive: %+v err=%v", newHead, err)
	}

	var chain []core.Compaction
	if err := e.store.View(ctx, func(r Reader) error {
		var err error
		chain, err = compactionChain(r, s.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(chain) != 2 || chain[0].ArchiveRef != oldHead.ArchiveRef || chain[1].ArchiveRef != newHead.ArchiveRef {
		t.Fatalf("source chain = %+v", chain)
	}

	refsFor := func(ref string) []string {
		t.Helper()
		var refs []string
		if err := e.store.View(ctx, func(r Reader) error {
			var err error
			refs, err = archiveReferences(r, ref)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return refs
	}
	oldRefs := refsFor(oldHead.ArchiveRef)
	newRefs := refsFor(newHead.ArchiveRef)
	if len(oldRefs) < 2 {
		t.Fatalf("older archive has no manifest chunks: %v", oldRefs)
	}
	var retained []string
	for _, ref := range append(slices.Clone(oldRefs), newRefs...) {
		if !slices.Contains(retained, ref) {
			retained = append(retained, ref)
		}
	}

	branch, err := s.Fork(ctx, newHead.Point, Key("fork-archive-chain"))
	if err != nil {
		t.Fatal(err)
	}
	var branchChain []core.Compaction
	if err := e.store.View(ctx, func(r Reader) error {
		var err error
		branchChain, err = compactionChain(r, branch.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(branchChain) != 2 || branchChain[0].ArchiveRef != oldHead.ArchiveRef || branchChain[1].ArchiveRef != newHead.ArchiveRef {
		t.Fatalf("fork did not inherit both chain nodes: %+v", branchChain)
	}

	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version), Key("delete-archive-chain-source")); err != nil {
		t.Fatal(err)
	}

	for _, archive := range []struct {
		name   string
		refs   []string
		marker string
	}{
		{"older", oldRefs, "OLD_CHAIN_MARKER"},
		{"newer", newRefs, "NEW_CHAIN_MARKER"},
	} {
		var contents strings.Builder
		for _, ref := range archive.refs {
			data, err := e.Artifacts().Read(ctx, ref)
			if err != nil {
				t.Fatalf("%s archive read after source deletion: %s: %v", archive.name, ref, err)
			}
			contents.Write(data)
		}
		if !strings.Contains(contents.String(), archive.marker) {
			t.Fatalf("%s archive does not contain %q", archive.name, archive.marker)
		}
		if archive.name == "older" && strings.Contains(contents.String(), "NEW_CHAIN_MARKER") {
			t.Fatal("older archive unexpectedly contains newer messages")
		}
		probe := taskRow{Task: Task{ID: "fork-archive-probe-" + archive.name}, SessionID: branch.ID, Scope: branch.Scope}
		out, err := e.resourceTool(ctx, probe, resourceCall("artifact_read", map[string]any{"artifact_id": archive.refs[0], "start": 1, "end": 1}))
		if err != nil {
			t.Fatalf("fork lost access to %s archive %s: %v", archive.name, archive.refs[0], err)
		}
		var got struct {
			Content string `json:"content"`
			Total   int    `json:"total"`
		}
		if err := json.Unmarshal(out, &got); err != nil || got.Content == "" || got.Total == 0 {
			t.Fatalf("fork archive_read %s: %s %v", archive.name, out, err)
		}
	}

	for _, ref := range retained {
		if err := e.store.View(ctx, func(r Reader) error {
			return validateArtifact(r, ref, branch.Scope, branch.ID)
		}); err != nil {
			t.Fatalf("fork cannot read retained archive ref %s: %v", ref, err)
		}
	}

	var remaining []artifactRow
	if err := e.store.View(ctx, func(r Reader) error {
		var err error
		remaining, err = rows[artifactRow](r, "artifacts")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(remaining) != len(retained) {
		t.Fatalf("retained %d artifacts, want exactly the %d chain refs", len(remaining), len(retained))
	}

	other := mustCreate(t, e, SessionConfig{})
	unrelated := taskRow{Task: Task{ID: "unrelated-archive-probe"}, SessionID: other.ID, Scope: other.Scope}
	for _, ref := range []string{oldHead.ArchiveRef, newHead.ArchiveRef} {
		if _, err := e.resourceTool(ctx, unrelated, resourceCall("artifact_read", map[string]any{"artifact_id": ref})); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("archive %s leaked to an unrelated session: %v", ref, err)
		}
	}
	for _, ref := range retained {
		if err := e.store.View(ctx, func(r Reader) error {
			return validateArtifact(r, ref, "another-scope", other.ID)
		}); !errors.Is(err, core.ErrDenied) {
			t.Fatalf("archive ref %s leaked to another scope: %v", ref, err)
		}
	}
}
