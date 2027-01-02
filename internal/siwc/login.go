package siwc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const callbackPath = "/auth/callback"

var (
	hostPattern   = regexp.MustCompile(`^urn:uuid:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-4[0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)
	clientPattern = regexp.MustCompile(`^[a-zA-Z0-9._~-]{1,512}$`)
)

func issuedClient(id string) bool {
	return id != dynamicClient && clientPattern.MatchString(id)
}

func randomValue() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// Login registers a client on first use and reuses the issued client thereafter.
// On a failed first exchange only the issued ClientID may be returned with err.
func (c Client) Login(ctx context.Context, hostID string, previous Session) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if !hostPattern.MatchString(hostID) || (previous.ClientID != "" && !issuedClient(previous.ClientID)) {
		return Session{}, errors.New("ChatGPT 客户端标识无效")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return Session{}, errors.New("无法启动本地登录回调服务")
	}
	redirect := "http://" + listener.Addr().String() + callbackPath
	state, nonce, verifier := randomValue(), randomValue(), randomValue()
	challenge := sha256.Sum256([]byte(verifier))
	params := url.Values{
		"client_id":             {previous.ClientID},
		"ext_agent_host_id":     {hostID},
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"scope":                 {requestScope},
		"resource":              {Resource},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
	}
	if previous.ClientID == "" {
		params.Set("client_id", dynamicClient)
		params.Set("agent_name_hint", appName)
	} else if previous.IDToken != "" && !previous.Granted() {
		params.Set("prompt", "consent")
	}
	result := c.awaitCallback(ctx, listener, params, previous.ClientID)
	if result.err != nil {
		return Session{}, result.err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {result.clientID},
		"code":          {result.code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirect},
		"resource":      {Resource},
	}
	s, err := c.token(ctx, form, previous, nonce)
	if err != nil && previous.ClientID == "" && err != errIdentity {
		return Session{ClientID: result.clientID}, err
	}
	return s, err
}

type callback struct {
	clientID string
	code     string
	err      error
}

func parseCallback(q url.Values, previousID string) callback {
	for _, name := range []string{"error", "code", "client_id", "iss"} {
		if len(q[name]) > 1 {
			return callback{err: errCallback}
		}
	}
	if q.Has("iss") && q.Get("iss") != issuer {
		return callback{err: errCallback}
	}
	if q.Has("error") {
		if q.Get("error") == "access_denied" {
			return callback{err: ErrDenied}
		}
		return callback{err: errCallback}
	}
	id := q.Get("client_id")
	if !q.Has("client_id") {
		id = previousID
	}
	if !issuedClient(id) || (previousID != "" && id != previousID) || strings.TrimSpace(q.Get("code")) == "" {
		return callback{err: errCallback}
	}
	return callback{clientID: id, code: q.Get("code")}
}

func (c Client) awaitCallback(ctx context.Context, listener net.Listener, params url.Values, previousID string) callback {
	addr, state := listener.Addr().String(), params.Get("state")
	results := make(chan callback, 1)
	server := &http.Server{
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   5 * time.Second,
		MaxHeaderBytes: 16 << 10,
		ErrorLog:       log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Method != http.MethodGet || r.Host != addr || r.URL.EscapedPath() != callbackPath || r.URL.IsAbs() {
				http.Error(w, "无效的回调地址。", http.StatusNotFound)
				return
			}
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
				// Unrelated loopback traffic must not consume the pending attempt.
				http.Error(w, "登录请求不匹配，请返回原登录页面。", http.StatusBadRequest)
				return
			}
			result := parseCallback(q, previousID)
			status := http.StatusOK
			message := "已收到授权回调。请返回 QuailHarness 查看登录结果。"
			if result.err == ErrDenied {
				message = "已取消授权。请返回 QuailHarness。"
			} else if result.err != nil {
				message = "登录失败。请返回 QuailHarness 重试。"
				status = http.StatusBadRequest
			}
			// Flush a complete, non-chunked page before the receiver closes the server.
			page := `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>QuailHarness 登录</title><p>` + message + `</p><p>你可以关闭此页面。</p></html>`
			w.Header().Set("Content-Length", strconv.Itoa(len(page)))
			w.WriteHeader(status)
			io.WriteString(w, page)
			http.NewResponseController(w).Flush()
			select {
			case results <- result:
			default:
			}
		}),
	}
	server.SetKeepAlivesEnabled(false)
	// Cancellation can win before Serve registers the listener with Server.
	defer listener.Close()
	defer server.Close()
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case results <- callback{err: errCallback}:
			case <-ctx.Done():
			}
		}
	}()
	open := c.OpenBrowser
	if open == nil {
		open = systemBrowser
	}
	go func() {
		if ctx.Err() == nil && open(authorizeURL+"?"+params.Encode()) != nil {
			select {
			case results <- callback{err: ErrBrowser}:
			case <-ctx.Done():
			}
		}
	}()
	select {
	case <-ctx.Done():
		return callback{err: ctx.Err()}
	case result := <-results:
		return result
	}
}
