package siwc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testClientID = "oaiapp_test"
	testSubject  = "account-a"
	testScope    = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	testResource = "https://api.openai.com/v1"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

// No request made by a Client in these tests can reach the network. Only the
// simulated browser below uses a real socket, after checking the exact address.
func mockClient(t *testing.T, handle roundTrip) Client {
	t.Helper()
	return Client{HTTP: &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.UserAgent() != "QuailHarness" || len(req.Header.Values("User-Agent")) != 1 ||
			req.URL.Scheme != "https" || req.URL.Host != "auth.openai.com" || req.URL.RawQuery != "" ||
			req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Error("unexpected issuer, query or headers")
		}
		if req.URL.Path == "/.well-known/jwks.json" {
			if req.Method != "GET" || req.Body != nil {
				t.Error("expected a JWKS GET")
			}
		} else {
			if req.Method != "POST" || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.ParseForm() != nil {
				t.Error("expected a form POST")
			}
		}
		return handle(req)
	})}}
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func jsonResponse(t *testing.T, value any) *http.Response {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal("cannot encode test fixture")
	}
	return response(200, string(body))
}

func signingKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal("cannot generate test signing key")
	}
	return key
}

func testJWK(key *rsa.PrivateKey) map[string]any {
	return map[string]any{
		"kty": "RSA", "kid": "test-key", "alg": "RS256", "use": "sig", "e": "AQAB",
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
	}
}

func testClaims(nonce string) jwt.MapClaims {
	return jwt.MapClaims{
		"iss": "https://auth.openai.com", "sub": testSubject, "aud": testClientID,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "nonce": nonce,
	}
}

func sign(t *testing.T, key *rsa.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "test-key"
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal("cannot sign test ID token")
	}
	return signed
}

// Have Login run on the test goroutine so assertions in the transport happen
// there. Synchronize the browser hook with it even if the callback returns first.
func runLogin(t *testing.T, host string, previous Session, visit func(url.Values), handle func(url.Values, *http.Request) *http.Response) (Session, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	opened := make(chan url.Values, 1)
	finished := make(chan struct{})
	var params url.Values
	client := mockClient(t, func(req *http.Request) (*http.Response, error) {
		if handle == nil {
			t.Fatal("unexpected token exchange")
		}
		if params == nil {
			params = <-opened
		}
		return handle(params, req), nil
	})
	client.OpenBrowser = func(address string) error {
		defer close(finished)
		u, err := url.Parse(address)
		if err != nil || u.Scheme != "https" || u.Host != "auth.openai.com" || u.User != nil ||
			u.Path != "/api/accounts/authorize" || u.Fragment != "" {
			t.Error("unexpected authorization endpoint")
			return ErrBrowser
		}
		q := u.Query()
		if ok, _ := regexp.MatchString(`^http://127\.0\.0\.1:[1-9][0-9]{0,4}/auth/callback$`, q.Get("redirect_uri")); !ok {
			t.Error("unexpected loopback address")
			return ErrBrowser
		}
		if q.Get("ext_agent_host_id") != host || q.Get("response_type") != "code" || q.Get("scope") != testScope ||
			q.Get("resource") != testResource || q.Get("code_challenge_method") != "S256" || q.Has("id_token_hint") ||
			q.Has("force_reconsent") || q.Has("code_verifier") || q.Has("client_secret") || q.Has("access_token") {
			t.Error("incorrect authorization parameters")
		}
		for _, name := range []string{"state", "nonce", "code_challenge"} {
			b, err := base64.RawURLEncoding.DecodeString(q.Get(name))
			if err != nil || len(b) != 32 || len(q[name]) != 1 {
				t.Errorf("invalid %s", name)
			}
		}
		opened <- u.Query()
		visit(q)
		return nil
	}
	s, err := client.Login(ctx, host, previous)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("browser did not complete")
	}
	return s, err
}

func visitCallback(t *testing.T, auth, query url.Values, status int) {
	t.Helper()
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Get(auth.Get("redirect_uri") + "?" + query.Encode())
	if err != nil {
		t.Error("loopback callback unavailable")
		return
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || res.Header.Get("Referrer-Policy") != "no-referrer" ||
		res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(string(data), "登录") {
		t.Errorf("invalid callback response, HTTP %d", res.StatusCode)
	}
	for _, secret := range []string{auth.Get("state"), auth.Get("nonce"), "private-code", "private-description"} {
		if strings.Contains(string(data), secret) {
			t.Error("callback reflected a secret")
		}
	}
}

func TestLoginAndReconsent(t *testing.T) {
	key, host := signingKey(t), NewHostID()
	var previous Session
	seen := make(map[string]bool)
	for step := range 3 {
		calls := 0
		s, err := runLogin(t, host, previous, func(q url.Values) {
			for _, name := range []string{"state", "nonce", "code_challenge"} {
				if seen[q.Get(name)] {
					t.Errorf("repeated %s", name)
				}
				seen[q.Get(name)] = true
			}
			query := url.Values{"state": {q.Get("state")}, "code": {"private-code"}, "scope": {testScope}}
			if step == 0 {
				if q.Get("client_id") != "dynamic_agent_client" || q.Get("agent_name_hint") != "QuailHarness" || q.Has("prompt") {
					t.Error("incorrect initial registration")
				}
				query.Set("client_id", testClientID)
				visitCallback(t, q, url.Values{"state": {"wrong"}, "error": {"access_denied"}}, 400)
				visitCallback(t, q, url.Values{"state": {q.Get("state"), "duplicate"}, "code": {"private-code"}}, 400)
			} else {
				if q.Get("client_id") != testClientID || q.Has("agent_name_hint") || (q.Get("prompt") == "consent") != (step == 1) {
					t.Error("incorrect client reuse or consent")
				}
				if step == 2 {
					query.Set("client_id", testClientID)
				}
			}
			visitCallback(t, q, query, 200)
		}, func(q url.Values, r *http.Request) *http.Response {
			calls++
			switch r.URL.Path {
			case "/api/accounts/oauth/token":
				f := r.PostForm
				v := f.Get("code_verifier")
				sum := sha256.Sum256([]byte(v))
				if len(f) != 6 || f.Get("grant_type") != "authorization_code" || f.Get("client_id") != testClientID ||
					f.Get("code") != "private-code" || f.Get("redirect_uri") != q.Get("redirect_uri") || f.Get("resource") != testResource ||
					len(v) < 43 || len(v) > 128 || base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") {
					t.Fatal("incorrect code exchange or PKCE")
				}
				body := map[string]any{
					"access_token": "access", "token_type": "Bearer", "expires_in": 3600,
					"id_token": sign(t, key, testClaims(q.Get("nonce"))), "earliest_refresh_at": time.Now().Add(58 * time.Minute).Unix(),
				}
				if step != 0 {
					body["scope"], body["refresh_token"] = testScope, "refresh"
				}
				return jsonResponse(t, body)
			case "/.well-known/jwks.json":
				return jsonResponse(t, map[string]any{"keys": []any{testJWK(key)}})
			default:
				t.Fatal("unexpected HTTP endpoint")
				return nil
			}
		})
		if err != nil || calls != 2 || s.Subject != testSubject || s.ClientID != testClientID || s.IDToken == "" ||
			s.AccessToken != "access" || s.Granted() != (step != 0) || (s.RefreshToken == "refresh") != (step != 0) {
			t.Fatalf("unexpected login outcome at step %d", step)
		}
		if time.Until(s.ExpiresAt) < 59*time.Minute || s.NeedsRefresh(s.EarliestRefreshAt.Add(-time.Second)) || !s.NeedsRefresh(s.EarliestRefreshAt) {
			t.Fatal("incorrect refresh window")
		}
		encoded, err := json.Marshal(s)
		if err != nil || json.Unmarshal(encoded, &previous) != nil || previous != s {
			t.Fatal("session failed JSON round trip")
		}
	}
}

func TestCallbackRejectedBeforeExchange(t *testing.T) {
	for _, tc := range []struct {
		name       string
		previousID string
		query      url.Values
		want       error
	}{
		{"denied", "", url.Values{"error": {"access_denied"}, "error_description": {"private-description"}}, ErrDenied},
		{"error with code", "", url.Values{"error": {"failed"}, "code": {"private-code"}, "client_id": {testClientID}}, errCallback},
		{"missing client", "", url.Values{"code": {"private-code"}}, errCallback},
		{"dynamic client", "", url.Values{"code": {"private-code"}, "client_id": {"dynamic_agent_client"}}, errCallback},
		{"different client", testClientID, url.Values{"code": {"private-code"}, "client_id": {"oaiapp_other"}}, errCallback},
		{"duplicate client", testClientID, url.Values{"code": {"private-code"}, "client_id": {testClientID, testClientID}}, errCallback},
		{"duplicate code", testClientID, url.Values{"code": {"private-code", "extra"}}, errCallback},
		{"empty code", testClientID, url.Values{"code": {""}}, errCallback},
		{"wrong issuer", testClientID, url.Values{"code": {"private-code"}, "iss": {"https://example.invalid"}}, errCallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := runLogin(t, NewHostID(), Session{ClientID: tc.previousID}, func(q url.Values) {
				tc.query.Set("state", q.Get("state"))
				status := 400
				if tc.want == ErrDenied {
					status = 200
				}
				visitCallback(t, q, tc.query, status)
			}, nil)
			if err != tc.want || s != (Session{}) {
				t.Fatal("callback was not safely rejected")
			}
		})
	}
}

func TestExchangeFailureKeepsOnlyIssuedClient(t *testing.T) {
	s, err := runLogin(t, NewHostID(), Session{}, func(q url.Values) {
		visitCallback(t, q, url.Values{"state": {q.Get("state")}, "code": {"private-code"}, "client_id": {testClientID}}, 200)
	}, func(_ url.Values, r *http.Request) *http.Response {
		if r.PostForm.Get("client_id") != testClientID {
			t.Fatal("exchange must use the newly issued client ID")
		}
		return response(400, `{"error":"invalid_grant","error_description":"private-description"}`)
	})
	if err != ErrInvalidGrant || s != (Session{ClientID: testClientID}) {
		t.Fatal("exchange failure did not retain exactly the issued client ID")
	}
}

func TestLoginCancellationAndBrowserFailure(t *testing.T) {
	c := mockClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected HTTP request")
		return nil, nil
	})
	c.OpenBrowser = func(address string) error { return errors.New(address) }
	if s, err := c.Login(t.Context(), NewHostID(), Session{}); err != ErrBrowser || s != (Session{}) {
		t.Fatal("browser failure did not return the fixed error")
	}
	if _, err := c.Login(t.Context(), "https://example.invalid", Session{}); err == nil || err == ErrBrowser {
		t.Fatal("arbitrary host input reached the opener")
	}
	if _, err := c.Login(t.Context(), NewHostID(), Session{ClientID: "dynamic_agent_client"}); err == nil || err == ErrBrowser {
		t.Fatal("bootstrap client should never be persisted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opened := make(chan string, 1)
	c.OpenBrowser = func(target string) error {
		u, _ := url.Parse(target)
		redirect, _ := url.Parse(u.Query().Get("redirect_uri"))
		opened <- redirect.Host
		cancel()
		return nil
	}
	if _, err := c.Login(ctx, NewHostID(), Session{}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation not propagated")
	}
	listener, err := net.Listen("tcp4", <-opened)
	if err != nil {
		t.Fatal("loopback listener still bound after cancellation")
	}
	listener.Close()
	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	c.OpenBrowser = func(string) error { return nil }
	if _, err := c.Login(ctx, NewHostID(), Session{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("deadline not propagated")
	}
}
