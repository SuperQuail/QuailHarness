package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBoundary(t *testing.T) {
	calls := 0
	p := endpoint{host: "127.0.0.1:4000", token: "secret", files: map[string][]byte{"/": []byte("index")}, call: func(context.Context, request, func(object) error) (object, error) {
		calls++
		return nil, errors.New("private detail")
	}}
	for _, tc := range []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"host", func(r *http.Request) { r.Host = "localhost:4000" }},
		{"origin", func(r *http.Request) { r.Header.Del("Origin") }},
		{"foreign", func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{"origins", func(r *http.Request) { r.Header.Add("Origin", "http://"+p.host) }},
		{"token", func(r *http.Request) { r.Header.Del("Authorization") }},
		{"tokens", func(r *http.Request) { r.Header.Add("Authorization", "Bearer secret") }},
		{"preflight", func(r *http.Request) { r.Method = "OPTIONS" }},
		{"site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"encoding", func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }},
		{"json", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{"query", func(r *http.Request) { r.RequestURI += "?token=secret" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/workbench", strings.NewReader(`{"op":"bootstrap"}`))
			authorize(r, p.host, p.token)
			tc.mutate(r)
			verifyDenied(t, &p, r)
		})
	}
	for _, path := range []string{"/../workbench.lock", "/%2e%2e/index.html", "/app.js/..", "/settings.html", "/api/workbench"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = p.host
		verifyDenied(t, &p, r)
	}
	for _, body := range []string{`{"op":"bootstrap"}{}`, `{"op":"bootstrap","text":"` + strings.Repeat("x", 1<<20) + `"}`, `{"op":"bootstrap","mode":"full_access"}`} {
		r := httptest.NewRequest("POST", "/api/workbench", strings.NewReader(body))
		authorize(r, p.host, p.token)
		verifyDenied(t, &p, r)
	}
	if calls != 0 {
		t.Fatal("invalid request entered handler")
	}
	r := httptest.NewRequest("POST", "/api/workbench", strings.NewReader(`{"op":"bootstrap"}`))
	authorize(r, p.host, p.token)
	verifyDenied(t, &p, r)
	if calls != 1 {
		t.Fatal("valid request rejected")
	}
}
func authorize(r *http.Request, host, token string) {
	r.Host = host
	r.Header.Set("Origin", "http://"+host)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
}
func verifyDenied(t *testing.T, p *endpoint, r *http.Request) {
	t.Helper()
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code < 400 || w.Header().Get("Access-Control-Allow-Origin") != "" || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "private detail") {
		t.Fatalf("unexpected status or disclosure %d", w.Code)
	}
}
