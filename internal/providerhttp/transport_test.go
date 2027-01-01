package providerhttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise actual CONNECT and TLS. The tunnel always terminates at the local
// fixture and never resolves or dials the authority from the client request.
func testTunnel(t *testing.T, upstream string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodConnect || r.Host != "issuer.invalid:443" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected proxy request or origin credential exposed")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		remote, err := net.DialTimeout("tcp", upstream, time.Second)
		if err != nil {
			t.Error(err)
			return
		}
		defer remote.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { io.Copy(remote, client); remote.Close() }()
		io.Copy(client, remote)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestLiveSystemProxyForHTTPS(t *testing.T) {
	clearProxyEnv(t)
	var first, second, direct atomic.Int32
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Method != http.MethodPost || r.FormValue("grant_type") != "authorization_code" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected request inside TLS")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer issuer.Close()
	addr := issuer.Listener.Addr().String()
	a := testTunnel(t, addr, &first)
	b := testTunnel(t, addr, &second)
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "private proxy detail", http.StatusProxyAuthRequired)
	}))
	defer blocked.Close()
	base := issuer.Client().Transport.(*http.Transport).Clone()
	base.TLSClientConfig.ServerName = "127.0.0.1"
	base.DialContext = func(ctx context.Context, network, active string) (net.Conn, error) {
		switch active {
		case a.Listener.Addr().String(), b.Listener.Addr().String(), blocked.Listener.Addr().String():
		case "issuer.invalid:443":
			direct.Add(1)
			active = addr
		default:
			return nil, errors.New("refused non-fixture address")
		}
		return (&net.Dialer{}).DialContext(ctx, network, active)
	}
	var setting manualProxy
	tr := newTransport(base, func(req *http.Request) (*url.URL, error) {
		return resolve(req.URL, func() (manualProxy, error) { return setting, nil })
	})
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	post := func() error {
		resp, err := client.PostForm("https://issuer.invalid/oauth/token", url.Values{"grant_type": {"authorization_code"}})
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatal("unexpected issuer status")
		}
		return nil
	}
	for _, server := range []string{a.Listener.Addr().String(), "https=" + b.Listener.Addr().String(), ""} {
		setting.server = server
		if err := post(); err != nil {
			t.Fatal(err)
		}
	}
	setting.server = blocked.Listener.Addr().String()
	if err := post(); !errors.Is(err, ErrProxy) || strings.Contains(err.Error(), "private") {
		t.Fatal("CONNECT rejection did not produce a safe proxy error")
	}
	if first.Load() != 1 || second.Load() != 1 || direct.Load() != 1 {
		t.Fatalf("unexpected routes: first %d second %d direct %d", first.Load(), second.Load(), direct.Load())
	}
}

func TestProxyDialFailureDoesNotFallBack(t *testing.T) {
	proxy, _ := url.Parse("http://local.invalid:9000")
	var attempts atomic.Int32
	base := &http.Transport{DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
		attempts.Add(1)
		if addr != proxy.Host {
			t.Error("tried to connect directly")
		}
		return nil, errors.New("private dial detail")
	}}
	client := http.Client{Transport: newTransport(base, http.ProxyURL(proxy))}
	if _, err := client.Get("https://issuer.invalid"); !errors.Is(err, ErrProxy) || strings.Contains(err.Error(), "private") || attempts.Load() != 1 {
		t.Fatal("proxy dial failure was not isolated")
	}
}
