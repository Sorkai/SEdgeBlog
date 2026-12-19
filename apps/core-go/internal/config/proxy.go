package config

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

var defaultTrustedProxyCIDRs = []string{
	"127.0.0.1/32",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
}

var (
	proxyCIDRMu     sync.RWMutex
	proxyCIDRRaw    string
	proxyCIDRCached []*net.IPNet
	proxyCIDRInit   bool
)

func getTrustedProxyCIDRs(raw string) []*net.IPNet {
	proxyCIDRMu.RLock()
	if proxyCIDRInit && proxyCIDRRaw == raw {
		cached := proxyCIDRCached
		proxyCIDRMu.RUnlock()
		return cached
	}
	proxyCIDRMu.RUnlock()

	parsed := parseTrustedProxyCIDRs(raw)
	proxyCIDRMu.Lock()
	proxyCIDRRaw = raw
	proxyCIDRCached = parsed
	proxyCIDRInit = true
	proxyCIDRMu.Unlock()
	return parsed
}

func parseTrustedProxyCIDRs(raw string) []*net.IPNet {
	items := defaultTrustedProxyCIDRs
	if strings.TrimSpace(raw) != "" {
		items = strings.Split(raw, ",")
	}
	out := make([]*net.IPNet, 0, len(items))
	for _, entry := range items {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			bits := 128
			if ip.To4() != nil {
				ip = ip.To4()
				bits = 32
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, cidr, err := net.ParseCIDR(entry)
		if err == nil && cidr != nil {
			out = append(out, cidr)
		}
	}
	return out
}

func ipInCIDRs(ip net.IP, cidrs []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, cidr := range cidrs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

func peerIPFromRemoteAddr(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		return strings.Trim(strings.TrimSpace(remoteAddr), "[]")
	}
	return strings.Trim(host, "[]")
}

// resolveClientIP extracts the client IP for rate limiting and audit events.
// When trustProxy is enabled, it fails closed on the direct TCP peer:
//   - X-Forwarded-For is ONLY honored if the direct peer belongs to trustedProxies
//     (defaulting to loopback + RFC1918 private ranges, or TRUSTED_PROXY_CIDRS).
//   - Hops are walked from right to left, skipping trustedProxies, so a client
//     cannot spoof the leftmost XFF entry to bypass rate limits.
func resolveClientIP(r *http.Request, trustProxy bool, trustedProxies []*net.IPNet) string {
	peerHost := peerIPFromRemoteAddr(r.RemoteAddr)
	if !trustProxy {
		return peerHost
	}
	peerIP := net.ParseIP(peerHost)
	if peerIP == nil || !ipInCIDRs(peerIP, trustedProxies) {
		if peerIP != nil {
			return peerIP.String()
		}
		return peerHost
	}
	xff := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if strings.TrimSpace(xff) == "" {
		return peerIP.String()
	}
	parts := strings.Split(xff, ",")
	var leftmostValid string
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		ip := net.ParseIP(candidate)
		if ip == nil {
			return "unknown"
		}
		leftmostValid = ip.String()
		if !ipInCIDRs(ip, trustedProxies) {
			return ip.String()
		}
	}
	if leftmostValid != "" {
		return leftmostValid
	}
	return "unknown"
}

// resolveRequestOrigin derives the externally visible origin (scheme://host)
// without trusting X-Forwarded-Proto from untrusted direct peers.
func resolveRequestOrigin(r *http.Request, trustProxy bool, trustedProxies []*net.IPNet) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if trustProxy {
		peerIP := net.ParseIP(peerIPFromRemoteAddr(r.RemoteAddr))
		if peerIP != nil && ipInCIDRs(peerIP, trustedProxies) {
			if raw := strings.Join(r.Header.Values("X-Forwarded-Proto"), ","); strings.TrimSpace(raw) != "" {
				parts := strings.Split(raw, ",")
				for i := len(parts) - 1; i >= 0; i-- {
					candidate := strings.ToLower(strings.TrimSpace(parts[i]))
					if candidate == "" {
						continue
					}
					if candidate == "http" || candidate == "https" {
						scheme = candidate
					}
					break
				}
			}
		}
	}
	host := r.Host
	if u, err := url.Parse("http://" + host); err != nil || host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Host != host {
		host = "localhost"
	}
	return scheme + "://" + host
}
