package config

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveClientIPFailClosedAndPreventsSpoofing(t *testing.T) {
	trusted := parseTrustedProxyCIDRs("")

	// Behind a trusted loopback reverse proxy, attacker prepends a fake IP.
	// Proxy appends the real client IP (203.0.113.9) on the right.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("X-Forwarded-For", "198.51.100.77, 203.0.113.9")
	if got := resolveClientIP(req, true, trusted); got != "203.0.113.9" {
		t.Fatalf("expected rightmost untrusted hop 203.0.113.9, got %q", got)
	}

	// Multiple trusted proxies in chain: skip trusted hops from right to left.
	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req2.RemoteAddr = "172.18.0.2:12345"
	req2.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.42, 10.0.0.5")
	if got := resolveClientIP(req2, true, trusted); got != "203.0.113.42" {
		t.Fatalf("expected 203.0.113.42 after skipping 10.0.0.5, got %q", got)
	}

	// Fail-closed: even with default CIDRs (no TRUSTED_PROXY_CIDRS env), an untrusted
	// direct public peer MUST NOT be able to spoof X-Forwarded-For.
	req3 := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req3.RemoteAddr = "1.2.3.4:5555"
	req3.Header.Set("X-Forwarded-For", "9.9.9.9")
	if got := resolveClientIP(req3, true, trusted); got != "1.2.3.4" {
		t.Fatalf("untrusted direct peer must not spoof XFF, got %q", got)
	}

	// TRUST_PROXY disabled always returns RemoteAddr host.
	if got := resolveClientIP(req, false, trusted); got != "127.0.0.1" {
		t.Fatalf("expected direct peer 127.0.0.1 when trustProxy=false, got %q", got)
	}

	// Multiple X-Forwarded-For header lines must be joined before right-to-left walk.
	multiLine := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	multiLine.RemoteAddr = "127.0.0.1:43210"
	multiLine.Header.Add("X-Forwarded-For", "198.51.100.99")
	multiLine.Header.Add("X-Forwarded-For", "203.0.113.55")
	if got := resolveClientIP(multiLine, true, trusted); got != "203.0.113.55" {
		t.Fatalf("expected rightmost IP from multi-line XFF, got %q", got)
	}
}

func TestResolveRequestOriginFailClosed(t *testing.T) {
	trusted := parseTrustedProxyCIDRs("")

	// Trusted proxy setting X-Forwarded-Proto: https.
	req := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", nil)
	req.RemoteAddr = "172.18.0.2:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	if got := resolveRequestOrigin(req, true, trusted); got != "https://blog.example" {
		t.Fatalf("expected https origin from trusted proxy, got %q", got)
	}

	// Untrusted direct peer must NOT spoof X-Forwarded-Proto.
	untrusted := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", nil)
	untrusted.RemoteAddr = "203.0.113.5:5555"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := resolveRequestOrigin(untrusted, true, trusted); got != "http://blog.example" {
		t.Fatalf("untrusted peer must not spoof scheme, got %q", got)
	}

	// Invalid scheme value is ignored.
	bad := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", nil)
	bad.RemoteAddr = "127.0.0.1:4321"
	bad.Header.Set("X-Forwarded-Proto", "javascript")
	if got := resolveRequestOrigin(bad, true, trusted); got != "http://blog.example" {
		t.Fatalf("invalid X-Forwarded-Proto must be ignored, got %q", got)
	}

	// Multi-hop header takes the rightmost valid scheme appended by the nearest
	// trusted proxy so a client cannot spoof the leftmost entry.
	multi := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", nil)
	multi.RemoteAddr = "127.0.0.1:4321"
	multi.Header.Add("X-Forwarded-Proto", "http")
	multi.Header.Add("X-Forwarded-Proto", "https")
	if got := resolveRequestOrigin(multi, true, trusted); got != "https://blog.example" {
		t.Fatalf("expected rightmost https scheme from multi-line XFP, got %q", got)
	}

	spoofed := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", nil)
	spoofed.RemoteAddr = "127.0.0.1:4321"
	spoofed.Header.Set("X-Forwarded-Proto", "https, http")
	if got := resolveRequestOrigin(spoofed, true, trusted); got != "http://blog.example" {
		t.Fatalf("expected rightmost http scheme ignoring spoofed leftmost https, got %q", got)
	}

	// Malformed Host header falls back to localhost.
	badHost := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", nil)
	badHost.RemoteAddr = "127.0.0.1:4321"
	badHost.Host = "evil.example/path"
	if got := resolveRequestOrigin(badHost, true, trusted); got != "http://localhost" {
		t.Fatalf("expected malformed Host fallback to localhost, got %q", got)
	}

	// Disabled TRUST_PROXY ignores X-Forwarded-Proto even from loopback.
	if got := resolveRequestOrigin(req, false, trusted); got != "http://blog.example" {
		t.Fatalf("expected http when trustProxy=false, got %q", got)
	}
}
