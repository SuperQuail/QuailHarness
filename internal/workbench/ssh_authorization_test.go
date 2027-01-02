package workbench

import (
	"context"
	"errors"
	"strings"
	"testing"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestSSHDirectoryGrantRequired(t *testing.T) {
	ctx := t.Context()
	dials := 0
	m, err := catalog.Open(ctx, catalog.Config{DataDir: t.TempDir(), Remote: func(context.Context, catalog.Workspace) (catalog.Remote, error) {
		dials++
		return nil, errors.New("not authorized")
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := &host{manager: m, ssh: true, mode: core.ReadOnly}
	for _, q := range []request{{Op: "open", Host: "dev", Root: "/srv"}, {Op: "open", Host: "dev", Root: "/srv", Permission: "write", Decision: "confirm"}, {Op: "open", Host: "dev", Root: "/srv", Permission: "read"}, {Op: "open", Host: "dev", Root: "/srv", Permission: "read", Decision: "confirm", URL: "https://invalid.example"}} {
		if _, err := h.call(ctx, q, nil); err == nil || dials != 0 {
			t.Errorf("ungranted dial %d: %v", dials, err)
		}
	}
}
func TestSSHGrantIndependentOfSettings(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := catalog.Open(ctx, catalog.Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := &host{manager: m, settings: store, window: func(string, string) error { return nil }}
	view, err := h.bootstrap(ctx)
	if err != nil || view["sshConfigurable"] != true || view["sshEnabled"] != false {
		t.Errorf("normal desktop cannot enable: %v %v", view, err)
	}
	if _, err = h.call(ctx, request{Op: "sshEnable", Decision: "confirm"}, nil); err != nil {
		t.Fatal(err)
	}
	if store.Snapshot().Version != 0 {
		t.Fatal("SSH touched unrelated model settings")
	}
}
func TestSSHHostAliasLimit(t *testing.T) {
	hosts := sshAliases("Host " + strings.Repeat("a", 253) + " " + strings.Repeat("b", 252) + "\n")
	if len(hosts) != 1 || len(hosts[0]) != 252 {
		t.Fatal("inconsistent alias size", len(hosts))
	}
}
func TestSSHInactiveNoBotDispatch(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dials := 0
	cfg := catalog.Config{DataDir: dir, Remote: func(_ context.Context, w catalog.Workspace) (catalog.Remote, error) {
		dials++
		return policyRemote{root: w.Root}, nil
	}}
	m, err := catalog.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	w, err := m.OpenWorkspace(ctx, catalog.OpenInput{Host: "dev", Root: "/srv"})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = catalog.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	h := &host{manager: m, ssh: true, mode: core.FullAccess}
	h.online.Store(w.ID, "stale")
	if _, err = h.available(ctx, w.ID); err == nil {
		t.Error("stale cache accepted")
	}
	ts, err := h.targets(ctx)
	if err != nil || len(ts) != 1 || dials != 1 {
		t.Fatal(err, dials)
	}
	for _, a := range ts[0].Actions {
		if a == "dispatch" || a == "append" {
			t.Error("offline action", a)
		}
	}
	out, err := h.bootstrap(ctx)
	if err != nil || out["workspaces"].([]object)[0]["sshState"] != "unconnected" {
		t.Error("missing state", err)
	}
}
