package siwc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
)

const maxResponse = 256 << 10

// Keep only the injected transport and a tighter timeout. Never inherit a
// cookie jar or follow redirects (including 307/308) with authorization data.
func (c Client) httpClient() http.Client {
	client := http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if c.HTTP != nil {
		client.Transport = c.HTTP.Transport
		if c.HTTP.Timeout > 0 && c.HTTP.Timeout < client.Timeout {
			client.Timeout = c.HTTP.Timeout
		}
	}
	client.Transport = providerhttp.Transport(client.Transport)
	return client
}

// request is used only with the issuer's fixed HTTPS endpoints.
func (c Client) request(ctx context.Context, endpoint string, form url.Values) (int, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	client := c.httpClient()
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, ErrNetwork
	}
	req.Header.Set("User-Agent", appName)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, transportError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}
	if err != nil {
		return 0, nil, transportError(err)
	}
	if len(data) > maxResponse {
		return 0, nil, errResponse
	}
	return resp.StatusCode, data, nil
}

// Discard the URL, proxy credentials and any untrusted error text.
func transportError(err error) error {
	if errors.Is(err, providerhttp.ErrProxy) {
		return providerhttp.ErrProxy
	}
	return ErrNetwork
}
