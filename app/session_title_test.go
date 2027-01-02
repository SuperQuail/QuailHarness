package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/superquail/quailharness/core"
)

func titleSend(runID, text string, before int64) TitleRequest {
	return TitleRequest{RunID: runID, WorkspaceID: "workspace", BeforeVersion: before, Text: text}
}

func titleModel(model core.ModelFunc) func() TitleConfig {
	return func() TitleConfig {
		return TitleConfig{
			ToolModelID: "title@route", Version: 7,
			Models:  ModelMap{"title@route": model},
			Current: func(version int64) bool { return version == 7 },
		}
	}
}

func TestAutoTitleLocalInput(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	for _, tc := range []struct{ text, want string }{
		{"  修复\t  " + strings.Repeat("🐦", 60) + "\nprivate", "修复 " + strings.Repeat("🐦", 45)},
		{"a\x00\u202eb\u2028private", "a b"},
		{" \t\nprivate", ""},
	} {
		s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
		r, err := s.Chat(ctx, tc.text)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AutoTitle(ctx, titleSend(r.RunID, tc.text, 1)); err != nil {
			t.Fatal(err)
		}
		got, err := e.Sessions().Get(ctx, s.ID)
		if err != nil || got.Title != tc.want || got.Version != 2 || s.Title != tc.want {
			t.Errorf("want %q at version 2, got %+v (%v)", tc.want, got, err)
		}
	}
}

func TestAutoTitlePersistsWithoutAdvancingControlVersion(t *testing.T) {
	ctx := integrationContext(t)
	cfg := Config{DataDir: t.TempDir(), ModelID: "mock/demo"}
	e := mustOpen(t, cfg)
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	if _, err := s.SetApprovalModel(ctx, cfg.ModelID, Expect(s.Version)); err != nil {
		t.Fatal(err)
	}
	before := s.Version
	r, err := s.Send(ctx, "本地标题")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AutoTitle(ctx, titleSend(r.ID, "本地标题", before)); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Runs().Wait(ctx, r.ID); err != nil || res.State != "Succeeded" {
		t.Fatal(res, err)
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := mustOpen(t, cfg)
	page, err := reopened.Sessions().List(ctx, s.Scope, Page{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Title != "本地标题" || page.Items[0].Version != 3 {
		t.Fatal(page, err)
	}
	next, err := reopened.Sessions().Get(ctx, s.ID)
	if err != nil || next.ApprovalModelID != cfg.ModelID {
		t.Fatal(next, err)
	}
	if _, err := next.Chat(ctx, "second", Expect(3)); err != nil {
		t.Fatal(err)
	}
}

func TestAutoTitleAdmission(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	first, err := s.Chat(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	other := mustCreate(t, e, SessionConfig{Scope: s.Scope})
	if _, err := other.Chat(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	if err := other.AutoTitle(ctx, titleSend(first.RunID, "wrong session", 1)); err != nil {
		t.Fatal(err)
	}
	wrong := titleSend(first.RunID, "wrong scope", 1)
	wrong.WorkspaceID = "unrelated"
	if err := s.AutoTitle(ctx, wrong); err != nil {
		t.Fatal(err)
	}
	s.Scope = "unrelated"
	if err := s.AutoTitle(ctx, wrong); err != nil {
		t.Fatal(err)
	}
	s.Scope = other.Scope
	second, err := s.Chat(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AutoTitle(ctx, titleSend(second.RunID, "too late", 2)); err != nil {
		t.Fatal(err)
	}
	r, err := e.StartBotSession(ctx, BotSession{ItemID: "bot", SourceKey: "source", WorkspaceID: "workspace", Scope: "project", Mode: core.ReadOnly, Text: "job"})
	if err != nil {
		t.Fatal(err)
	}
	bot, err := e.Sessions().Get(ctx, r.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	botTitle := titleSend(r.ID, "bot", 1)
	botTitle.WorkspaceID = bot.Scope
	if err := bot.AutoTitle(ctx, botTitle); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{s.ID, other.ID, bot.ID} {
		got, err := e.Sessions().Get(ctx, id)
		if err != nil || got.Title != "" {
			t.Fatal(got, err)
		}
	}
}

func TestAutoTitleReplayDoesNotBackfill(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	first, err := s.Chat(ctx, "original", Key("first"))
	if err != nil {
		t.Fatal(err)
	}
	before := s.Version
	r, err := s.Send(ctx, "original", Key("first"))
	if err != nil || r.ID != first.RunID {
		t.Fatal(r, err)
	}
	in := titleSend(r.ID, "original", before)
	in.Config = func() TitleConfig {
		t.Error("replay read model configuration")
		return TitleConfig{}
	}
	if err := s.AutoTitle(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || got.Title != "" || got.Version != before {
		t.Fatal(got, err)
	}
}

func TestAutoTitleModelRequestAndFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		e := mustOpen(t, Config{ModelID: "mock/demo"})
		for _, tc := range []struct {
			name  string
			reply core.Reply
			want  string
		}{
			{"ok", core.Reply{Text: "  运行检查  "}, "运行检查"},
			{"non-text", core.Reply{Text: "hidden", Parts: []core.Part{{Kind: "image"}}}, ""},
			{"truncated", core.Reply{Text: "partial", StopReason: "length"}, ""},
			{"multiline", core.Reply{Text: "one\ntwo"}, ""},
			{"label", core.Reply{Text: "标题：不接受"}, ""},
			{"tool", core.Reply{Calls: []core.ProposedCall{{CallID: "unknown"}}}, ""},
		} {
			s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
			text := "  测试\t  " + strings.Repeat("界", 180) + "\r\nprivate"
			r, err := s.Chat(ctx, text)
			if err != nil {
				t.Fatal(err)
			}
			var requests []core.Request
			in := titleSend(r.RunID, text, 1)
			in.Config = titleModel(func(_ context.Context, req core.Request) (core.Reply, error) {
				requests = append(requests, req)
				return tc.reply, nil
			})
			if err := s.AutoTitle(ctx, in); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if len(requests) != 1 {
				t.Fatalf("%s: got %d title requests", tc.name, len(requests))
			}
			req := requests[0]
			if len(req.Tools) != 0 || len(req.Messages) != 1 || req.Messages[0].Role != "user" ||
				req.Messages[0].Text != "测试 "+strings.Repeat("界", 157) || len(req.Messages[0].Parts) != 0 ||
				len(req.Instructions) != 1 || !strings.Contains(req.Instructions[0].Content, "same language") {
				t.Fatalf("%s: unexpected request %+v", tc.name, req)
			}
			want := tc.want
			if want == "" {
				want = "测试 " + strings.Repeat("界", 45)
			}
			got, err := e.Sessions().Get(ctx, s.ID)
			if err != nil || got.Title != want || got.Version != 2 {
				t.Fatalf("%s: want %q, got %+v (%v)", tc.name, want, got, err)
			}
		}
	})
}

func TestAutoTitleConfigGuards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		mainCalls := 0
		e := mustOpen(t, Config{Model: core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
			mainCalls++
			return core.Reply{Text: "main"}, nil
		})})
		for i, phase := range []string{"no selection", "no resolver", "no guard", "snapshot panic", "stale", "resolving", "unavailable", "generating"} {
			s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
			r, err := s.Chat(ctx, "local")
			if err != nil {
				t.Fatal(err)
			}
			current := phase != "stale"
			resolved, generated := 0, 0
			cfg := TitleConfig{ToolModelID: "title@v1", Version: 1,
				Current: func(v int64) bool { return v == 1 && current },
				Models: ModelResolverFunc(func(_ context.Context, id string) (core.LanguageModel, error) {
					resolved++
					if id != "title@v1" {
						t.Errorf("unexpected model %q", id)
					}
					if phase == "unavailable" {
						return nil, core.ErrDenied
					}
					if phase == "resolving" {
						current = false
					}
					return core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
						generated++
						current = false
						return core.Reply{Text: "stale"}, nil
					}), nil
				}),
			}
			wantResolve, wantGenerate := 0, 0
			switch phase {
			case "no selection":
				cfg.ToolModelID = ""
			case "no resolver":
				cfg.Models = nil
			case "no guard":
				cfg.Current = nil
			case "resolving", "unavailable":
				wantResolve = 1
			case "generating":
				wantResolve, wantGenerate = 1, 1
			}
			in := titleSend(r.RunID, "local", 1)
			in.Config = func() TitleConfig {
				if phase == "snapshot panic" {
					panic("snapshot unavailable")
				}
				return cfg
			}
			if err := s.AutoTitle(ctx, in); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			got, err := e.Sessions().Get(ctx, s.ID)
			if err != nil || got.Title != "local" || resolved != wantResolve || generated != wantGenerate || mainCalls != i+1 {
				t.Fatalf("%s: resolves %d, title calls %d, main calls %d, session %+v, err %v", phase, resolved, generated, mainCalls, got, err)
			}
		}
	})
}

func TestAutoTitleConcurrentHandles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		e := mustOpen(t, Config{ModelID: "mock/demo"})
		s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
		r, err := s.Chat(ctx, "first")
		if err != nil {
			t.Fatal(err)
		}
		other, err := e.Sessions().Get(ctx, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		calls := make(chan struct{}, 2)
		for _, handle := range []*Session{s, other} {
			go func() {
				in := titleSend(r.RunID, "first", 1)
				in.Config = titleModel(func(context.Context, core.Request) (core.Reply, error) {
					calls <- struct{}{}
					return core.Reply{Text: "refined"}, nil
				})
				if err := handle.AutoTitle(ctx, in); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		got, err := e.Sessions().Get(ctx, s.ID)
		if err != nil || len(calls) != 1 || got.Title != "refined" || got.Version != 2 {
			t.Fatal(len(calls), got, err)
		}
	})
}

func TestManualTitleBeforeFirstSend(t *testing.T) {
	ctx := integrationContext(t)
	e := mustOpen(t, Config{DataDir: t.TempDir(), ModelID: "mock/demo"})
	s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
	for _, invalid := range []string{" \t", "a\nb", "a\u202eb", strings.Repeat("a", 513)} {
		if _, err := s.Rename(ctx, invalid, Expect(1)); !errors.Is(err, core.ErrInvalid) {
			t.Fatal("invalid title", err)
		}
	}
	if _, err := s.Rename(ctx, "manual"); !errors.Is(err, core.ErrVersionRequired) {
		t.Fatal(err)
	}
	if _, err := s.Rename(ctx, " 手动命名 🐦 ", Expect(1)); err != nil || s.Version != 2 {
		t.Fatal(s.Version, err)
	}
	if _, err := s.Rename(ctx, "stale", Expect(1)); !errors.Is(err, core.ErrConflict) {
		t.Fatal(err)
	}
	r, err := s.Chat(ctx, "first", Expect(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AutoTitle(ctx, titleSend(r.RunID, "first", 2)); err != nil {
		t.Fatal(err)
	}
	got, err := e.Sessions().Get(ctx, s.ID)
	if err != nil || got.Title != "手动命名 🐦" || got.Version != 3 {
		t.Fatal(got, err)
	}
}

func TestAutoTitleLateResult(t *testing.T) {
	for _, action := range []string{"rename", "keep fallback", "recreate", "next send", "timeout", "close"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				e := mustOpen(t, Config{ModelID: "mock/demo"})
				s := mustCreate(t, e, SessionConfig{Scope: "workspace"})
				r, err := s.Chat(ctx, "local")
				if err != nil {
					t.Fatal(err)
				}
				started := make(chan context.Context, 1)
				release := make(chan struct{})
				in := titleSend(r.RunID, "local", 1)
				in.Config = titleModel(func(ctx context.Context, _ core.Request) (core.Reply, error) {
					started <- ctx
					<-release
					return core.Reply{Text: "late"}, nil
				})
				if err = s.AutoTitle(ctx, in); err != nil {
					t.Fatal(err)
				}
				worker := <-started
				want := "local"
				switch action {
				case "rename", "keep fallback":
					if action == "rename" {
						want = "manual"
					}
					_, err = s.Rename(ctx, want, Expect(s.Version))
				case "recreate":
					if _, err := e.Sessions().Delete(ctx, s.ID, Expect(s.Version)); err != nil {
						t.Fatal(err)
					}
					// Keep the ID, scope, fallback and version identical. Only the
					// incarnation distinguishes this session from the original.
					replacement := mustCreate(t, e, SessionConfig{ID: s.ID, Scope: s.Scope, Title: want})
					if _, err := replacement.Chat(ctx, "new"); err != nil || replacement.Version != s.Version {
						t.Fatal(replacement, err)
					}
				case "next send":
					_, err = s.Chat(ctx, "second")
				case "timeout":
					<-worker.Done()
					if worker.Err() != context.DeadlineExceeded {
						t.Fatal(worker.Err())
					}
				case "close":
					err = e.Close()
					<-worker.Done()
					if worker.Err() != context.Canceled {
						t.Fatal(worker.Err())
					}
				}
				close(release)
				synctest.Wait()
				if err != nil {
					t.Fatal(err)
				}
				got, err := e.Sessions().Get(ctx, s.ID)
				if err != nil || got.Title != want {
					t.Fatal(got, err)
				}
			})
		})
	}
}
