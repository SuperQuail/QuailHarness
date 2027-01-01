package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

type plainRemote struct {
	*local.Runner
	id, resolved, backing string
	statusCalls           atomic.Int32
}

func (r *plainRemote) Root() string                    { return "/srv/plain" }
func (r *plainRemote) Identity() string                { return r.id }
func (r *plainRemote) RepositoryID() string            { return "" }
func (r *plainRemote) Reconnect(context.Context) error { return nil }
func (r *plainRemote) ValidateWorkspace(_ context.Context, ref core.WorkspaceRef) error {
	if ref != (core.WorkspaceRef{}) || strings.TrimSpace(r.id) == "" {
		return core.ErrDenied
	}
	return nil
}
func (r *plainRemote) WorkspaceRoot(context.Context, core.WorkspaceRef) (string, error) {
	return r.resolved, nil
}
func (r *plainRemote) GitStatus(context.Context, core.WorkspaceRef) (local.GitStatus, error) {
	r.statusCalls.Add(1)
	return local.GitStatus{}, core.ErrUnsupported
}
func (r *plainRemote) Run(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	if tc.Root != r.Root() || tc.Workspace != (core.WorkspaceRef{}) || tc.Call.Tool.Name != "read_file" {
		return nil, core.ErrDenied
	}
	tc.Root = r.backing
	return r.Runner.Run(ctx, tc)
}

func TestRemotePlainDirectory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	backing := t.TempDir()
	check(t, os.WriteFile(filepath.Join(backing, "note"), []byte("remote-content"), 0600))
	localRunner, err := local.New(local.Config{Root: backing, StateDir: t.TempDir()})
	check(t, err)
	r := &plainRemote{Runner: localRunner, backing: backing, id: "dev-account-dir", resolved: "/srv/other"}
	started := make(chan struct{}, 1)
	model := core.ModelFunc(func(ctx context.Context, _ core.Request) (core.Reply, error) {
		select {
		case started <- struct{}{}:
		case <-ctx.Done():
		}
		<-ctx.Done()
		return core.Reply{}, ctx.Err()
	})
	m := manager(t, Config{DataDir: t.TempDir(), Engine: app.Config{Model: model, GitTools: true}, Remote: func(context.Context, Workspace) (Remote, error) { return r, nil }})
	w := register(t, m, OpenInput{Host: "dev", Root: r.Root()})
	if e, err := m.Engine(ctx, w.ID); e != nil || !errors.Is(err, core.ErrConflict) {
		t.Fatalf("wrong resolved root: %v", err)
	}
	r.resolved = r.Root()
	e := engine(t, m, w)
	s, err := e.Sessions().Create(ctx, app.SessionConfig{ID: "plain"})
	check(t, err)
	run, err := s.Send(ctx, "read note")
	check(t, err)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	def, _ := core.BuiltinTool("read_file")
	result, err := e.Tools().Call(ctx, run.TaskID, core.ToolCall{Tool: def.Ref, Args: json.RawMessage(`{"path":"note"}`)})
	check(t, err)
	if result.State != "Succeeded" || !strings.Contains(string(result.Data), "remote-content") || r.statusCalls.Load() != 0 {
		t.Fatalf("read=%+v data=%s GitStatus=%d", result, result.Data, r.statusCalls.Load())
	}
}

func TestRemotePlainIdentity(t *testing.T) {
	ctx := t.Context()
	id := ""
	var client *fakeRemote
	m := manager(t, Config{DataDir: t.TempDir(), Remote: func(context.Context, Workspace) (Remote, error) {
		client = &fakeRemote{root: "/srv/plain", id: id}
		return client, nil
	}})
	in := OpenInput{Host: "dev", Root: "/srv/plain"}
	for _, id = range []string{"", "  "} {
		if _, err := m.OpenWorkspace(ctx, in); !errors.Is(err, core.ErrDenied) || !client.closed {
			t.Fatalf("accepted blank identity %q: %v", id, err)
		}
	}
	id = "original"
	w := register(t, m, in)
	for _, id = range []string{"different", ""} {
		client.id = id
		if e, err := m.Engine(ctx, w.ID); e != nil || !errors.Is(err, core.ErrConflict) || !client.closed {
			t.Fatalf("identity %q: %v", id, err)
		}
	}
}
