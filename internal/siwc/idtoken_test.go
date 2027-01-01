package siwc

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestLoginRejectsUnverifiedIdentity(t *testing.T) {
	key, wrongKey := signingKey(t), signingKey(t)
	previous := Session{ClientID: testClientID, Subject: testSubject}
	for _, tc := range []struct {
		name string
		edit func(jwt.MapClaims)
	}{
		{"missing ID token", nil},
		{"invalid signature", nil},
		{"wrong issuer", func(c jwt.MapClaims) { c["iss"] = "https://auth.openai.com/" }},
		{"wrong audience", func(c jwt.MapClaims) { c["aud"] = "oaiapp_unrelated" }},
		{"bootstrap audience", func(c jwt.MapClaims) { c["aud"] = "dynamic_agent_client" }},
		{"missing audience", func(c jwt.MapClaims) { delete(c, "aud") }},
		{"ambiguous audiences", func(c jwt.MapClaims) { c["aud"] = []string{testClientID, "other"} }},
		{"wrong authorized party", func(c jwt.MapClaims) { c["azp"] = "other" }},
		{"conflicting client ID", func(c jwt.MapClaims) { c["client_id"] = "oaiapp_other" }},
		{"expired", func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() }},
		{"missing expiry", func(c jwt.MapClaims) { delete(c, "exp") }},
		{"future issuance", func(c jwt.MapClaims) { c["iat"] = time.Now().Add(time.Hour).Unix() }},
		{"not yet valid", func(c jwt.MapClaims) { c["nbf"] = time.Now().Add(time.Hour).Unix() }},
		{"missing nonce", func(c jwt.MapClaims) { delete(c, "nonce") }},
		{"wrong nonce", func(c jwt.MapClaims) { c["nonce"] = "unrelated" }},
		{"missing subject", func(c jwt.MapClaims) { delete(c, "sub") }},
		{"other account", func(c jwt.MapClaims) { c["sub"] = "account-b" }},
		{"access token mismatch", func(c jwt.MapClaims) { c["at_hash"] = "wrong" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := runLogin(t, NewHostID(), previous, func(q url.Values) {
				visitCallback(t, q, url.Values{"state": {q.Get("state")}, "code": {"private-code"}}, 200)
			}, func(q url.Values, req *http.Request) *http.Response {
				if req.URL.Path == "/.well-known/jwks.json" {
					return jsonResponse(t, map[string]any{"keys": []any{testJWK(key)}})
				}
				claims := testClaims(q.Get("nonce"))
				var id string
				if tc.edit != nil {
					tc.edit(claims)
					id = sign(t, key, claims)
				} else if tc.name == "invalid signature" {
					id = sign(t, wrongKey, claims)
				}
				return jsonResponse(t, map[string]any{
					"access_token": "private-access", "refresh_token": "private-refresh", "scope": testScope,
					"expires_in": 3600, "id_token": id,
				})
			})
			if err != errIdentity || s != (Session{}) {
				t.Fatal("unverified identity accepted or credentials exposed")
			}
		})
	}
}

func TestSigningKeySelection(t *testing.T) {
	key := signingKey(t)
	claims := testClaims("nonce")
	claims["aud"], claims["azp"] = []string{"other", testClientID}, testClientID
	hash := sha256.Sum256([]byte("access"))
	claims["at_hash"] = base64.RawURLEncoding.EncodeToString(hash[:16])
	s := Session{ClientID: testClientID, IDToken: sign(t, key, claims), Nonce: "nonce", AccessToken: "access"}
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"valid", "", nil},
		{"duplicate", "", nil},
		{"unknown key", "kid", "unknown"},
		{"wrong usage", "use", "enc"},
		{"wrong operation", "key_ops", []string{"sign"}},
		{"wrong type", "kty", "EC"},
		{"wrong algorithm", "alg", "RS512"},
		{"bad modulus", "n", "bad"},
		{"bad exponent", "e", "AA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jwk := testJWK(key)
			if tc.field != "" {
				jwk[tc.field] = tc.value
			}
			keys := []any{map[string]any{"kid": "old"}, jwk}
			if tc.name == "duplicate" {
				keys = append(keys, jwk)
			}
			client := mockClient(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/.well-known/jwks.json" {
					t.Fatal("unexpected key source")
				}
				return jsonResponse(t, map[string]any{"keys": keys}), nil
			})
			sub, err := client.verifyID(t.Context(), s, false)
			if tc.name == "valid" {
				if err != nil || sub != testSubject {
					t.Fatal("valid multi-audience ID token rejected")
				}
			} else if err != errIdentity || sub != "" {
				t.Fatal("unexpected key accepted")
			}
		})
	}
	client := mockClient(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("unapproved algorithm or missing kid caused a key request")
		return nil, nil
	})
	for _, method := range []jwt.SigningMethod{jwt.SigningMethodRS512, jwt.SigningMethodRS256} {
		token := jwt.NewWithClaims(method, claims)
		if method == jwt.SigningMethodRS512 {
			token.Header["kid"] = "test-key"
		}
		var err error
		s.IDToken, err = token.SignedString(key)
		if err != nil {
			t.Fatal("cannot sign negative test token")
		}
		if _, err := client.verifyID(t.Context(), s, false); err != errIdentity {
			t.Fatal("invalid signing header accepted")
		}
	}
}
