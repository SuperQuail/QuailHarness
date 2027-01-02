// Package providerhttp supplies the default network policy for provider requests.
// It never changes the process environment or the global HTTP transport.
package providerhttp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// ErrProxy deliberately omits the proxy address, credentials and response text.
var ErrProxy = errors.New("provider proxy unavailable")

var standard, _ = http.DefaultTransport.(*http.Transport)
var shared = sync.OnceValue(func() http.RoundTripper {
	return newTransport(standard, proxyForRequest)
})

// Transport preserves host-supplied transports, including a replacement for
// http.DefaultTransport. The built-in transport shares its connection pool.
func Transport(explicit http.RoundTripper) http.RoundTripper {
	if explicit != nil {
		return explicit
	}
	if standard == nil || http.DefaultTransport != standard {
		return http.DefaultTransport
	}
	return shared()
}

// NewClient refuses redirects so credentials stay on the selected origin.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Transport:     Transport(nil),
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type transport struct{ *http.Transport }

func newTransport(base *http.Transport, proxy func(*http.Request) (*url.URL, error)) transport {
	t := base.Clone()
	// net/http selects a connection pool by proxy and destination on every
	// request, including requests sent through an already resolved model.
	t.Proxy = proxy
	t.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
		if res.StatusCode != http.StatusOK {
			return ErrProxy
		}
		return nil
	}
	return transport{t}
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.Transport.RoundTrip(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "proxyconnect" {
			return nil, ErrProxy
		}
	} else if res.StatusCode == http.StatusProxyAuthRequired {
		res.Body.Close()
		return nil, ErrProxy
	}
	return res, err
}
