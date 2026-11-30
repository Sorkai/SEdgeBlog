package updaterhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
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
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return &Registry{Repository: repository, Username: username, Password: password, HTTP: client}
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
	stable := []string{}
	endpoint := "https://" + host + "/v2/" + path + "/tags/list"
	const maxPages = 20
	for page := 0; page < maxPages && endpoint != ""; page++ {
		body, nextLink, err := r.get(ctx, endpoint, path)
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
		endpoint = resolveNextLink(endpoint, host, nextLink)
	}
	sort.Slice(stable, func(i, j int) bool { return updater.CompareTags(stable[i], stable[j]) > 0 })
	return stable, nil
}

func (r *Registry) get(ctx context.Context, endpoint, path string) ([]byte, string, error) {
	for attempt := 0; attempt < 2; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, "", err
		}
		if token := r.cachedToken(path); token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := r.HTTP.Do(request)
		if err != nil {
			return nil, "", errors.New("registry unavailable")
		}
		if response.StatusCode == http.StatusUnauthorized && attempt == 0 {
			challenge := response.Header.Get("Www-Authenticate")
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<16))
			_ = response.Body.Close()
			if err = r.authenticate(ctx, challenge, path); err != nil {
				return nil, "", err
			}
			continue
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<16))
			return nil, "", fmt.Errorf("registry answered HTTP %d", response.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return nil, "", errors.New("registry response unreadable")
		}
		return body, response.Header.Get("Link"), nil
	}
	return nil, "", errors.New("registry authentication failed")
}

func resolveNextLink(current, allowedHost, header string) string {
	if header == "" {
		return ""
	}
	for _, entry := range strings.Split(header, ",") {
		parts := strings.Split(entry, ";")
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
		if resolved.Scheme != "https" || resolved.Host != allowedHost {
			return ""
		}
		return resolved.String()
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

func (r *Registry) authenticate(ctx context.Context, challenge, path string) error {
	scheme, params, err := parseChallenge(challenge)
	if err != nil {
		return err
	}
	if !strings.EqualFold(scheme, "Bearer") {
		return errors.New("registry requires unsupported authentication")
	}
	realm := params["realm"]
	if !strings.HasPrefix(realm, "https://") {
		return errors.New("registry token realm must be HTTPS")
	}
	target, err := url.Parse(realm)
	if err != nil {
		return errors.New("registry token realm invalid")
	}
	query := target.Query()
	if service := params["service"]; service != "" {
		query.Set("service", service)
	}
	scope := params["scope"]
	if scope == "" {
		scope = "repository:" + path + ":pull"
	}
	query.Set("scope", scope)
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
	r.mu.Lock()
	r.token, r.tokenScope, r.tokenUntil = value, path, time.Now().Add(ttl-time.Minute)
	r.mu.Unlock()
	return nil
}

func parseChallenge(raw string) (string, map[string]string, error) {
	parts := strings.SplitN(strings.TrimSpace(raw), " ", 2)
	if len(parts) != 2 {
		return "", nil, errors.New("registry challenge invalid")
	}
	params := map[string]string{}
	for _, entry := range strings.Split(parts[1], ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok {
			continue
		}
		params[strings.ToLower(strings.TrimSpace(key))] = strings.Trim(strings.TrimSpace(value), `"`)
	}
	return parts[0], params, nil
}

func splitRepository(repository string) (host, path string, err error) {
	host, path, ok := strings.Cut(repository, "/")
	if !ok || host == "" || path == "" {
		return "", "", errors.New("invalid image repository")
	}
	return host, path, nil
}
