package workbench

import (
	"errors"
	"reflect"
	"testing"

	"github.com/superquail/quailharness/internal/settings"
)

func reviewOpen(p *probe, root string) string {
	return p.ok(object{"op": "open", "host": "dev", "root": root, "decision": "confirm", "permission": "write"})["id"].(string)
}
func reviewAccess(p *probe, id string) object {
	return p.ok(object{"op": "sshAccess", "workspaceID": id})
}
func reviewGrant(id string, access object, pins ...string) object {
	return object{"op": "sshAuthorize", "workspaceID": id, "version": access["sshEpoch"], "decision": "confirm", "routeIDs": append([]string{}, pins...), "configVersion": access["configVersion"], "grantRevision": access["grantRevision"]}
}
func TestSSHStaleGrantCannotRestoreAccess(t *testing.T) {
	for _, tc := range []string{"revoked", "configuration"} {
		t.Run(tc, func(t *testing.T) {
			h, p, _ := sshTestHost(t)
			id := reviewOpen(p, "/srv/probe")
			pin := h.models().selected
			saved := p.ok(reviewGrant(id, reviewAccess(p, id), pin))
			stale := reviewAccess(p, id)
			other := reviewAccess(p, id)
			if !reflect.DeepEqual(saved, stale) || saved["grantRevision"] != float64(1) {
				t.Fatal("save did not return the complete grant", saved, stale)
			}
			if tc == "revoked" {
				revoked := p.ok(reviewGrant(id, other))
				if !reflect.DeepEqual(revoked, reviewAccess(p, id)) || revoked["grantRevision"] != float64(2) {
					t.Fatal("incomplete revocation", revoked)
				}
				for _, route := range revoked["routes"].([]any) {
					if route.(object)["allowed"] != false {
						t.Fatal("revoked route still selected", route)
					}
				}
			} else {
				savePolicy(t, h, func(d *settings.Document) { d.Preferences.Roles[0].Name = "changed" })
			}
			if h.manager.Connection(id).Epoch != int64(stale["sshEpoch"].(float64)) || h.models().selected != pin {
				t.Fatal("not a same-epoch, same-route change")
			}
			status, _ := p.post(reviewGrant(id, stale, pin))
			w, err := h.manager.Workspace(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			err = h.authorizeSSHRoute(w, h.manager.Connection(id).Epoch, pin)
			if status != 409 || !errors.Is(err, errSSHOutbound) {
				t.Fatalf("stale save status=%d, outbound authorization=%v", status, err)
			}
		})
	}
}

func TestSSHGrantVersionsHTTP(t *testing.T) {
	h, p, _ := sshTestHost(t)
	fresh, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.setSettings(fresh)
	id := reviewOpen(p, "/srv/probe")
	a := reviewAccess(p, id)
	if a["configVersion"] != float64(0) || a["grantRevision"] != float64(0) || a["sshEpoch"] != float64(h.manager.Connection(id).Epoch) {
		t.Fatal("initial access", a)
	}
	for _, key := range []string{"version", "configVersion", "grantRevision"} {
		for _, value := range []any{nil, float64(99)} {
			body := reviewGrant(id, a)
			if value == nil {
				delete(body, key)
			} else {
				body[key] = value
			}
			if code, _ := p.post(body); code != 409 {
				t.Fatalf("%s=%v code=%d", key, value, code)
			}
		}
	}
	updated := p.ok(reviewGrant(id, a))
	if updated["configVersion"] != a["configVersion"] || updated["grantRevision"] != float64(1) || updated["sshEpoch"] != a["sshEpoch"] || updated["routes"] == nil {
		t.Fatal("incomplete replacement", updated)
	}
	if code, _ := p.post(reviewGrant(id, a)); code != 409 {
		t.Fatal("replayed grant", code)
	}
	if next := p.ok(reviewGrant(id, updated)); next["grantRevision"] != float64(2) {
		t.Fatal("second revision", next)
	}
	other := reviewOpen(p, "/srv/other")
	snapshot := reviewAccess(p, other)
	p.ok(reviewGrant(id, reviewAccess(p, id)))
	p.ok(reviewGrant(other, snapshot))
	p.ok(object{"op": "reconnect", "workspaceID": id, "permission": "read", "decision": "confirm"})
	if code, _ := p.post(reviewGrant(id, a)); code != 409 {
		t.Fatal("old epoch despite matching zero versions", code)
	}
}
