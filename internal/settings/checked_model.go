package settings

import (
	"net/http"
	"time"

	"github.com/superquail/quailharness/internal/providerhttp"
)

type checkedTransport struct {
	base  http.RoundTripper
	check func() error
}

func (t checkedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.check(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return t.base.RoundTrip(req)
}

// CheckedModelClient checks the current destination grant for each attempt.
func CheckedModelClient(check func() error) *http.Client {
	c := providerhttp.NewClient(2 * time.Minute)
	if check != nil {
		c.Transport = checkedTransport{base: c.Transport, check: check}
	}
	return c
}
