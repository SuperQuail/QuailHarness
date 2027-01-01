package sshtarget

import (
	"strings"
	"testing"
)

func TestDirect(t *testing.T) {
	for _, host := range []string{"-option", "user@host", "host:22", "ssh://host", "host/path", "two words", "127.0.0.999", "::bad::ip", "[host]", "host..example", strings.Repeat("a", 64)} {
		if Direct(host, "dev", 22) != "" {
			t.Errorf("accepted invalid host %q", host)
		}
	}
	for _, user := range []string{"", "a@b", "-user", "u:secret", "hello\n", "a b"} {
		if Direct("example.com", user, 22) != "" {
			t.Errorf("accepted malformed username %q", user)
		}
	}
	if Direct("host", "user", 0) != "" || Direct("host", "user", 65536) != "" || Valid("user@HOST:22") || Valid("user@host:022") {
		t.Fatal("invalid or noncanonical endpoint")
	}
	canonical := Direct("SERVER.Example", "Dev", 22)
	if canonical != "Dev@server.example:22" || Direct("2001:0db8::1", "Dev", 2222) != "Dev@[2001:db8::1]:2222" {
		t.Fatal("incorrect normalization")
	}
	seen := map[string]bool{Node("server.example"): true}
	for _, endpoint := range []string{canonical, "dev@server.example:22", "Dev@server.example:2222", "Dev@[2001:db8::1]:2222", "dev@127.0.0.1:65535"} {
		user, addr, ok := ParseDirect(endpoint)
		node := Node(endpoint)
		if !ok || user+"@"+addr != endpoint || !Valid(endpoint) || Alias(endpoint) || !Identifier(node) || seen[node] {
			t.Fatalf("endpoint not isolated: %q", endpoint)
		}
		seen[node] = true
	}
}
