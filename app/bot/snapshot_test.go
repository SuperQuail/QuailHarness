package bot

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

type countingView struct {
	app.Store
	reads int
}

func (s *countingView) View(ctx context.Context, f func(app.Reader) error) error {
	s.reads++
	return s.Store.View(ctx, f)
}

func TestSnapshotNotificationAfterCommit(t *testing.T) {
	ctx := t.Context()
	var svc *Service
	var notifications [][2]string
	svc = openTest(t, Config{DataDir: t.TempDir(),
		Targets: func(context.Context) ([]Target, error) { return nil, nil },
		Engine:  func(context.Context, string) (*app.Engine, error) { return nil, core.ErrDenied },
		OnChange: func(w, s string) {
			notifications = append(notifications, [2]string{w, s})
			current, err := svc.load(ctx)
			if err != nil || len(current.Turns) != len(notifications) {
				t.Fatal("change observed before commit", err)
			}
		}})
	item := Item{WorkspaceID: "workspace", SessionID: "session"}
	h := thread{Turns: []Turn{{Request: Request{Key: "initial"}, Reply: Reply{Text: "done"}}}}
	if err := svc.saveItem(ctx, &h, item); err != nil {
		t.Fatal(err)
	}
	h.Turns = append(h.Turns, Turn{Request: Request{Key: "next"}, Reply: Reply{Text: "answer"}})
	if err := svc.save(ctx, &h); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := svc.saveItem(cancelled, &h, item); err == nil {
		t.Fatal("cancelled write succeeded")
	}
	if len(notifications) != 2 || notifications[0] != [2]string{"workspace", "session"} || notifications[1] != [2]string{} {
		t.Fatal(notifications)
	}
}

func TestSnapshotSingleReadPagingAndReceipt(t *testing.T) {
	ctx := t.Context()
	calls := 0
	target := Target{ID: "ws", ProjectID: "project", Generation: "1", Grant: "read"}
	s := openTest(t, Config{DataDir: t.TempDir(), Targets: func(context.Context) ([]Target, error) {
		calls++
		return []Target{target}, nil
	}, Engine: func(context.Context, string) (*app.Engine, error) {
		t.Fatal("display read opened a workspace")
		return nil, core.ErrDenied
	}})
	it := Item{ID: "job", Number: 1, WorkspaceID: target.ID, ProjectID: target.ProjectID, Generation: target.Generation, Grant: target.Grant, RunID: "run", SessionID: "session", TaskID: "task", Title: "private title"}
	if err := s.write(ctx, func(h *thread) error {
		h.Entries = []entry{{Item: it, Target: target}}
		for i := range 53 {
			h.Turns = append(h.Turns, Turn{Request: Request{Key: strconv.Itoa(i)}, Reply: Reply{Text: "done", Items: []Item{it}}})
		}
		h.Active = &draftTurn{Request: Request{Key: "active", Text: "input"}, Owner: s.owner.ID, Version: 2}
		s.current = &interactiveTurn{preview: h.Active.snapshot()}
		return s.save(ctx, h)
	}); err != nil {
		t.Fatal(err)
	}
	views := &countingView{Store: s.db}
	s.db = views
	defer func() { s.db = views.Store }()
	page, err := s.Snapshot(ctx, app.Page{}, "0")
	if err != nil || views.reads != 1 || calls != 1 || len(page.Turns) != 50 || !page.Completed || page.Next == "" ||
		page.Turns[0].Request.Key != "3" || page.Turns[49].Request.Key != "52" || page.Active == nil || page.Active.State != "Running" || page.Items[0].Title != it.Title {
		t.Fatalf("invalid first page, views=%d targets=%d turns=%d err=%v", views.reads, calls, len(page.Turns), err)
	}
	if err := s.write(ctx, func(h *thread) error {
		h.Turns = append(h.Turns, Turn{Request: Request{Key: "new"}, Reply: Reply{Text: "done"}})
		return s.save(ctx, h)
	}); err != nil {
		t.Fatal(err)
	}
	target.Generation = "2"
	older, err := s.Snapshot(ctx, app.Page{After: page.Next}, "active")
	if err != nil || len(older.Turns) != 3 || older.Next != "" || older.Turns[2].Request.Key != "2" || older.Completed || older.Active == nil ||
		older.Items[0].State != "Restricted" || older.Items[0].SessionID != "" || older.Turns[0].Reply.Items[0].Title != "" {
		t.Fatalf("page slipped, active prompt confirmed or revoked item exposed: %+v %v", older, err)
	}
	for _, page := range []app.Page{{After: "!"}, {After: "MA"}, {Limit: -1}, {Limit: 201}} {
		if _, err := s.Snapshot(ctx, page, ""); !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("accepted invalid page %+v: %v", page, err)
		}
	}
}
