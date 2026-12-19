package updaterhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

// Registry is the minimal Docker Registry v2 client the sidecar needs: list
// tags, keep only stable versions, exchange a Bearer challenge. It never pulls
// blobs; the Docker daemon does that with `docker pull`.
type Registry struct {
	Repository string
	Username   string
	Password   string
	HTTP       *http.Client
	mu         sync.Mutex
	token      string
	tokenScope string
	tokenUntil time.Time
}

func NewRegistry(repository, username, password string, client *http.Client) *Registry {
	if client == nil {
		dialer := &net.Dialer{
			Timeout: 20 * time.Second,
			Control: func(_ string, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				if isBlockedRegistryIP(net.ParseIP(host)) {
					return errors.New("registry endpoint resolves to a blocked internal address")
				}
				return nil
			},
		}
		client = &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				DialContext:           dialer.DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 20 * time.Second,
			},
		}
	}
	if client.CheckRedirect == nil {
		cloned := *client
		cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &cloned
	}
	return &Registry{Repository: repository, Username: username, Password: password, HTTP: client}
}

var blockedRegistryCIDRs = func() []*net.IPNet {
	raw := []string{"100.64.0.0/10", "0.0.0.0/8"}
	out := make([]*net.IPNet, 0, len(raw))
	for _, s := range raw {
		if _, n, err := net.ParseCIDR(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}()

func isBlockedRegistryIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, cidr := range blockedRegistryCIDRs {
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

type tagsResponse struct {
	Tags []string `json:"tags"`
}

// Tags returns every stable tag the registry advertises, newest first.
// It follows Registry v2 Link pagination up to a safe page cap.
func (r *Registry) Tags(ctx context.Context) ([]string, error) {
	host, path, err := splitRepository(r.Repository)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	visited := map[string]bool{}
	stable := []string{}
	endpoint := "https://" + host + "/v2/" + path + "/tags/list?n=1000"
	const maxPages = 20
	for page := 0; page < maxPages && endpoint != ""; page++ {
		if visited[endpoint] {
			slog.Warn("registry pagination loop detected", "endpoint", endpoint)
			endpoint = ""
			break
		}
		visited[endpoint] = true
		body, nextLink, err := r.get(ctx, endpoint, path, host)
		if err != nil {
			return nil, err
		}
		var parsed tagsResponse
		if json.Unmarshal(body, &parsed) != nil {
			return nil, errors.New("registry tags response invalid")
		}
		for _, tag := range parsed.Tags {
			if updater.StableTag(tag) && !seen[tag] {
				seen[tag] = true
				stable = append(stable, tag)
			}
		}
		endpoint = resolveNextLink(endpoint, host, path, nextLink)
	}
	if endpoint != "" {
		slog.Warn("registry tags pagination truncated at page cap", "maxPages", maxPages, "repository", r.Repository)
	}
	sort.Slice(stable, func(i, j int) bool { return updater.CompareTags(stable[i], stable[j]) > 0 })
	return stable, nil
}

func (r *Registry) get(ctx context.Context, endpoint, path, allowedHost string) ([]byte, []string, error) {
	for attempt := 0; attempt < 2; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, nil, err
		}
		if token := r.cachedToken(path); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := r.HTTP.Do(request)
		if err != nil {
			return nil, nil, errors.New("registry unavailable")
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			challenges := response.Header.Values("Www-Authenticate")
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<16))
			_ = response.Body.Close()
			if err = r.authenticateAny(ctx, challenges, path, allowedHost); err != nil {
				return nil, nil, err
			}
			continue
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<16))
			return nil, nil, fmt.Errorf("registry answered HTTP %d", response.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return nil, nil, errors.New("registry response unreadable")
		}
		return body, response.Header.Values("Link"), nil
	}
	return nil, nil, errors.New("registry authentication failed")
}

func resolveNextLink(current, allowedHost, path string, headers []string) string {
	for _, header := range headers {
		for _, entry := range splitOutsideQuotes(header, ',') {
			parts := splitOutsideQuotes(entry, ';')
			if len(parts) < 2 {
				continue
			}
			isNext := false
			for _, p := range parts[1:] {
				if strings.EqualFold(strings.TrimSpace(p), `rel="next"`) || strings.EqualFold(strings.TrimSpace(p), "rel=next") {
					isNext = true
					break
				}
			}
			if !isNext {
				continue
			}
			raw := strings.TrimSpace(parts[0])
			if !strings.HasPrefix(raw, "<") || !strings.HasSuffix(raw, ">") {
				continue
			}
			ref, err := url.Parse(raw[1 : len(raw)-1])
			if err != nil {
				continue
			}
			base, err := url.Parse(current)
			if err != nil {
				continue
			}
			resolved := base.ResolveReference(ref)
			if resolved.Scheme != "https" || !strings.EqualFold(resolved.Host, allowedHost) || resolved.User != nil {
				return ""
			}
			expectedPrefix := "/v2/" + path + "/"
			if !strings.HasPrefix(resolved.Path, expectedPrefix) || strings.Contains(resolved.Path, "..") {
				return ""
			}
			return resolved.String()
		}
	}
	return ""
}

func (r *Registry) cachedToken(path string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.token == "" || r.tokenScope != path || time.Now().After(r.tokenUntil) {
		return ""
	}
	return r.token
}

func (r *Registry) authenticateAny(ctx context.Context, challenges []string, path, allowedHost string) error {
	var lastErr error
	for _, header := range challenges {
		scheme, params, err := parseChallenge(header)
		if err != nil {
			lastErr = err
			continue
		}
		if strings.EqualFold(scheme, "Bearer") {
			return r.authenticateParams(ctx, params, path, allowedHost)
		}
		lastErr = errors.New("registry requires unsupported authentication")
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("registry challenge invalid")
}

func (r *Registry) authenticateParams(ctx context.Context, params map[string]string, path, allowedHost string) error {
	realm := params["realm"]
	if !strings.HasPrefix(realm, "https://") {
		return errors.New("registry token realm must be HTTPS")
	}
	target, err := url.Parse(realm)
	if err != nil || target.Scheme != "https" || target.User != nil || target.Hostname() == "" {
		return errors.New("registry token realm invalid")
	}
	// The realm decides where registry credentials are sent, so it must stay on
	// the registry host that issued the challenge. A compromised registry, a
	// hijacked DNS answer or a poisoned proxy could otherwise point the realm at
	// an attacker host and collect the BasicAuth pair. Pagination already pins
	// the host this way; the token realm needs the same constraint.
	if !strings.EqualFold(target.Host, allowedHost) {
		return errors.New("registry token realm host mismatch")
	}
	query := target.Query()
	if service := params["service"]; service != "" {
		query.Set("service", service)
	}
	// Always pin scope to read-only pull for this repository instead of
	// trusting an arbitrary scope echoed by an untrusted challenge.
	query.Set("scope", "repository:"+path+":pull")
	target.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	if r.Username != "" {
		request.SetBasicAuth(r.Username, r.Password)
	}
	response, err := r.HTTP.Do(request)
	if err != nil {
		return errors.New("registry token endpoint unavailable")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || response.StatusCode != http.StatusOK {
		return errors.New("registry token rejected")
	}
	var token struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if json.Unmarshal(body, &token) != nil {
		return errors.New("registry token response invalid")
	}
	value := token.Token
	if value == "" {
		value = token.AccessToken
	}
	if value == "" || len(value) > 8192 {
		return errors.New("registry token missing")
	}
	ttl := time.Duration(token.ExpiresIn) * time.Second
	if ttl <= 0 || ttl > time.Hour {
		ttl = 5 * time.Minute
	}
	margin := time.Minute
	if ttl <= 2*time.Minute {
		margin = ttl / 5
	}
	if margin < time.Second {
		margin = 0
	}
	r.mu.Lock()
	r.token, r.tokenScope, r.tokenUntil = value, path, time.Now().Add(ttl-margin)
	r.mu.Unlock()
	return nil
}

func parseChallenge(raw string) (string, map[string]string, error) {
	parts := strings.SplitN(strings.TrimSpace(raw), " ", 2)
	if len(parts) != 2 {
		return "", nil, errors.New("registry challenge invalid")
	}
	params := map[string]string{}
	for _, entry := range splitOutsideQuotes(parts[1], ',') {
		key, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok {
			continue
		}
		params[strings.ToLower(strings.TrimSpace(key))] = strings.Trim(strings.TrimSpace(value), `"`)
	}
	return parts[0], params, nil
}

func splitOutsideQuotes(input string, sep byte) []string {
	var out []string
	inQuotes := false
	escaped := false
	inAngle := false
	start := 0
	for i := 0; i < len(input); i++ {
		c := input[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if !inQuotes {
			if c == '<' {
				inAngle = true
			} else if c == '>' {
				inAngle = false
			} else if c == sep && !inAngle {
				out = append(out, input[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, input[start:])
	return out
}

func splitRepository(repository string) (host, path string, err error) {
	host, path, ok := strings.Cut(repository, "/")
	if !ok || host == "" || path == "" {
		return "", "", errors.New("invalid image repository")
	}
	return host, path, nil
}
