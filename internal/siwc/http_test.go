package siwc

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"testing"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
)

func TestAuthorizationHTTPClient(t *testing.T) {
	shared := providerhttp.Transport(nil)
	if got := (Client{}).httpClient(); got.Transport != shared || got.Timeout != 15*time.Second {
		t.Fatal("default authorization client lost the shared transport or timeout")
	}
	jar, _ := cookiejar.New(nil)
	injected := &http.Client{Jar: jar, Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	c := Client{HTTP: injected}
	if got := c.httpClient(); got.Transport != shared || got.Timeout != 15*time.Second || got.Jar != nil || got.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("injected client weakened authorization restrictions")
	}
	injected.Transport, injected.Timeout = &http.Transport{}, time.Second
	if got := c.httpClient(); got.Transport != injected.Transport || got.Timeout != time.Second || injected.Jar != jar {
		t.Fatal("explicit transport or tighter timeout lost, or caller mutated")
	}
}

func TestAuthorizationNetworkErrors(t *testing.T) {
	previous := priorSession()
	previous.IDToken = sign(t, signingKey(t), testClaims(previous.Nonce))
	for _, tc := range []struct{ cause, want error }{
		{providerhttp.ErrProxy, providerhttp.ErrProxy},
		{errors.New("private dial failure"), ErrNetwork},
	} {
		revocations := 0
		c := mockClient(t, func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == revokeURL {
				revocations++
			}
			return nil, fmt.Errorf("https://user:private@issuer.invalid/ private body: %w", tc.cause)
		})
		if _, err := c.token(t.Context(), url.Values{"grant_type": {"authorization_code"}}, Session{}, ""); err != tc.want {
			t.Error("code exchange lost the network error or exposed details")
		}
		if sub, err := c.verifyID(t.Context(), previous, false); err != tc.want || sub != "" {
			t.Error("JWKS failure lost the network error or exposed identity")
		}
		if s, err := c.Refresh(t.Context(), previous); err != tc.want || s != (Session{}) {
			t.Error("refresh lost the network error or returned credentials")
		}
		if err := c.Revoke(t.Context(), previous); err != tc.want || revocations != 3 {
			t.Error("revocation lost the network error or changed retry limits")
		}
	}
}
