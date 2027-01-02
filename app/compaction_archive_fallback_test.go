package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/superquail/quailharness/core"
)

// compactionBucketFailureStore injects a write failure for exactly one bucket,
// leaving every other transaction write untouched.
type compactionBucketFailureStore struct {
	Store
	fail   atomic.Bool
	bucket string
}

type compactionBucketFailureTx struct {
	Transaction
	fail   bool
	bucket string
}

func (t compactionBucketFailureTx) Put(bucket, key string, data []byte) error {
	if t.fail && bucket == t.bucket {
		return fmt.Errorf("injected %s write failure", bucket)
	}
	return t.Transaction.Put(bucket, key, data)
}

func (s *compactionBucketFailureStore) Update(ctx context.Context, fn func(Transaction) error) error {
	return s.Store.Update(ctx, func(tx Transaction) error {
		return fn(compactionBucketFailureTx{Transaction: tx, fail: s.fail.Load(), bucket: s.bucket})
	})
}

func requireNoArchiveRows(t *testing.T, ctx context.Context, e *Engine) {
	t.Helper()
	arts, err := list[artifactRow](ctx, e, "artifacts")
	if err != nil || len(arts) != 0 {
		t.Fatalf("archive rows present: %v %v", arts, err)
	}
	if err := e.store.View(ctx, func(r Reader) error {
		data, err := r.List("artifact_data")
		if err != nil {
			return err
		}
		if len(data) != 0 {
			return fmt.Errorf("artifact data rows present: %d", len(data))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestManualCompactionArchiveFailureStaysStrict(t *testing.T) {
	for _, cause := range []string{"write", "build"} {
		t.Run(cause, func(t *testing.T) {
			ctx := integrationContext(t)
			var summaries atomic.Int32
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				if isSummary(req) {
					summaries.Add(1)
					return core.Reply{Text: "handoff"}, nil
				}
				return core.Reply{Text: "answer"}, nil
			})
			store := &archiveFailureStore{restartStore: newRestartStore()}
			e := mustOpen(t, Config{Store: store, Model: model, ContextWindow: 2048})
			s := mustCreate(t, e, SessionConfig{})
			if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
				t.Fatal(first, err)
			}
			before, err := s.Messages(ctx, Page{})
			if err != nil || len(before.Items) != 2 {
				t.Fatal(before, err)
			}
			injected := "injected archive artifact write failure"
			restore := func() {}
			if cause == "build" {
				previous := buildSummaryArchive
				buildSummaryArchive = func(string, []core.Message) (compactionArchive, error) {
					return compactionArchive{}, errors.New("injected archive build failure")
				}
				restore = func() { buildSummaryArchive = previous }
				injected = "injected archive build failure"
			} else {
				store.fail.Store(true)
			}
			t.Cleanup(restore)
			if _, err := e.Context().Compact(ctx, s.ID, Expect(s.Version), Key("manual-archive-failure")); err == nil || !strings.Contains(err.Error(), injected) {
				t.Fatalf("manual compaction must return the %s error, got %v", cause, err)
			}
			store.fail.Store(false)
			restore()
			run, err := e.Runs().ByKey(ctx, "manual-archive-failure")
			if err != nil || run.State != "Failed" {
				t.Fatalf("manual archive failure run: %+v %v", run, err)
			}
			result, err := e.Runs().Result(ctx, run.ID)
			if err != nil || result.State != "Failed" || result.Compaction != nil || result.CompactionInfo != nil {
				t.Fatalf("manual archive failure result: %+v %v", result, err)
			}
			if !strings.Contains(result.Reason, injected) {
				t.Fatalf("manual archive failure reason = %q, want %q", result.Reason, injected)
			}
			if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
				t.Fatalf("failed manual archive left a boundary: %v", err)
			}
			requireNoArchiveRows(t, ctx, e)
			after, err := s.Messages(ctx, Page{})
			if err != nil || string(raw(after.Items)) != string(raw(before.Items)) {
				t.Fatalf("failed manual archive changed the transcript: %+v %v", after, err)
			}
			events := compactionTrace(t, ctx, e, run.ID)
			kinds := compactionEventKinds(events)
			if slices.Contains(kinds, "context.compacted") || slices.Contains(kinds, "context.compaction.skipped") {
				t.Fatalf("manual archive failure took the automatic success/skip path: %v", kinds)
			}
			if summaries.Load() < 1 {
				t.Fatal("manual archive failure never exercised the summary path")
			}
			// Once the injected failure ends, a manual retry installs strictly.
			current, err := e.Sessions().Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Context().Compact(ctx, s.ID, Expect(current.Version), Key("manual-archive-retry")); err != nil {
				t.Fatalf("manual retry after archive failure: %v", err)
			}
			head, err := e.Context().Summary(ctx, s.ID)
			if err != nil || head.ArchiveRef == "" || head.Summary != "handoff" {
				t.Fatalf("manual retried summary: %+v %v", head, err)
			}
			if _, err := e.Artifacts().Read(ctx, head.ArchiveRef); err != nil {
				t.Fatalf("manual retried archive is not readable: %v", err)
			}
		})
	}
}

func TestAutoCompactionArchiveBuildFailureSkips(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1700)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			return core.Reply{Text: "handoff"}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})
	e := mustOpen(t, Config{Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	before, err := s.Messages(ctx, Page{})
	if err != nil || len(before.Items) != 2 {
		t.Fatal(before, err)
	}
	previous := buildSummaryArchive
	buildSummaryArchive = func(string, []core.Message) (compactionArchive, error) {
		return compactionArchive{}, errors.New("injected archive build failure")
	}
	result, err := s.Chat(ctx, "next")
	buildSummaryArchive = previous
	if err != nil || result.State != "Succeeded" || result.Text != "continued" || result.Compaction != nil || result.CompactionInfo != nil {
		t.Fatalf("archive build failure must skip the install and continue: %+v err=%v", result, err)
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("failed archive build left a dangling boundary: %v", err)
	}
	requireNoArchiveRows(t, ctx, e)
	after, err := s.Messages(ctx, Page{})
	if err != nil || len(after.Items) != len(before.Items)+2 {
		t.Fatalf("archive build failure did not continue the original request: %+v %v", after, err)
	}
	if string(raw(after.Items[:len(before.Items)])) != string(raw(before.Items)) {
		t.Fatalf("archive build failure changed the original transcript: %+v", after)
	}
	events := compactionTrace(t, ctx, e, result.RunID)
	if got := compactionEventKinds(events); !slices.Equal(got, []string{"context.compaction.started", "context.compaction.failed"}) {
		t.Fatalf("compaction events = %v", got)
	}
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.failed").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "install", Reason: "archive"}) {
		t.Fatalf("failed: %+v %v", stopped, err)
	}
	if strings.Contains(string(raw(events)), "injected archive build failure") {
		t.Fatal("archive build failure event leaked the error text")
	}
	again, err := s.Chat(ctx, strings.Repeat("甲", 400), Key("retry-archive-build"))
	if err != nil || again.State != "Succeeded" || again.Compaction == nil || again.CompactionInfo == nil || again.CompactionInfo.ArchiveRef == "" {
		t.Fatalf("retry after archive build failure did not install: %+v err=%v", again, err)
	}
	head, err := e.Context().Summary(ctx, s.ID)
	if err != nil || head.ArchiveRef != again.CompactionInfo.ArchiveRef {
		t.Fatalf("retried summary: %+v %v", head, err)
	}
}

func TestAutoCompactionArchiveDataFailureSkips(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1700)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			return core.Reply{Text: "handoff"}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})
	store := &compactionBucketFailureStore{Store: NewMemoryStore(), bucket: "artifact_data"}
	e := mustOpen(t, Config{Store: store, Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	store.fail.Store(true)
	result, err := s.Chat(ctx, "next")
	store.fail.Store(false)
	if err != nil || result.State != "Succeeded" || result.Text != "continued" || result.Compaction != nil || result.CompactionInfo != nil {
		t.Fatalf("archive data write failure must skip the install and continue: %+v err=%v", result, err)
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("failed archive data write left a boundary: %v", err)
	}
	requireNoArchiveRows(t, ctx, e)
	events := compactionTrace(t, ctx, e, result.RunID)
	var stopped CompactionStopped
	if err := decode(compactionEvent(t, events, "context.compaction.failed").Data, &stopped); err != nil || stopped != (CompactionStopped{Trigger: "auto", Stage: "install", Reason: "archive"}) {
		t.Fatalf("failed: %+v %v", stopped, err)
	}
}

func TestAutoCompactionArchiveFailureDoesNotSwallowOtherStoreErrors(t *testing.T) {
	ctx := integrationContext(t)
	old := strings.Repeat("旧", 1700)
	model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
		if isSummary(req) {
			return core.Reply{Text: "handoff"}, nil
		}
		if len(req.Messages) == 1 {
			return core.Reply{Text: old}, nil
		}
		return core.Reply{Text: "continued"}, nil
	})
	store := &compactionBucketFailureStore{Store: NewMemoryStore(), bucket: "context_heads"}
	e := mustOpen(t, Config{Store: store, Model: model, ContextWindow: 2048})
	s := mustCreate(t, e, SessionConfig{})
	if first, err := s.Chat(ctx, "original"); err != nil || first.State != "Succeeded" {
		t.Fatal(first, err)
	}
	before, err := s.Messages(ctx, Page{})
	if err != nil || len(before.Items) != 2 {
		t.Fatal(before, err)
	}
	store.fail.Store(true)
	result, err := s.Chat(ctx, "next")
	store.fail.Store(false)
	if err != nil || result.State != "Failed" || result.Compaction != nil || result.CompactionInfo != nil {
		t.Fatalf("a non-archive store failure must still fail the run: %+v err=%v", result, err)
	}
	if !strings.Contains(result.Reason, "injected context_heads write failure") {
		t.Fatalf("store failure was not reported: %q", result.Reason)
	}
	if _, err := e.Context().Summary(ctx, s.ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("failed boundary write left a boundary: %v", err)
	}
	requireNoArchiveRows(t, ctx, e)
	after, err := s.Messages(ctx, Page{})
	if err != nil || string(raw(after.Items)) != string(raw(before.Items)) {
		t.Fatalf("failed boundary write changed the transcript: %+v %v", after, err)
	}
	events := compactionTrace(t, ctx, e, result.RunID)
	for _, kind := range compactionEventKinds(events) {
		if kind == "context.compaction.failed" || kind == "context.compaction.skipped" || kind == "context.compacted" {
			t.Fatalf("a non-archive store failure was converted into a compaction skip: %v", compactionEventKinds(events))
		}
	}
	// The failed install did not increment the automatic count or leave a skip
	// marker, so the next request retries and installs normally.
	again, err := s.Chat(ctx, "after unrelated store failure", Key("retry-store-failure"))
	if err != nil || again.State != "Succeeded" || again.Compaction == nil || again.CompactionInfo == nil || again.CompactionInfo.ArchiveRef == "" {
		t.Fatalf("retry after unrelated store failure did not install: %+v err=%v", again, err)
	}
}
