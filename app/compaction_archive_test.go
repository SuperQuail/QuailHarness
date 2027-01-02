package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
)

func archiveRefFromSummary(text string) string {
	const marker = `artifact_id "`
	i := strings.Index(text, marker)
	if i < 0 {
		return ""
	}
	rest := text[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func TestCompactionArchiveHonorsToolAccess(t *testing.T) {
	for _, test := range []struct {
		name     string
		tools    toolset.Set
		textOnly bool
	}{
		{"no reader", toolset.Of(toolset.Discovery), false},
		{"no discovery", toolset.Of(toolset.ArtifactRead), false},
		{"no model tools", toolset.Of(toolset.ArtifactRead, toolset.Discovery), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := integrationContext(t)
			var model core.LanguageModel = core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if isSummary(req) {
					return core.Reply{Text: "handoff"}, nil
				}
				if req.Messages[len(req.Messages)-1].Text == "original" {
					return core.Reply{Text: strings.Repeat("old ", 1000)}, nil
				}
				text := req.Messages[0].Text
				if !strings.Contains(text, "historical data only") || strings.Contains(text, "artifact_read") {
					return core.Reply{}, fmt.Errorf("unauthorized archive guidance: %.350s", text)
				}
				return core.Reply{Text: "continued"}, nil
			})
			if test.textOnly {
				model = noToolCatalogModel{model.Generate}
			}
			e := mustOpen(t, Config{Model: model, Toolset: test.tools})
			s := mustCreate(t, e, SessionConfig{})
			if r, err := s.Chat(ctx, "original"); err != nil || r.State != "Succeeded" {
				t.Fatal(r, err)
			}
			if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version), Key("manual")); err != nil {
				t.Fatal(err)
			}
			s, err := e.Sessions().Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if r, err := s.Chat(ctx, "next"); err != nil || r.State != "Succeeded" {
				t.Fatal(r.State, r.Reason, err)
			}
		})
	}
}

func TestCompactionArchiveIsReadableAfterRestartAndFork(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1700)
	const question = "original question UNCHANGED_ARCHIVE_MARKER"
	var mu sync.Mutex
	var refs, toolOutputs []string
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			return core.Reply{Text: "archived handoff"}, nil
		}
		last := req.Messages[len(req.Messages)-1]
		if strings.Contains(req.Messages[0].Text, "artifact_read using artifact_id") {
			if last.Role == "tool" && strings.Contains(last.Text, "UNCHANGED_ARCHIVE_MARKER") {
				mu.Lock()
				toolOutputs = append(toolOutputs, last.Text)
				mu.Unlock()
				if !strings.Contains(last.Text, "original question") {
					return core.Reply{}, fmt.Errorf("artifact_read did not return archived original messages")
				}
				return core.Reply{Text: "continued"}, nil
			}
			loaded := slices.ContainsFunc(req.Tools, func(d core.ToolDef) bool { return d.Ref.Name == "artifact_read" })
			if !loaded {
				if last.Role == "tool" {
					var candidates struct {
						Candidates []struct{ Name, Version string }
					}
					if json.Unmarshal([]byte(last.Text), &candidates) != nil {
						return core.Reply{}, fmt.Errorf("artifact_read was not available: %q", last.Text)
					}
					for _, candidate := range candidates.Candidates {
						if candidate.Name == "artifact_read" {
							args := raw(map[string]any{"select": map[string]string{"name": candidate.Name, "version": candidate.Version}})
							return core.Reply{Calls: []core.ProposedCall{callForTest("load-archive-read", "tool_search", string(args))}}, nil
						}
					}
					return core.Reply{}, fmt.Errorf("artifact_read not found in tool_search candidates")
				}
				args := raw(map[string]any{"query": "artifact_read"})
				return core.Reply{Calls: []core.ProposedCall{callForTest("find-archive-read", "tool_search", string(args))}}, nil
			}
			ref := archiveRefFromSummary(req.Messages[0].Text)
			if ref == "" {
				return core.Reply{}, fmt.Errorf("missing archive footer reference: %q", req.Messages[0].Text)
			}
			mu.Lock()
			refs = append(refs, ref)
			mu.Unlock()
			// Read one JSONL line. Pulling the entire archive into a small
			// context window would itself exceed the model's limit.
			call := core.ProposedCall{CallID: "archive-read", Args: raw(map[string]any{"artifact_id": ref, "start": 2, "end": 2})}
			if def, ok := BuiltinTool("artifact_read"); ok {
				call.Tool = def.Ref
			}
			return core.Reply{Calls: []core.ProposedCall{call}}, nil
		}
		if last.Text == question {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{}, fmt.Errorf("unexpected non-summary request %q", last.Text)
	})
	dir := t.TempDir()
	cfg := Config{DataDir: dir, Model: model, ContextWindow: 2048, Toolset: toolset.Of(toolset.Discovery, toolset.ArtifactRead)}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, question); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	before, err := s.Messages(ctx, Page{})
	if err != nil || len(before.Items) != 2 {
		t.Fatal(before, err)
	}
	result, err := s.Chat(ctx, "next step", Key("archive-compact"))
	if err != nil || result.State != "Succeeded" || result.Compaction == nil || result.CompactionInfo == nil {
		t.Fatalf("compaction with archive: %+v err=%v", result, err)
	}
	archived := result.CompactionInfo.ArchiveRef
	if archived == "" || !strings.Contains(archived, "@v1") {
		t.Fatalf("CompactionInfo.ArchiveRef = %q", archived)
	}
	head, err := e.Context().Summary(ctx, s.ID)
	if err != nil || head.ArchiveRef != archived || head.Summary != "archived handoff" {
		t.Fatalf("summary archive: %+v err=%v", head, err)
	}
	mu.Lock()
	if len(refs) == 0 || refs[0] != archived || len(toolOutputs) == 0 {
		mu.Unlock()
		t.Fatalf("artifact_read did not use the summary archive ref: refs=%v outputs=%d", refs, len(toolOutputs))
	}
	mu.Unlock()
	after, err := s.Messages(ctx, Page{})
	if err != nil || len(after.Items) != 4 {
		t.Fatal(after, err)
	}
	if string(raw(after.Items[:len(before.Items)])) != string(raw(before.Items)) {
		t.Fatal("compaction archive changed authoritative original messages")
	}
	row, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil {
		t.Fatal(err)
	}
	view, err := e.contextHistory(ctx, row)
	if err != nil || len(view) == 0 || !strings.Contains(view[0].Text, archived) || !strings.Contains(view[0].Text, "historical data only") {
		t.Fatalf("summary view footer: %v err=%v", view, err)
	}
	archiveBytes, err := e.Artifacts().Read(ctx, archived)
	if err != nil || !strings.Contains(string(archiveBytes), "UNCHANGED_ARCHIVE_MARKER") {
		t.Fatalf("archive not readable: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t, cfg)
	s, err = e.Sessions().Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	head2, err := e.Context().Summary(ctx, s.ID)
	if err != nil || head2.ArchiveRef != archived || head2.Summary != head.Summary {
		t.Fatalf("summary after restart: %+v err=%v", head2, err)
	}
	if again, err := e.Artifacts().Read(ctx, archived); err != nil || string(again) != string(archiveBytes) {
		t.Fatalf("archive after restart: %v", err)
	}
	branch, err := s.Fork(ctx, head.Point, Key("fork-archive"))
	if err != nil {
		t.Fatal(err)
	}
	branchHead, err := e.Context().Summary(ctx, branch.ID)
	if err != nil || branchHead.ArchiveRef != archived {
		t.Fatalf("fork summary archive: %+v err=%v", branchHead, err)
	}
	branchRow, err := read[sessionRow](ctx, e, "sessions", branch.ID)
	if err != nil || branchRow.ContextAnchor != nil {
		t.Fatalf("fork inherited a context anchor: %+v %v", branchRow.ContextAnchor, err)
	}
	mu.Lock()
	readCount := len(toolOutputs)
	mu.Unlock()
	if got, err := branch.Chat(ctx, "after fork"); err != nil || got.State != "Succeeded" {
		t.Fatalf("forked archive read: %+v err=%v", got, err)
	}
	mu.Lock()
	if len(toolOutputs) != readCount+1 {
		mu.Unlock()
		t.Fatal("fork did not read the archive through artifact_read")
	}
	mu.Unlock()
	if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version), Key("delete-archive-source")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Context().Summary(ctx, branch.ID); err != nil {
		t.Fatalf("deleting the source lost the fork summary: %v", err)
	}
	if got, err := branch.Chat(ctx, "after delete"); err != nil || got.State != "Succeeded" {
		t.Fatalf("archive read after source deletion: %+v err=%v", got, err)
	}
	mu.Lock()
	if len(toolOutputs) != readCount+2 {
		mu.Unlock()
		t.Fatal("fork could not read the archive after the source deletion")
	}
	mu.Unlock()
	other := mustCreate(t, e, SessionConfig{})
	probe := taskRow{Task: Task{ID: "archive-probe"}, SessionID: other.ID, Scope: other.Scope}
	if _, err := e.resourceTool(ctx, probe, resourceCall("artifact_read", map[string]any{"artifact_id": archived})); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("archive leaked to an unrelated session: %v", err)
	}
}

func TestCompactionArchiveChunkManifestIsLossless(t *testing.T) {
	var messages []core.Message
	for i := range 3 {
		messages = append(messages, core.Message{ID: fmt.Sprintf("m%d", i), Role: "user", Text: fmt.Sprintf("MESSAGE-%d-", i) + strings.Repeat("甲", 300000)})
	}
	// One message record alone exceeds a chunk and must be split into UTF-8 pieces.
	messages = append(messages, core.Message{ID: "huge", Role: "user", Text: "OVERSIZED-" + strings.Repeat("乙", 750000)})
	archive, err := buildCompactionArchive("manifest-root", messages)
	if err != nil {
		t.Fatal(err)
	}
	if archive.Primary.ID != "manifest-root" || archive.Primary.Ref != "manifest-root@v1" {
		t.Fatalf("primary archive: %+v", archive.Primary)
	}
	if len(archive.Artifacts) < 3 {
		t.Fatalf("large archive was not chunked: %d parts", len(archive.Artifacts))
	}
	byID := map[string]compactionArchivePart{}
	for _, part := range archive.Artifacts {
		if len(part.Data) > compactionArchiveLimit {
			t.Fatalf("chunk %s is %d bytes, over limit", part.Artifact.ID, len(part.Data))
		}
		if part.Artifact.Digest != digest(part.Data) || part.Artifact.Ref != part.Artifact.ID+"@v1" {
			t.Fatalf("chunk artifact metadata: %+v", part.Artifact)
		}
		byID[part.Artifact.ID] = part
	}
	var header struct {
		Kind    string                           `json:"kind"`
		Count   int                              `json:"count"`
		Chunks  int                              `json:"chunks"`
		Entries []compactionArchiveManifestChunk `json:"entries"`
	}
	if err := json.Unmarshal(byID[archive.Primary.ID].Data, &header); err != nil || header.Kind != "manifest" || header.Count != len(messages) || header.Chunks != len(header.Entries) {
		t.Fatalf("manifest: %+v %v", header, err)
	}
	segments := map[int][]string{}
	wantParts := map[int]int{}
	recovered := map[int]core.Message{}
	for i, entry := range header.Entries {
		part, ok := byID[entry.ArtifactID]
		if !ok || entry.Chunk != i || entry.Ref != part.Artifact.Ref || entry.Digest != part.Artifact.Digest {
			t.Fatalf("manifest entry %d is dangling: %+v", i, entry)
		}
		content := strings.SplitN(string(part.Data), "\n", 2)
		if len(content) != 2 {
			t.Fatalf("chunk %d missing header", i)
		}
		var h compactionArchiveHeader
		if err := json.Unmarshal([]byte(content[0]), &h); err != nil || h.Format != compactionArchiveFormat {
			t.Fatalf("chunk header %d: %q %v", i, content[0], err)
		}
		if entry.Message != nil {
			if h.Kind != "message-segment" || h.Message == nil || *h.Message != *entry.Message || h.Part != entry.Part || h.Parts != entry.Parts {
				t.Fatalf("segment header %d: %+v %+v", i, h, entry)
			}
			segments[*entry.Message] = append(segments[*entry.Message], content[1])
			wantParts[*entry.Message] = entry.Parts
			continue
		}
		if h.Kind != "chunk" {
			t.Fatalf("chunk kind %d = %q", i, h.Kind)
		}
		for _, line := range strings.Split(strings.TrimSuffix(content[1], "\n"), "\n") {
			var rec compactionArchiveRecord
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("chunk record: %q %v", line[:min(len(line), 80)], err)
			}
			if _, duplicate := recovered[rec.Index]; duplicate {
				t.Fatalf("duplicate archive record %d", rec.Index)
			}
			recovered[rec.Index] = rec.Message
		}
	}
	if len(recovered) != 3 {
		t.Fatalf("recovered %d whole records, want 3", len(recovered))
	}
	for i := range 3 {
		if recovered[i].ID != messages[i].ID || recovered[i].Text != messages[i].Text {
			t.Fatalf("recovered record %d differs from its original", i)
		}
	}
	if len(segments[3]) == 0 || len(segments[3]) != wantParts[3] {
		t.Fatalf("oversized record has %d segments, want %d", len(segments[3]), wantParts[3])
	}
	huge := strings.Join(segments[3], "")
	var rec compactionArchiveRecord
	if err := json.Unmarshal([]byte(huge), &rec); err != nil || rec.Index != 3 || rec.Message.ID != "huge" || rec.Message.Text != messages[3].Text {
		t.Fatalf("reassembled oversized record: index=%d id=%q textlen=%d err=%v", rec.Index, rec.Message.ID, len(rec.Message.Text), err)
	}
}

type archiveFailureStore struct {
	*restartStore
	fail atomic.Bool
}

type archiveFailureTx struct {
	Transaction
	fail bool
}

func (t archiveFailureTx) Put(bucket, key string, data []byte) error {
	if t.fail && bucket == "artifacts" {
		return errors.New("injected archive artifact write failure")
	}
	return t.Transaction.Put(bucket, key, data)
}

func (s *archiveFailureStore) Update(ctx context.Context, fn func(Transaction) error) error {
	return s.restartStore.Update(ctx, func(tx Transaction) error {
		return fn(archiveFailureTx{Transaction: tx, fail: s.fail.Load()})
	})
}

// committed returns copies of committed snapshots. Holding the store lock waits
// for an in-flight Update to finish appending its snapshot.
func (s *archiveFailureStore) committed() []Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.snapshots)
}

func snapshotWithEvent(t *testing.T, store *archiveFailureStore, runID, kind string) Store {
	t.Helper()
	for _, snapshot := range store.committed() {
		var found bool
		if err := snapshot.View(t.Context(), func(r Reader) error {
			events, err := rows[Event](r, "events:"+runID)
			if err != nil {
				return err
			}
			for _, event := range events {
				if event.Kind == kind {
					found = true
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if found {
			return snapshot
		}
	}
	t.Fatalf("no committed snapshot contains %s", kind)
	return nil
}

func TestCompactionArchiveFailureInstallsNoBoundary(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1700)
	var summaries atomic.Int32
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			summaries.Add(1)
			return core.Reply{Text: "handoff"}, nil
		}
		if len(req.Messages) == 1 && req.Messages[0].Text == "original" {
			// A provider measurement gives the frame a ContextAnchor that the
			// archive skip must clear along with the other installed fields.
			return core.Reply{Text: old, Usage: costUsage(int64(core.EstimateContextTokens(req)), 1, 0)}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})
	store := &archiveFailureStore{restartStore: newRestartStore()}
	e := mustOpen(t, Config{Store: store, Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	anchored, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || anchored.ContextAnchor == nil {
		t.Fatalf("first answer did not persist a context anchor: %+v %v", anchored.ContextAnchor, err)
	}
	before, err := s.Messages(ctx, Page{})
	if err != nil || len(before.Items) != 2 {
		t.Fatal(before, err)
	}
	store.fail.Store(true)
	result, err := s.Chat(ctx, "next")
	store.fail.Store(false)
	if err != nil || result.State != "Succeeded" || result.Text != "continued" || result.Compaction != nil || result.CompactionInfo != nil {
		t.Fatalf("failed automatic install must skip and continue: %+v err=%v", result, err)
	}
	if summaries.Load() < 1 {
		t.Fatal("archive failure test never exercised the summary path")
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("failed archive left a dangling summary boundary: %v", err)
	}
	arts, err := list[artifactRow](ctx, e, "artifacts")
	if err != nil || len(arts) != 0 {
		t.Fatalf("failed archive left artifact metadata behind: %v %v", arts, err)
	}
	if err := e.store.View(ctx, func(r Reader) error {
		data, err := r.List("artifact_data")
		if err != nil {
			return err
		}
		if len(data) != 0 {
			return fmt.Errorf("failed archive left artifact data behind: %d", len(data))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	after, err := s.Messages(ctx, Page{})
	if err != nil || len(after.Items) != len(before.Items)+2 {
		t.Fatalf("a skipped install must continue the original request: %+v %v", after, err)
	}
	if string(raw(after.Items[:len(before.Items)])) != string(raw(before.Items)) {
		t.Fatalf("failed archive changed the original transcript: %+v", after)
	}
	if after.Items[len(before.Items)].Text != "next" || after.Items[len(before.Items)+1].Text != "continued" {
		t.Fatalf("continued answer did not append the original request: %+v", after.Items)
	}
	events := compactionTrace(t, ctx, e, result.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compaction.failed"}) {
		t.Fatalf("compaction events = %v", got)
	}
	failedAt := -1
	for i, event := range events {
		if event.Kind == "context.compaction.failed" {
			failedAt = i
		}
	}
	continued := false
	if failedAt >= 0 && events[len(events)-1].Kind == "run.finished" {
		for _, event := range events[failedAt+1:] {
			continued = continued || event.Kind == "model.completed"
		}
	}
	if !continued {
		t.Fatalf("original request did not continue after the archive skip: %v", allEventKinds(events))
	}
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.failed").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "install", Reason: "archive"}) {
		t.Fatalf("failed: %+v %v", stopped, err)
	}
	if strings.Contains(string(raw(events)), "injected archive artifact write failure") {
		t.Fatal("archive failure event leaked the error text")
	}
	run, err := e.Runs().Status(ctx, result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	skip := snapshotWithEvent(t, store, result.RunID, "context.compaction.failed")
	var skipped executionFrame
	if err := skip.View(ctx, func(r Reader) error {
		var err error
		skipped, err = get[executionFrame](r, "frames", run.TaskID)
		if err != nil {
			return err
		}
		if _, err := get[historyBoundary](r, "context_heads", s.ID); !errors.Is(err, core.ErrNotFound) {
			return fmt.Errorf("archive skip snapshot has a boundary: %w", err)
		}
		arts, err := rows[artifactRow](r, "artifacts")
		if err != nil {
			return err
		}
		if len(arts) != 0 {
			return fmt.Errorf("archive skip snapshot has %d artifacts", len(arts))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if skipped.Summary != nil || !skipped.SummarySkipped || skipped.AutoCompactionCount != 1 ||
		!skipped.CompactionRearmPending || skipped.ContextAnchor != nil || skipped.Compacted ||
		skipped.HistoryLen != len(before.Items) || len(skipped.Messages) != len(before.Items)+1 ||
		string(raw(skipped.Messages[:skipped.HistoryLen])) != string(raw(before.Items)) {
		t.Fatalf("archive skip frame = %+v", skipped)
	}
	cleared, err := read[sessionRow](ctx, e, "sessions", s.ID)
	if err != nil || cleared.ContextAnchor != nil {
		t.Fatalf("archive skip kept a context anchor: %+v %v", cleared.ContextAnchor, err)
	}
	// The install-stage skip left the pending rearm; this next request resolves
	// it against its full context and retries, with the archive write allowed
	// to succeed this time.
	again, err := s.Chat(ctx, strings.Repeat("甲", 400), Key("retry-archive"))
	if err != nil || again.State != "Succeeded" || again.Compaction == nil || again.CompactionInfo == nil || again.CompactionInfo.ArchiveRef == "" {
		t.Fatalf("retry after archive failure did not install a complete archive: %+v err=%v", again, err)
	}
	head, err := e.Context().Summary(ctx, s.ID)
	if err != nil || head.ArchiveRef != again.CompactionInfo.ArchiveRef || head.Summary != "handoff" {
		t.Fatalf("retried summary: %+v %v", head, err)
	}
	if _, err := e.Artifacts().Read(ctx, again.CompactionInfo.ArchiveRef); err != nil {
		t.Fatalf("retried archive is not readable: %v", err)
	}
}

func TestCompactionArchiveChunkedForkRetainsEveryChunk(t *testing.T) {
	ctx := integrationContext(t)
	var messages []core.Message
	for i := range 3 {
		messages = append(messages, core.Message{ID: fmt.Sprintf("c%d", i), Role: "user", Text: strings.Repeat("甲", 400000)})
	}
	archive, err := buildCompactionArchive("chunked-root", messages)
	if err != nil {
		t.Fatal(err)
	}
	e := mustOpen(t, Config{})
	task := taskRow{Task: Task{ID: "origin"}, SessionID: "origin"}
	if err := e.update(ctx, func(tx Transaction) error { return archive.write(tx, task) }); err != nil {
		t.Fatal(err)
	}
	if err := e.store.View(ctx, func(r Reader) error { return validateArtifact(r, archive.Primary.Ref, "", "branch") }); !errors.Is(err, core.ErrDenied) {
		t.Fatalf("chunked archive was visible before fork retention: %v", err)
	}
	if err := e.update(ctx, func(tx Transaction) error { return retainArchive(tx, "branch", archive.Primary.Ref) }); err != nil {
		t.Fatal(err)
	}
	if err := e.store.View(ctx, func(r Reader) error {
		for _, part := range archive.Artifacts {
			if err := validateArtifact(r, part.Artifact.Ref, "", "branch"); err != nil {
				return fmt.Errorf("chunk %s not retained: %w", part.Artifact.ID, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
