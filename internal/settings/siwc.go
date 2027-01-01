package settings

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
	"github.com/superquail/quailharness/internal/siwc"
)

// Only this adapter understands the private format of an SIWC session.
type siwcLogin struct{ client siwc.Client }

func loginAdapters() map[string]loginAdapter {
	return map[string]loginAdapter{"siwc": siwcLogin{}}
}

func (siwcLogin) NewHostID() string { return siwc.NewHostID() }

func siwcSession(raw string) siwc.Session {
	var s siwc.Session
	if raw != "" && json.Unmarshal([]byte(raw), &s) != nil {
		return siwc.Session{}
	}
	return s
}

func encodeSession(s siwc.Session) string {
	if s.ClientID == "" {
		return ""
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func (siwcLogin) Inspect(value string, now time.Time) loginState {
	s := siwcSession(value)
	state := loginState{registration: encodeSession(siwc.Session{ClientID: s.ClientID, Subject: s.Subject})}
	if s.Subject != "" && s.ClientID != "" {
		state.identity = s.ClientID + "\x00" + s.Subject
		state.access, state.granted = s.AccessToken, s.Granted()
		state.refresh = s.NeedsRefresh(now) || !s.ExpiresAt.After(now)
	}
	return state
}

func (a siwcLogin) Login(ctx context.Context, hostID, value string) (string, error) {
	s, err := a.client.Login(ctx, hostID, siwcSession(value))
	return encodeSession(s), loginError(err)
}

func (a siwcLogin) Refresh(ctx context.Context, value string) (string, error) {
	s, err := a.client.Refresh(ctx, siwcSession(value))
	return encodeSession(s), loginError(err)
}

func (a siwcLogin) Revoke(ctx context.Context, value string) error {
	return loginError(a.client.Revoke(ctx, siwcSession(value)))
}

func loginError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, providerhttp.ErrProxy):
		return providerhttp.ErrProxy
	case errors.Is(err, siwc.ErrNetwork):
		return ErrLoginNetwork
	case errors.Is(err, siwc.ErrBrowser):
		return ErrLoginBrowser
	case errors.Is(err, siwc.ErrReauth):
		return ErrSignIn
	case errors.Is(err, siwc.ErrDenied):
		return ErrLoginDenied
	case errors.Is(err, siwc.ErrInvalidGrant):
		return ErrLoginGrant
	default:
		return ErrLoginUnavailable
	}
}
