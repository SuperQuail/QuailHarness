package siwc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
)

type tokenResponse struct {
	ClientID          string          `json:"client_id"`
	AccessToken       string          `json:"access_token"`
	RefreshToken      string          `json:"refresh_token"`
	IDToken           string          `json:"id_token"`
	TokenType         string          `json:"token_type"`
	Scope             *string         `json:"scope"`
	ExpiresIn         int64           `json:"expires_in"`
	EarliestRefreshAt json.RawMessage `json:"earliest_refresh_at"`
	Error             json.RawMessage `json:"error"`
}

// Refresh returns a complete replacement session. Only ErrReauth indicates
// unusable refresh credentials. Do not retry a rotating token automatically.
func (c Client) Refresh(ctx context.Context, previous Session) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if previous.RefreshToken == "" {
		return Session{}, ErrReauth
	}
	if !issuedClient(previous.ClientID) || previous.Subject == "" {
		return Session{}, errIdentity
	}
	if time.Now().Before(previous.EarliestRefreshAt) {
		return Session{}, errors.New("尚未到达 ChatGPT 允许的刷新时间")
	}
	return c.token(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {previous.ClientID},
		"refresh_token": {previous.RefreshToken},
		"resource":      {Resource},
	}, previous, previous.Nonce)
}

func (c Client) token(ctx context.Context, form url.Values, previous Session, nonce string) (Session, error) {
	refreshing := form.Get("grant_type") == "refresh_token"
	start := time.Now().UTC()
	status, data, err := c.request(ctx, tokenURL, form)
	if err != nil {
		return Session{}, err
	}
	var reply tokenResponse
	if json.Unmarshal(data, &reply) != nil {
		return Session{}, errResponse
	}
	if status != http.StatusOK || len(reply.Error) != 0 {
		return Session{}, tokenError(status, reply.Error, refreshing)
	}
	if reply.ClientID != "" && reply.ClientID != form.Get("client_id") {
		return Session{}, errIdentity
	}
	if strings.TrimSpace(reply.AccessToken) == "" || (reply.TokenType != "" && !strings.EqualFold(reply.TokenType, "Bearer")) ||
		reply.ExpiresIn <= 0 || reply.ExpiresIn > int64((1<<63-1)/time.Second) {
		return Session{}, errResponse
	}
	earliest, err := refreshTime(reply.EarliestRefreshAt)
	if err != nil {
		return Session{}, err
	}
	s := Session{
		ClientID:          form.Get("client_id"),
		Subject:           previous.Subject,
		AccessToken:       reply.AccessToken,
		RefreshToken:      reply.RefreshToken,
		IDToken:           reply.IDToken,
		Nonce:             nonce,
		ExpiresAt:         start.Add(time.Duration(reply.ExpiresIn) * time.Second),
		EarliestRefreshAt: earliest,
	}
	if reply.Scope != nil {
		s.Scope = *reply.Scope
	} else if refreshing {
		// RFC 6749 sections 5.1 and 6 allow an unchanged scope to be omitted.
		s.Scope = previous.Scope
	}
	if refreshing && s.RefreshToken == "" {
		s.RefreshToken = previous.RefreshToken
	}
	if refreshing && s.IDToken == "" {
		s.IDToken = previous.IDToken
	} else {
		s.Subject, err = c.verifyID(ctx, s, refreshing)
		if err != nil {
			return Session{}, err
		}
	}
	return s, nil
}

func tokenError(status int, raw json.RawMessage, refreshing bool) error {
	// A proxy error or rate limit never invalidates stored credentials.
	if status != http.StatusBadRequest && status != http.StatusUnauthorized && status != http.StatusForbidden {
		return errResponse
	}
	var code string
	if json.Unmarshal(raw, &code) != nil {
		var detail struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(raw, &detail) != nil {
			return errResponse
		}
		code = detail.Code
	}
	if refreshing {
		switch code {
		case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
			return ErrReauth
		}
	} else {
		switch code {
		case "invalid_grant":
			return ErrInvalidGrant
		case "access_denied":
			return ErrDenied
		}
	}
	return errResponse
}

func refreshTime(raw json.RawMessage) (time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return time.Time{}, nil
	}
	value := string(raw)
	if raw[0] == '"' {
		if json.Unmarshal(raw, &value) != nil {
			return time.Time{}, errResponse
		}
		if t, err := time.Parse(time.RFC3339, value); err == nil {
			return t.UTC(), nil
		}
	}
	stamp, err := strconv.ParseInt(value, 10, 64)
	if err != nil || stamp < 0 {
		return time.Time{}, errResponse
	}
	// SIWC uses Unix seconds. Also accept 13-digit millisecond timestamps,
	// keeping every accepted value representable in Session's JSON encoding.
	if stamp >= 1e12 && stamp < 1e13 {
		return time.UnixMilli(stamp).UTC(), nil
	}
	t := time.Unix(stamp, 0).UTC()
	if t.Year() > 9999 || t.Year() < 1970 {
		return time.Time{}, errResponse
	}
	return t, nil
}

// Revoke revokes the refresh token, leaving local deletion and the retained
// client-to-account mapping to the caller. Revocation is idempotent.
func (c Client) Revoke(ctx context.Context, previous Session) error {
	if previous.RefreshToken == "" {
		return nil
	}
	if !issuedClient(previous.ClientID) {
		return errIdentity
	}
	form := url.Values{
		"token":           {previous.RefreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {previous.ClientID},
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		status, _, err := c.request(ctx, revokeURL, form)
		if err == nil && status == http.StatusOK {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		network := err == ErrNetwork || err == providerhttp.ErrProxy
		if attempt == 2 || (!network && status < 500) {
			if network {
				return err
			}
			return errors.New("未能确认 ChatGPT 远程撤销")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond << attempt):
		}
	}
}
