package workbench

import (
	"errors"
	"slices"
	"testing"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
)

func TestDesktopAccessCeiling(t *testing.T) {
	window := func(string, string) error { return nil }
	for _, tc := range []struct {
		options Options
		want    core.AccessMode
	}{
		{Options{}, core.ReadOnly},
		{Options{Window: window}, core.ReadOnly},
		{Options{DesktopPermissions: true}, core.ReadOnly},
		{Options{DesktopPermissions: true, Window: window}, core.FullAccess},
		{Options{DesktopPermissions: true, Window: window, Write: true}, core.WorkspaceWrite},
		{Options{DesktopPermissions: true, Window: window, AutoApprove: true}, core.AutoApprove},
		{Options{Write: true}, core.WorkspaceWrite},
		{Options{AutoApprove: true}, core.AutoApprove},
		{Options{FullAccess: true}, core.FullAccess},
	} {
		if got := tc.options.accessCeiling(); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.options, got, tc.want)
		}
	}
}

func TestDesktopPickerChangesDefaultsWithoutChangingExistingSessions(t *testing.T) {
	ctx := t.Context()
	h := policyHost(t)
	h.mode = (Options{DesktopPermissions: true, Window: func(string, string) error { return nil }}).accessCeiling()
	w, e := policyManager(t, h, h.engineConfig())
	create := func(want core.AccessMode) *app.Session {
		t.Helper()
		s, err := e.Sessions().Create(ctx, app.SessionConfig{Scope: w.ID})
		if err != nil || s.AccessMode != want {
			t.Fatalf("expected %s, got %v, %v", want, s, err)
		}
		return s
	}
	initial := create(core.WorkspaceWrite)
	for _, permission := range []string{settings.PermissionReadOnly, settings.PermissionReadWrite, settings.PermissionAuto, settings.PermissionFull} {
		snap := h.store().Snapshot()
		q := request{Op: "settingsSave", Version: snap.Version, Document: snap.Document}
		q.Document.Preferences.Permission = permission
		q.Document.Catalog.ApprovalModel = "audit"
		if permission == settings.PermissionAuto || permission == settings.PermissionFull {
			if _, err := h.call(ctx, q, nil); !errors.Is(err, core.ErrDenied) {
				t.Fatalf("%s without confirmation: %v", permission, err)
			}
			q.Decision = "confirm"
		}
		reply, err := h.call(ctx, q, nil)
		if err != nil || reply["maxPermission"] != settings.PermissionFull {
			t.Fatal(permission, reply, err)
		}
		create(limited(core.FullAccess, permission))
		cfg, err := h.sessionDefaults(ctx, w.ID)
		if err != nil || slices.Contains(cfg.Toolset.Names(), "write_file") != (permission != settings.PermissionReadOnly) {
			t.Fatal(permission, cfg, err)
		}
		s, err := e.Sessions().Get(ctx, initial.ID)
		if err != nil || s.AccessMode != core.WorkspaceWrite {
			t.Fatal("default changed an existing session", err)
		}
	}
}
