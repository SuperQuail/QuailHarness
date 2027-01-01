package providerhttp

import (
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
)

// A disabled manual proxy has an empty server. The bypass list uses Windows
// host patterns, which differ from NO_PROXY's domain suffixes.
type manualProxy struct{ server, bypass string }

// Keep the system lookup separate so bypasses never even read proxy settings.
func resolve(u *url.URL, system func() (manualProxy, error)) (*url.URL, error) {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip, _ := netip.ParseAddr(host)
	if host == "localhost" || ip.IsLoopback() {
		return nil, nil
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	// Windows environment names are case insensitive. NO_PROXY also applies
	// when the proxy itself comes solely from Windows.
	for item := range strings.SplitSeq(os.Getenv("NO_PROXY"), ",") {
		if matchBypass(item, host, ip, port, true) {
			return nil, nil
		}
	}
	if server := os.Getenv(strings.ToUpper(u.Scheme) + "_PROXY"); server != "" {
		if u.Scheme == "http" && os.Getenv("REQUEST_METHOD") != "" {
			return nil, ErrProxy // Do not trust CGI's incoming Proxy header.
		}
		return proxyURL(server)
	}
	cfg, err := system()
	if err != nil {
		return nil, ErrProxy
	}
	if cfg.server == "" {
		return nil, nil
	}
	for _, item := range strings.FieldsFunc(cfg.bypass, separator) {
		if scheme, rest, ok := strings.Cut(item, "://"); ok {
			if !strings.EqualFold(scheme, u.Scheme) {
				continue
			}
			item = rest
		}
		if matchBypass(item, host, ip, port, false) {
			return nil, nil
		}
	}
	// An unqualified server applies to both HTTP and HTTPS. In a per-protocol
	// list the left hand side describes the destination, not the proxy's TLS.
	var fallback string
	for _, field := range strings.FieldsFunc(cfg.server, separator) {
		protocol, server, named := strings.Cut(field, "=")
		switch {
		case !named:
			if fallback == "" {
				fallback = field
			}
		case strings.EqualFold(protocol, u.Scheme):
			return proxyURL(server)
		case strings.EqualFold(protocol, "socks") && fallback == "":
			fallback = "socks5://" + server
		}
	}
	if fallback == "" {
		return nil, nil // No proxy configured for this protocol.
	}
	return proxyURL(fallback)
}

func separator(r rune) bool { return r == ';' || r == ',' || r == ' ' || r == '\t' }

func proxyURL(server string) (*url.URL, error) {
	server = strings.TrimSpace(server)
	if !strings.Contains(server, "://") {
		server = "http://" + server
	}
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, ErrProxy
	}
	if u.Port() != "" {
		if n, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || n == 0 {
			return nil, ErrProxy
		}
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	default:
		return nil, ErrProxy
	}
}

func matchBypass(item, host string, ip netip.Addr, port string, env bool) bool {
	item = strings.ToLower(strings.TrimSpace(item))
	switch item {
	case "":
		return false
	case "*":
		return true
	case "<local>":
		return !env && !ip.IsValid() && !strings.Contains(host, ".")
	}
	if strings.Contains(item, "/") {
		prefix, err := netip.ParsePrefix(item)
		return err == nil && prefix.Contains(ip)
	}
	if h, p, err := net.SplitHostPort(item); err == nil {
		if port != p {
			return false
		}
		item = h
	}
	item = strings.TrimSuffix(item, ".")
	if addr, err := netip.ParseAddr(strings.Trim(item, "[]")); err == nil {
		return addr.Unmap() == ip.Unmap()
	}
	if !env {
		matches, _ := path.Match(item, host)
		return matches
	}
	if ip.IsValid() {
		return false
	}
	if strings.HasPrefix(item, "*.") {
		item = item[1:] // A leading dot excludes the apex domain.
	}
	if strings.HasPrefix(item, ".") {
		return strings.HasSuffix(host, item)
	}
	return host == item || strings.HasSuffix(host, "."+item)
}
