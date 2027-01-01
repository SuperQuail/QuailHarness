// Package siwc implements OpenAI's browser-based sign-in for local open-source apps.
// Callers own storage and must serialize refreshes of the same session.
package siwc

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	Resource = "https://api.openai.com/v1"

	appName = "QuailHarness"

	// Pin the issuer and endpoints from OpenAI's OpenID configuration.
	// Neither browser input nor JWT headers may select a remote endpoint.
	issuer        = "https://auth.openai.com"
	authorizeURL  = issuer + "/api/accounts/authorize"
	tokenURL      = issuer + "/api/accounts/oauth/token"
	jwksURL       = issuer + "/.well-known/jwks.json"
	revokeURL     = issuer + "/api/accounts/oauth/revoke"
	dynamicClient = "dynamic_agent_client"
	directScope   = "chatgpt.tokens.use.direct"
	requestScope  = "openid profile email offline_access resource.invoke " + directScope
)

var (
	ErrReauth       = errors.New("需要重新登录 ChatGPT")
	ErrDenied       = errors.New("已拒绝 ChatGPT 授权")
	ErrBrowser      = errors.New("无法打开系统浏览器")
	ErrInvalidGrant = errors.New("ChatGPT 授权码无效或已过期")
	ErrNetwork      = errors.New("无法连接 ChatGPT 授权服务")

	errCallback = errors.New("ChatGPT 登录回调无效")
	errIdentity = errors.New("ChatGPT 身份验证失败")
	errResponse = errors.New("ChatGPT 授权响应无效")
)

// Client uses the system browser and a bounded HTTPS client by default.
type Client struct {
	HTTP        *http.Client
	OpenBrowser func(string) error
}

// Session contains secrets. Persist it only in the caller's private credential store.
type Session struct {
	ClientID          string    `json:"client_id"`
	Subject           string    `json:"subject"`
	AccessToken       string    `json:"access_token"`
	RefreshToken      string    `json:"refresh_token"`
	IDToken           string    `json:"id_token"`
	Nonce             string    `json:"nonce,omitempty"`
	Scope             string    `json:"scope"`
	ExpiresAt         time.Time `json:"expires_at"`
	EarliestRefreshAt time.Time `json:"earliest_refresh_at"`
}

// Granted checks the token endpoint's grant, independent of authentication.
func (s Session) Granted() bool {
	for scope := range strings.SplitSeq(s.Scope, " ") {
		if scope == directScope {
			return true
		}
	}
	return false
}

// NeedsRefresh schedules refresh five minutes before expiry, subject to the
// server's lower bound. Missing access credentials also need renewal.
func (s Session) NeedsRefresh(now time.Time) bool {
	return !now.Before(s.EarliestRefreshAt) && (s.AccessToken == "" || !now.Add(5*time.Minute).Before(s.ExpiresAt))
}

// NewHostID returns a random UUIDv4 URN to persist once per installation.
func NewHostID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}
