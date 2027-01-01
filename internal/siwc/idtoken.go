package siwc

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/superquail/quailharness/internal/providerhttp"
)

type idClaims struct {
	jwt.RegisteredClaims
	Nonce           string `json:"nonce"`
	ClientID        string `json:"client_id"`
	AuthorizedParty string `json:"azp"`
	AccessHash      string `json:"at_hash"`
}

// An ID token returned on refresh may omit nonce. If present, it must
// still refer to the initial authentication, not a new login attempt.
func (c Client) verifyID(ctx context.Context, s Session, refreshing bool) (string, error) {
	var claims idClaims
	token, err := jwt.ParseWithClaims(s.IDToken, &claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if _, critical := t.Header["crit"]; critical || kid == "" {
			return nil, errIdentity
		}
		return c.signingKey(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithStrictDecoding(),
		jwt.WithIssuer(issuer), jwt.WithAudience(s.ClientID), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, providerhttp.ErrProxy) {
		return "", providerhttp.ErrProxy
	}
	if errors.Is(err, ErrNetwork) {
		return "", ErrNetwork
	}
	if err != nil || !token.Valid || strings.TrimSpace(claims.Subject) == "" {
		return "", errIdentity
	}
	if (s.Subject != "" && claims.Subject != s.Subject) || (claims.ClientID != "" && claims.ClientID != s.ClientID) {
		return "", errIdentity
	}
	if (len(claims.Audience) > 1 || claims.AuthorizedParty != "") && claims.AuthorizedParty != s.ClientID {
		return "", errIdentity
	}
	if !refreshing || claims.Nonce != "" {
		if s.Nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(s.Nonce)) != 1 {
			return "", errIdentity
		}
	}
	if claims.AccessHash != "" {
		sum := sha256.Sum256([]byte(s.AccessToken))
		if claims.AccessHash != base64.RawURLEncoding.EncodeToString(sum[:len(sum)/2]) {
			return "", errIdentity
		}
	}
	return claims.Subject, nil
}

type jsonWebKey struct {
	ID         string   `json:"kid"`
	Type       string   `json:"kty"`
	Algorithm  string   `json:"alg"`
	Use        string   `json:"use"`
	Operations []string `json:"key_ops"`
	Modulus    string   `json:"n"`
	Exponent   string   `json:"e"`
}

// Only the pinned issuer supplies verification keys. Header URLs and inline
// keys never select a key source. Fetching per ID token also handles rotation.
func (c Client) signingKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	status, data, err := c.request(ctx, jwksURL, nil)
	if err != nil {
		return nil, err
	}
	var set struct {
		Keys []jsonWebKey `json:"keys"`
	}
	if status != http.StatusOK || json.Unmarshal(data, &set) != nil {
		return nil, errIdentity
	}
	var key *rsa.PublicKey
	for _, k := range set.Keys {
		if k.ID != kid {
			continue
		}
		if key != nil || k.Type != "RSA" || (k.Algorithm != "" && k.Algorithm != "RS256") ||
			(k.Use != "" && k.Use != "sig") || (k.Operations != nil && !slices.Contains(k.Operations, "verify")) {
			return nil, errIdentity
		}
		n, err := base64.RawURLEncoding.Strict().DecodeString(k.Modulus)
		if err != nil || len(n) < 256 || len(n) > 1024 || n[0] < 0x80 || n[len(n)-1]&1 == 0 {
			return nil, errIdentity
		}
		e, err := base64.RawURLEncoding.Strict().DecodeString(k.Exponent)
		if err != nil || len(e) == 0 || len(e) > 4 || e[0] == 0 {
			return nil, errIdentity
		}
		exponent := new(big.Int).SetBytes(e).Int64()
		if exponent < 3 || exponent > 1<<31-1 || exponent%2 == 0 {
			return nil, errIdentity
		}
		key = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exponent)}
	}
	if key == nil {
		return nil, errIdentity
	}
	return key, nil
}
