package providerhttp

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "REQUEST_METHOD"} {
		t.Setenv(key, "")
	}
}

func TestProxySelection(t *testing.T) {
	clearProxyEnv(t)
	const server = "127.0.0.1:8899"
	const proxy = "http://" + server
	const target = "https://auth.example.com/login"
	for _, tc := range []struct {
		name, target, server, bypass, noProxy, want string
	}{
		{"disabled", target, "", "", "", ""},
		{"manual", target, server, "", "", proxy},
		{"scheme list", target, "http=other:123;https=" + server, "", "", proxy},
		{"other scheme only", target, "http=" + server, "", "", ""},
		{"secure proxy", target, "https=https://proxy.example:443", "", "", "https://proxy.example:443"},
		{"socks fallback", target, "http=other:123;socks=" + server, "", "", "socks5://" + server},
		{"loopback name", "http://LOCALHOST.:3425/v1", server, "", "", ""},
		{"loopback ipv4", "http://127.0.0.42:11434", server, "", "", ""},
		{"loopback ipv6", "http://[::1]:3425", server, "", "", ""},
		{"loopback mapped", "https://[::ffff:127.0.0.1]", server, "", "", ""},
		{"local host name", "http://intranet", server, "<LOCAL>", "", ""},
		{"not local", target, server, "<local>;localhost", "", proxy},
		{"wildcard", target, server, "intranet;*.EXAMPLE.com:443", "", ""},
		{"scheme exception", target, server, "http://*.example.com", "", proxy},
		{"port mismatch", target, server, "*.example.com:8080", "", proxy},
		{"windows exact", target, server, "example.com", "", proxy},
		{"windows subnet", "http://192.168.3.1", server, "10.*;192.168.*", "", ""},
		{"env suffix", target, server, "", "another.net,example.com", ""},
		{"env suffix boundary", target, server, "", "ample.com", proxy},
		{"env subdomains only", "https://example.com", server, "", "*.example.com", proxy},
		{"env domain port", target, server, "", ".example.com:443", ""},
		{"env cidr", "https://10.0.2.1:8080", server, "", "10.0.0.0/8", ""},
		{"env ipv6", "https://[2001:db8::1]", server, "", "[2001:db8::1]:443", ""},
		{"env all", target, server, "", "*", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NO_PROXY", tc.noProxy)
			u, err := url.Parse(tc.target)
			if err != nil {
				t.Fatal(err)
			}
			got, err := resolve(u, func() (manualProxy, error) {
				return manualProxy{tc.server, tc.bypass}, nil
			})
			if err != nil || (got == nil) != (tc.want == "") || got != nil && got.String() != tc.want {
				t.Fatalf("proxy selection mismatch, expected %q, error %v", tc.want, err)
			}
		})
	}
}

func TestExplicitProxyAndBypassPrecedeWindows(t *testing.T) {
	clearProxyEnv(t)
	system := func() (manualProxy, error) { return manualProxy{}, errors.New("private system diagnostic") }
	t.Setenv("HTTPS_PROXY", "env.invalid:8000")
	u, _ := url.Parse("https://service.invalid")
	got, err := resolve(u, system)
	if err != nil || got == nil || got.Host != "env.invalid:8000" {
		t.Fatal("system lookup overrode explicit proxy")
	}
	t.Setenv("NO_PROXY", ".invalid")
	if got, err := resolve(u, system); err != nil || got != nil {
		t.Fatal("NO_PROXY was ignored")
	}
	t.Setenv("NO_PROXY", "")
	for _, value := range []string{"", "https://private@", "invalid://proxy", "localhost:99999", "http://local/private"} {
		t.Setenv("HTTPS_PROXY", value)
		if got, err := resolve(u, system); err != ErrProxy || got != nil {
			t.Fatal("unexpected fallback or leaked diagnostic")
		}
	}
	t.Setenv("HTTP_PROXY", "proxy.invalid:8000")
	t.Setenv("REQUEST_METHOD", "GET")
	u.Scheme = "http"
	if _, err := resolve(u, system); err != ErrProxy {
		t.Fatal("CGI must ignore client-controlled proxy")
	}
	custom := &http.Transport{}
	if Transport(custom) != custom || custom.Proxy != nil {
		t.Fatal("caller transport was replaced or changed")
	}
}
