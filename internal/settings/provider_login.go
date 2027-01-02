package settings

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

// Login providers own the authorization protocol. The store serializes
// rotation and protects the opaque session alongside the host registration.
type loginAdapter interface {
	NewHostID() string
	Login(context.Context, string, string) (string, error)
	Refresh(context.Context, string) (string, error)
	Revoke(context.Context, string) error
	Inspect(string, time.Time) loginState
}

type loginState struct {
	identity, access, registration string
	granted, refresh               bool
}

var (
	ErrSignIn           = errors.New("settings: provider login required")
	ErrSignOut          = errors.New("settings: sign out before removing this provider")
	ErrLoginUnavailable = errors.New("settings: provider login unavailable")
	ErrLoginNetwork     = errors.New("settings: provider login network failure")
	ErrLoginDenied      = errors.New("settings: provider login denied")
	ErrLoginBrowser     = errors.New("settings: cannot open browser")
	ErrLoginGrant       = errors.New("settings: grant rejected")
)

func loginType(preset string) string {
	if preset == "" {
		return ""
	}
	return (app.Provider{Preset: preset}).Adapter().Descriptor().Auth
}

func (s *Store) loginAdapter(preset string) loginAdapter {
	return s.logins[loginType(preset)]
}

// The local host ID is not an access credential. Its reserved key cannot be
// used as a provider ID or addressed by Secret or a settingsSave patch.
const hostKeyPrefix = "login-host:"

func (s *Store) loginState(entry secretEntry) loginState {
	if a := s.loginAdapter(entry.Preset); a != nil && entry.Value != "" {
		return a.Inspect(entry.Value, time.Now())
	}
	return loginState{}
}

func loginProvider(doc *Document, preset, id string) *Provider {
	for i := range doc.Catalog.Providers {
		p := &doc.Catalog.Providers[i]
		if p.ID == id && p.Preset == preset {
			return p
		}
	}
	return nil
}

// SignIn accepts a connection ID and a registered preset only. Browser data
// cannot select a resource, callback, issuer or credential. No store lock is
// held during browser authorization or network I/O.
func (s *Store) SignIn(ctx context.Context, version int64, preset, id string) (Snapshot, error) {
	a := s.loginAdapter(preset)
	valid, err := cleanID("provider", id)
	if a == nil || err != nil || valid != id {
		return Snapshot{}, core.ErrInvalid
	}
	if !s.loginMu.TryLock() {
		return Snapshot{}, core.ErrBusy
	}
	defer s.loginMu.Unlock()
	snap := s.Snapshot()
	if snap.Version != version {
		return Snapshot{}, ErrConflict
	}
	doc := snap.Document
	if loginProvider(&doc, preset, id) == nil {
		for _, p := range doc.Catalog.Providers {
			if p.ID == id || p.Preset == preset {
				return Snapshot{}, core.ErrInvalid
			}
		}
		for _, p := range BuiltinPresets() {
			if p.Preset == preset {
				p.ID = id
				doc.Catalog.Providers = append(doc.Catalog.Providers, p)
				break
			}
		}
	}
	doc, err = cleanDocument(doc)
	if err != nil {
		return Snapshot{}, core.ErrInvalid
	}
	p := loginProvider(&doc, preset, id)
	if p == nil || slices.Contains(snap.Configured, id) {
		return Snapshot{}, core.ErrInvalid
	}
	hostKey := hostKeyPrefix + preset
	s.mu.Lock()
	hostID := s.entries[hostKey].Value
	if hostID == "" {
		hostID = a.NewHostID()
		err = s.savePrivateLocked(hostKey, secretEntry{Preset: preset, Value: hostID})
	}
	previous := s.entries[id]
	s.mu.Unlock()
	if err != nil {
		return Snapshot{}, err
	}
	if previous.Preset != "" && previous.Preset != preset || previous.Value != "" && previous.Preset == "" {
		return Snapshot{}, core.ErrDenied
	}
	value, loginErr := a.Login(ctx, hostID, previous.Value)
	if loginErr != nil && value == "" {
		return Snapshot{}, loginErr
	}
	state := a.Inspect(value, time.Now())
	if loginErr == nil && (state.identity == "" || state.access == "") {
		return Snapshot{}, ErrLoginUnavailable
	}
	if ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if version != s.version {
		return Snapshot{}, ErrConflict
	}
	// An issued client can be reused after a failed first exchange. Never
	// replace an existing account with a failed sign-in or store a failed grant.
	if loginErr != nil {
		if previous.Value != "" || state.registration == "" {
			return Snapshot{}, loginErr
		}
		value = state.registration
	}
	p.Enabled = loginErr == nil && state.granted
	entry := credentialBindings(doc.Catalog)[id]
	entry.Value = value
	entries := cloneEntries(s.entries)
	entries[id] = entry
	next, err := s.commitLocked(doc, entries)
	if err != nil {
		return Snapshot{}, err
	}
	return next, loginErr
}

// SignOut stops new requests and drops credentials before attempting remote
// revocation. Only the account registration survives for the next sign-in.
func (s *Store) SignOut(ctx context.Context, version int64, preset, id string) (Snapshot, bool, error) {
	a := s.loginAdapter(preset)
	if a == nil {
		return Snapshot{}, false, core.ErrInvalid
	}
	if !s.loginMu.TryLock() {
		return Snapshot{}, false, core.ErrBusy
	}
	defer s.loginMu.Unlock()
	s.mu.Lock()
	if version != s.version {
		s.mu.Unlock()
		return Snapshot{}, false, ErrConflict
	}
	entry := s.entries[id]
	if entry.Preset != preset || loginProvider(&s.doc, preset, id) == nil || s.loginState(entry).access == "" {
		s.mu.Unlock()
		return Snapshot{}, false, core.ErrInvalid
	}
	next, err := s.disableLoginLocked(id, entry, s.loginState(entry).registration)
	s.mu.Unlock()
	if err != nil {
		return Snapshot{}, false, err
	}
	return next, a.Revoke(ctx, entry.Value) == nil, nil
}

func (s *Store) disableLoginLocked(id string, entry secretEntry, value string) (Snapshot, error) {
	doc := cloneDocument(s.doc)
	p := loginProvider(&doc, entry.Preset, id)
	if p == nil {
		return Snapshot{}, ErrConflict
	}
	p.Enabled = false
	doc, err := cleanDocument(doc)
	if err != nil {
		return Snapshot{}, err
	}
	entries := cloneEntries(s.entries)
	entry.Value = value
	entries[id] = entry
	return s.commitLocked(doc, entries)
}

// A private rotation changes no visible configuration. Saving it separately
// avoids invalidating every settings window on an hourly token refresh.
func (s *Store) savePrivateLocked(key string, entry secretEntry) error {
	entries := cloneEntries(s.entries)
	entries[key] = entry
	if err := s.secrets.save(entries); err != nil {
		return err
	}
	s.entries = entries
	return nil
}

func accountRef(id string, state loginState) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id+"\x00"+state.identity)))
}

// Refresh is serialized within the settings owner (the workbench holds the
// data-directory lock). Even a previously resolved model must match the
// original account, provider and resource when it actually sends a request.
func (s *Store) loginToken(ctx context.Context, id, preset, ref string) (string, error) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.mu.Lock()
	entry := s.entries[id]
	provider := loginProvider(&s.doc, preset, id)
	valid := provider != nil && provider.Enabled && entry.Preset == preset && provider.Protocol == entry.Protocol && provider.URL == entry.URL
	s.mu.Unlock()
	state := s.loginState(entry)
	if !valid || !state.granted || state.identity == "" || ref != "" && ref != accountRef(id, state) {
		return "", ErrSignIn
	}
	if !state.refresh {
		if state.access == "" {
			return "", ErrSignIn
		}
		return state.access, nil
	}
	a := s.loginAdapter(preset)
	value, err := a.Refresh(ctx, entry.Value)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries[id] != entry {
		return "", ErrConflict
	}
	if errors.Is(err, ErrSignIn) {
		if _, clearErr := s.disableLoginLocked(id, entry, state.registration); clearErr != nil {
			return "", clearErr
		}
		return "", ErrSignIn
	}
	if err != nil {
		return "", err
	}
	next := a.Inspect(value, time.Now())
	if state.identity != next.identity || next.access == "" {
		return "", ErrSignIn
	}
	if !next.granted {
		if _, err := s.disableLoginLocked(id, entry, value); err != nil {
			return "", err
		}
		return "", ErrSignIn
	}
	entry.Value = value
	if err := s.savePrivateLocked(id, entry); err != nil {
		return "", ErrLoginUnavailable
	}
	if p := loginProvider(&s.doc, preset, id); p == nil || !p.Enabled {
		return "", ErrSignIn
	}
	return next.access, nil
}
