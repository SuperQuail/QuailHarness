// Package sshtarget defines the target format shared by catalog, host and transport.
package sshtarget

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The node key includes the four-byte ssh: prefix and fits in 256 bytes.
var alias = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,251}$")

func Alias(host string) bool { return alias.MatchString(host) }

var username = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
var label = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_-]{0,61}[A-Za-z0-9])?$`)

// Direct returns the canonical display and catalog address, or an empty
// string for malformed input. A direct address is never an OpenSSH alias.
func Direct(host, user string, port int) string {
	if !username.MatchString(user) || port < 1 || port > 65535 || len(host) > 253 {
		return ""
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") && strings.Contains(host, ":") {
		host = host[1 : len(host)-1]
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return ""
		}
		host = ip.Unmap().String()
	} else {
		if strings.Trim(host, "0123456789.") == "" {
			return ""
		}
		for part := range strings.SplitSeq(host, ".") {
			if !label.MatchString(part) {
				return ""
			}
		}
		host = strings.ToLower(host)
	}
	return user + "@" + net.JoinHostPort(host, strconv.Itoa(port))
}

func ParseDirect(target string) (user, address string, ok bool) {
	user, address, ok = strings.Cut(target, "@")
	if !ok {
		return "", "", false
	}
	host, port, err := net.SplitHostPort(address)
	n, parseErr := strconv.Atoi(port)
	if err != nil || parseErr != nil || Direct(host, user, n) != target {
		return "", "", false
	}
	return user, address, true
}

func Valid(target string) bool {
	_, _, direct := ParseDirect(target)
	return direct || Alias(target)
}

func Node(host string) string {
	if _, _, direct := ParseDirect(host); direct {
		// Preserve case-sensitive account names and fit even long DNS names.
		id := sha256.Sum256([]byte(host))
		return "ssh:direct:" + hex.EncodeToString(id[:])
	}
	return "ssh:" + strings.ToLower(host)
}
func Identifier(s string) bool {
	return len(s) <= 256 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}
func Root(root string) bool {
	if !path.IsAbs(root) || root == "/" || len(root) > 4096 || !utf8.ValidString(root) || strings.Contains(root, "\\") || strings.IndexFunc(root, unicode.IsControl) >= 0 || path.Clean(root) != root {
		return false
	}
	key := strings.ToLower(root) + "/"
	return !strings.Contains(key, "/.git/") && !strings.Contains(key, "/.agents/worktrees/")
}
