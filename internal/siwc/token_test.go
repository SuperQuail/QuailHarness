package siwc

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func priorSession() Session {
	return Session{
		ClientID: testClientID, Subject: testSubject, AccessToken: "old-access", RefreshToken: "old-refresh",
		IDToken: "old-identity", Scope: testScope, Nonce: "nonce", ExpiresAt: time.Now().Add(-time.Minute),
	}
}

func TestSession(t *testing.T) {
	id := NewHostID()
	pattern := `^urn:uuid:[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`
	if ok, _ := regexp.MatchString(pattern, id); !ok || id == NewHostID() {
		t.Fatal("expected fresh UUIDv4 URNs")
	}
	s := priorSession()
	for _, scope := range []string{"openid", "", "chatgpt.tokens.use.directx", "xchatgpt.tokens.use.direct", "CHATGPT.TOKENS.USE.DIRECT"} {
		s.Scope = scope
		if s.Granted() {
			t.Fatal("unexpected direct grant")
		}
	}
	s.Scope = "openid chatgpt.tokens.use.direct profile"
	if !s.Granted() || !s.NeedsRefresh(time.Now()) {
		t.Fatal("scope and expiry are independent")
	}
	now := time.Now()
	s.ExpiresAt = now.Add(time.Hour)
	if s.NeedsRefresh(now) || !s.NeedsRefresh(s.ExpiresAt.Add(-time.Minute)) {
		t.Fatal("refresh window does not follow access token expiry")
	}
	s.EarliestRefreshAt = now.Add(59 * time.Minute)
	if s.NeedsRefresh(now.Add(58*time.Minute)) || !s.NeedsRefresh(s.EarliestRefreshAt) {
		t.Fatal("server refresh bound ignored")
	}
}

func TestRefreshTime(t *testing.T) {
	want := time.Unix(1800000000, 0).UTC()
	for _, raw := range []string{`1800000000`, `"1800000000"`, `1800000000000`, `"` + want.Format(time.RFC3339) + `"`} {
		if got, err := refreshTime([]byte(raw)); err != nil || !got.Equal(want) {
			t.Error("incorrect earliest refresh time")
		}
	}
	for _, raw := range []string{`-1`, `999999999999`, `9223372036854775807`, `"bad"`} {
		if _, err := refreshTime([]byte(raw)); err == nil {
			t.Error("invalid refresh time accepted")
		}
	}
}

func TestRefreshRotation(t *testing.T) {
	previous, key := priorSession(), signingKey(t)
	claims := testClaims("")
	delete(claims, "nonce")
	id := sign(t, key, claims)
	earliest := time.Now().Add(56 * time.Minute).UTC().Truncate(time.Second)
	client := mockClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/.well-known/jwks.json" {
			return jsonResponse(t, map[string]any{"keys": []any{testJWK(key)}}), nil
		}
		f := r.PostForm
		if r.URL.Path != "/api/accounts/oauth/token" || len(f) != 4 || f.Get("client_id") != testClientID ||
			f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != previous.RefreshToken ||
			f.Get("resource") != testResource || f.Has("scope") {
			t.Fatal("unexpected refresh form")
		}
		return jsonResponse(t, map[string]any{
			"access_token": "new-access", "refresh_token": "new-refresh", "id_token": id,
			"expires_in": 3600, "scope": "openid", "earliest_refresh_at": earliest.Format(time.RFC3339),
		}), nil
	})
	s, err := client.Refresh(t.Context(), previous)
	if err != nil || s.Subject != testSubject || s.ClientID != testClientID || s.AccessToken != "new-access" ||
		s.RefreshToken != "new-refresh" || s.Scope != "openid" || s.Granted() || s.IDToken != id || s.Nonce != previous.Nonce ||
		!s.EarliestRefreshAt.Equal(earliest) || time.Until(s.ExpiresAt) < 59*time.Minute {
		t.Fatal("refresh did not atomically replace tokens and grants")
	}
}

func TestRefreshOmittedFieldsAndIdentity(t *testing.T) {
	previous, key := priorSession(), signingKey(t)
	for _, tc := range []struct {
		name  string
		sub   string
		nonce string
	}{
		{"unchanged fields omitted", "", ""},
		{"other subject", "account-b", "nonce"},
		{"wrong nonce", testSubject, "unrelated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mockClient(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/.well-known/jwks.json" {
					return jsonResponse(t, map[string]any{"keys": []any{testJWK(key)}}), nil
				}
				body := map[string]any{"access_token": "new-access", "expires_in": 3600}
				if tc.sub != "" {
					claims := testClaims(tc.nonce)
					claims["sub"] = tc.sub
					body["id_token"] = sign(t, key, claims)
				}
				return jsonResponse(t, body), nil
			})
			s, err := c.Refresh(t.Context(), previous)
			if tc.sub == "" {
				if err != nil || s.IDToken != previous.IDToken || s.RefreshToken != previous.RefreshToken ||
					s.Scope != previous.Scope || s.AccessToken != "new-access" {
					t.Fatal("omitted refresh fields lost")
				}
			} else if err != errIdentity || s != (Session{}) {
				t.Fatal("new ID token was not verified against original login")
			}
		})
	}
}

func TestRefreshErrors(t *testing.T) {
	for _, code := range []string{"invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused"} {
		t.Run(code, func(t *testing.T) {
			calls := 0
			c := mockClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				return response(400, `{"error":"`+code+`","error_description":"private-description"}`), nil
			})
			if s, err := c.Refresh(t.Context(), priorSession()); err != ErrReauth || s != (Session{}) || calls != 1 {
				t.Fatal("invalid refresh credential did not require sign-in exactly once")
			}
		})
	}
	c := mockClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid or premature refresh made a request")
		return nil, nil
	})
	if _, err := c.Refresh(t.Context(), Session{}); err != ErrReauth {
		t.Fatal("no refresh credential")
	}
	s := priorSession()
	s.EarliestRefreshAt = time.Now().Add(time.Minute)
	if _, err := c.Refresh(t.Context(), s); err == nil || err == ErrReauth {
		t.Fatal("premature refresh must preserve credentials")
	}
	s = priorSession()
	s.ClientID = "dynamic_agent_client"
	if _, err := c.Refresh(t.Context(), s); err == nil || err == ErrReauth {
		t.Fatal("bootstrap client allowed for refresh")
	}
}

func TestUntrustedResponses(t *testing.T) {
	valid := `{"access_token":"private-access","expires_in":3600}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"redirection", 307, valid, errResponse},
		{"too large", 200, valid + strings.Repeat(" ", 256<<10), errResponse},
		{"trailing payload", 200, valid + `{}`, errResponse},
		{"invalid client", 400, `{"error":"invalid_client"}`, errResponse},
		{"conflicting client ID", 200, `{"access_token":"private-access","expires_in":3600,"client_id":"other"}`, errIdentity},
		{"nested invalid refresh", 401, `{"error":{"code":"refresh_token_reused"}}`, ErrReauth},
		{"temporary failure", 503, `{"error":"invalid_grant"}`, errResponse},
		{"rate limited", 429, `{"error":"invalid_grant"}`, errResponse},
		{"network", 0, "", ErrNetwork},
		{"missing access", 200, `{"expires_in":3600}`, errResponse},
		{"token type", 200, `{"access_token":"private-access","token_type":"Basic","expires_in":10}`, errResponse},
		{"negative expiry", 200, `{"access_token":"private-access","expires_in":-1}`, errResponse},
		{"invalid bound", 200, `{"access_token":"private-access","expires_in":10,"earliest_refresh_at":"bad"}`, errResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := mockClient(t, func(*http.Request) (*http.Response, error) {
				calls++
				if tc.status == 0 {
					return nil, errors.New("private-access private-description")
				}
				res := response(tc.status, tc.body)
				res.Header.Set("Location", "https://example.invalid/should-not-follow")
				return res, nil
			})
			c.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error {
				t.Fatal("caller redirect policy should be overridden")
				return nil
			}
			if s, err := c.Refresh(t.Context(), priorSession()); err != tc.want || s != (Session{}) || calls != 1 {
				t.Fatal("response did not fail safely")
			}
		})
	}
}

func TestRevoke(t *testing.T) {
	for _, tc := range []struct {
		statuses []int
		ok       bool
	}{
		{[]int{200}, true},
		{[]int{503, 200}, true},
		{[]int{0, 503, 502}, false},
		{[]int{400}, false},
		{[]int{307}, false},
	} {
		t.Run(strconv.Itoa(tc.statuses[0]), func(t *testing.T) {
			calls := 0
			c := mockClient(t, func(req *http.Request) (*http.Response, error) {
				form := req.PostForm
				if calls >= len(tc.statuses) || req.URL.Path != "/api/accounts/oauth/revoke" || len(form) != 3 ||
					form.Get("client_id") != testClientID || form.Get("token_type_hint") != "refresh_token" || form.Get("token") != "old-refresh" {
					t.Fatal("unexpected revocation request")
				}
				status := tc.statuses[calls]
				calls++
				if status == 0 {
					return nil, errors.New("old-refresh")
				}
				return response(status, ""), nil
			})
			err := c.Revoke(t.Context(), priorSession())
			if (err == nil) != tc.ok || calls != len(tc.statuses) || (err != nil && strings.Contains(err.Error(), "old-refresh")) {
				t.Fatal("incorrect revocation status or retry count")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	c := mockClient(t, func(*http.Request) (*http.Response, error) {
		calls++
		cancel()
		return response(503, ""), nil
	})
	if c.Revoke(ctx, Session{}) != nil || calls != 0 {
		t.Fatal("nothing to revoke")
	}
	if err := c.Revoke(ctx, priorSession()); err != context.Canceled || calls != 1 {
		t.Fatal("revocation ignored cancellation")
	}
}
