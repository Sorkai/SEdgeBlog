package updaterhost

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseChallengeReadsBearerParameters(t *testing.T) {
	scheme, params, err := parseChallenge(`Bearer realm="https://registry.example/token",service="registry",scope="repository:a/b:pull"`)
	if err != nil {
		t.Fatalf("parseChallenge: %v", err)
	}
	if scheme != "Bearer" {
		t.Fatalf("scheme = %q", scheme)
	}
	if params["realm"] != "https://registry.example/token" || params["service"] != "registry" || params["scope"] != "repository:a/b:pull" {
		t.Fatalf("params = %+v", params)
	}
	if _, _, err := parseChallenge("Bearer"); err == nil {
		t.Fatal("a challenge without parameters was accepted")
	}
}

func TestSplitRepositoryRequiresHostAndPath(t *testing.T) {
	host, path, err := splitRepository("docker.cnb.cool/sorkai/sedgeblog/sedge-core")
	if err != nil || host != "docker.cnb.cool" || path != "sorkai/sedgeblog/sedge-core" {
		t.Fatalf("splitRepository = %q, %q, %v", host, path, err)
	}
	for _, value := range []string{"", "registry", "/image"} {
		if _, _, err := splitRepository(value); err == nil {
			t.Errorf("splitRepository(%q) accepted an invalid reference", value)
		}
	}
}

func TestRegistryTagsFiltersAndSortsStableVersions(t *testing.T) {
	var tokenRequests int
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			tokenRequests++
			if user, _, ok := r.BasicAuth(); !ok || user != "bot" {
				t.Errorf("token request lost basic auth: %v", r.Header.Get("Authorization"))
			}
			if r.URL.Query().Get("scope") != "repository:sedgeblog/sedge-core:pull" {
				t.Errorf("scope = %q", r.URL.Query().Get("scope"))
			}
			json.NewEncoder(w).Encode(map[string]any{"token": "t0ken", "expires_in": 300})
		case strings.HasSuffix(r.URL.Path, "/tags/list"):
			if r.Header.Get("Authorization") != "Bearer t0ken" {
				w.Header().Set("Www-Authenticate", `Bearer realm="`+server.URL+`/token",service="registry",scope="repository:sedgeblog/sedge-core:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"tags": []string{
				"v1.2.3", "latest", "v1.10.0", "v1.2", "sha-1a2b3c4d", "v2.0.0-rc.1", "v1.0.0",
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	registry := NewRegistry(strings.TrimPrefix(server.URL, "https://")+"/sedgeblog/sedge-core", "bot", "secret", server.Client())
	tags, err := registry.Tags(context.Background())
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}
	want := []string{"v1.10.0", "v1.2.3", "v1.0.0"}
	if strings.Join(tags, ",") != strings.Join(want, ",") {
		t.Fatalf("tags = %v, want %v", tags, want)
	}
	if tokenRequests != 1 {
		t.Fatalf("token requests = %d, want 1 (the second call must reuse the cached token)", tokenRequests)
	}
	if _, err := registry.Tags(context.Background()); err != nil {
		t.Fatalf("second Tags: %v", err)
	}
	if tokenRequests != 1 {
		t.Fatalf("token requests after reuse = %d, want 1", tokenRequests)
	}
}

func TestRegistryRefusesNonHTTPSRealm(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Www-Authenticate", `Bearer realm="http://insecure.example/token"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	registry := NewRegistry(strings.TrimPrefix(server.URL, "https://")+"/repo", "", "", server.Client())
	if _, err := registry.Tags(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("error = %v, want an HTTPS requirement", err)
	}
}

func TestRegistryTagsFollowsNextLinkPagination(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("last") == "" {
			w.Header().Set("Link", `</v2/sedgeblog/sedge-core/tags/list?n=2&last=v1.0.0>; rel="next"`)
			_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"v1.0.0", "latest"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tags": []string{"v1.2.0", "v1.1.0"}})
	}))
	defer server.Close()

	registry := NewRegistry(strings.TrimPrefix(server.URL, "https://")+"/sedgeblog/sedge-core", "", "", server.Client())
	tags, err := registry.Tags(context.Background())
	if err != nil {
		t.Fatalf("Tags: %v", err)
	}
	want := "v1.2.0,v1.1.0,v1.0.0"
	if strings.Join(tags, ",") != want {
		t.Fatalf("tags = %v, want %s", tags, want)
	}
}

func TestRegistryReportsHTTPFailure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()

	registry := NewRegistry(strings.TrimPrefix(server.URL, "https://")+"/repo", "", "", server.Client())
	if _, err := registry.Tags(context.Background()); err == nil {
		t.Fatal("a 500 answer was treated as success")
	}
}

func TestBackupCoreValidatesReceipt(t *testing.T) {
	digest := strings.Repeat("a", 64)
	handler := func(status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/internal/backup" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			if r.Header.Get("X-Sedge-Updater-Token") != "shared" {
				t.Errorf("token header = %q", r.Header.Get("X-Sedge-Updater-Token"))
			}
			w.WriteHeader(status)
			w.Write([]byte(body))
		}))
	}

	ok := handler(http.StatusOK, `{"data":{"path":"/data/backups/b.sqlite","sha256":"`+digest+`","size":42}}`)
	defer ok.Close()
	if _, err := backupCore(context.Background(), ok.URL, ""); err == nil {
		t.Fatal("an empty token was accepted")
	}
	receipt, err := backupCore(context.Background(), ok.URL, "shared")
	if err != nil {
		t.Fatalf("backupCore: %v", err)
	}
	if receipt.Path != "/data/backups/b.sqlite" || receipt.Size != 42 {
		t.Fatalf("receipt = %+v", receipt)
	}

	bad := []struct {
		name   string
		status int
		body   string
	}{
		{"http error", http.StatusInternalServerError, ""},
		{"short digest", http.StatusOK, `{"data":{"path":"/data/b.sqlite","sha256":"abc","size":1}}`},
		{"relative path", http.StatusOK, `{"data":{"path":"data/b.sqlite","sha256":"` + digest + `","size":1}}`},
		{"zero size", http.StatusOK, `{"data":{"path":"/data/b.sqlite","sha256":"` + digest + `","size":0}}`},
		{"not json", http.StatusOK, `<html>`},
	}
	for _, c := range bad {
		server := handler(c.status, c.body)
		if _, err := backupCore(context.Background(), server.URL, "shared"); err == nil {
			t.Errorf("%s: invalid receipt accepted", c.name)
		}
		server.Close()
	}
}

func TestWaitHealthyAcceptsOnlyHTTP200(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ok.Close()
	if err := waitHealthy(context.Background(), ok.URL+"/health", 3*time.Second); err != nil {
		t.Fatalf("waitHealthy: %v", err)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer broken.Close()
	start := time.Now()
	if err := waitHealthy(context.Background(), broken.URL+"/health", 10*time.Millisecond); err == nil {
		t.Fatal("a 503 was accepted as healthy")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("waitHealthy waited %s past its deadline", elapsed)
	}
}

func TestReadHealthVersionParsesVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"ok","version":"v1.2.3"}`))
	}))
	defer server.Close()
	version, err := readHealthVersion(context.Background(), server.URL+"/health")
	if err != nil || version != "v1.2.3" {
		t.Fatalf("version = %q, err = %v", version, err)
	}
}

func TestReadCoreTokenRequiresSixtyFourCharactersAndRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "core-token")
	if got := readCoreToken(tokenFile); got != "" {
		t.Fatalf("missing token = %q", got)
	}
	if err := writeFile(t, dir, "core-token", "short\n"); err != nil {
		t.Fatal(err)
	}
	if got := readCoreToken(tokenFile); got != "" {
		t.Fatalf("short token = %q, want empty", got)
	}
	if err := writeFile(t, dir, "core-token", strings.Repeat("b", 64)+"\n"); err != nil {
		t.Fatal(err)
	}
	if got := readCoreToken(tokenFile); got != strings.Repeat("b", 64) {
		t.Fatalf("token = %q", got)
	}
	// Symlink attack must be rejected by O_NOFOLLOW.
	linkPath := filepath.Join(dir, "sym-token")
	if err := os.Symlink(tokenFile, linkPath); err != nil {
		t.Fatal(err)
	}
	if got := readCoreToken(linkPath); got != "" {
		t.Fatalf("symlink token accepted: %q", got)
	}
}

func TestParseChallengeSupportsQuotedCommas(t *testing.T) {
	scheme, params, err := parseChallenge(`Bearer realm="https://registry.example/token",service="registry",scope="repository:a/b:pull,push"`)
	if err != nil {
		t.Fatalf("parseChallenge: %v", err)
	}
	if scheme != "Bearer" || params["scope"] != "repository:a/b:pull,push" {
		t.Fatalf("unexpected params: %s %+v", scheme, params)
	}
}

func TestRegistryBlocksHTTPRedirects(t *testing.T) {
	redirected := false
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer server.Close()
	registry := NewRegistry(strings.TrimPrefix(server.URL, "https://")+"/repo", "", "", server.Client())
	if _, err := registry.Tags(context.Background()); err == nil {
		t.Fatal("expected redirect to be rejected")
	}
	if redirected {
		t.Fatal("client followed HTTP redirect")
	}
}

func TestRegistryCachesShortTTLTokenAndRejectsUserinfoAndPrivateDial(t *testing.T) {
	tokenHits := 0
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			tokenHits++
			_, _ = w.Write([]byte(`{"token":"short-ttl-tok","expires_in":60}`))
		case r.URL.Path == "/v2/repo/tags/list" && r.URL.Query().Get("page") == "2":
			if r.Header.Get("Authorization") != "Bearer short-ttl-tok" {
				w.Header().Set("Www-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg",scope="repository:repo:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"tags":["v1.1.0"]}`))
		case r.URL.Path == "/v2/repo/tags/list":
			if r.Header.Get("Authorization") != "Bearer short-ttl-tok" {
				w.Header().Set("Www-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg",scope="repository:repo:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Link", `</v2/repo/tags/list?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`{"tags":["v1.0.0"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	reg := NewRegistry(strings.TrimPrefix(srv.URL, "https://")+"/repo", "", "", srv.Client())
	tags, err := reg.Tags(context.Background())
	if err != nil {
		t.Fatalf("Tags failed: %v", err)
	}
	if len(tags) != 2 || tokenHits != 1 {
		t.Fatalf("expected 2 tags with 1 cached token hit, got tags=%v tokenHits=%d", tags, tokenHits)
	}

	// Userinfo in realm must be rejected.
	if err := reg.authenticateParams(context.Background(), map[string]string{"realm": "https://user:pass@registry.example/token"}, "repo", "registry.example"); err == nil {
		t.Fatal("realm with userinfo must be rejected")
	}

	// A realm on another host must never receive registry credentials.
	if err := reg.authenticateParams(context.Background(), map[string]string{"realm": "https://attacker.example/token"}, "repo", "registry.example"); err == nil {
		t.Fatal("realm on a foreign host must be rejected")
	}

	// The same host stays acceptable: a realm on the registry's own host must
	// still reach the token endpoint.
	if err := reg.authenticateParams(context.Background(), map[string]string{"realm": srv.URL + "/token"}, "repo", srv.Listener.Addr().String()); err != nil {
		t.Fatalf("realm on the registry host must stay accepted, got %v", err)
	}

	// Default production Registry client must block dialing loopback/private IPs.
	prodReg := NewRegistry("127.0.0.1:5000/repo", "", "", nil)
	if _, err := prodReg.Tags(context.Background()); err == nil {
		t.Fatal("default production registry client must block dialing loopback")
	}
}

func TestRegistryBlocksCGNATAndZeroNetAndValidatesNextLink(t *testing.T) {
	for _, raw := range []string{"100.64.0.1", "100.100.100.200", "0.0.0.0", "0.1.2.3"} {
		if !isBlockedRegistryIP(net.ParseIP(raw)) {
			t.Errorf("expected %s to be blocked by isBlockedRegistryIP", raw)
		}
	}
	if isBlockedRegistryIP(net.ParseIP("1.1.1.1")) {
		t.Error("public IP 1.1.1.1 must not be blocked")
	}
	current := "https://docker.cnb.cool/v2/org/repo/tags/list?n=100"
	if got := resolveNextLink(current, "DOCKER.CNB.COOL", "org/repo", []string{`</v2/org/repo/tags/list?last=v1.0.0>; rel="next"`}); got == "" {
		t.Error("expected case-insensitive host match for valid next link")
	}
	for _, bad := range []string{
		`<https://user:pass@docker.cnb.cool/v2/org/repo/tags/list>; rel="next"`,
		`</v2/other/repo/tags/list>; rel="next"`,
		`</v2/org/repo/../other/tags/list>; rel="next"`,
	} {
		if got := resolveNextLink(current, "docker.cnb.cool", "org/repo", []string{bad}); got != "" {
			t.Errorf("expected next link %q to be rejected, got %q", bad, got)
		}
	}
}

func writeFile(t *testing.T, dir, name, body string) error {
	t.Helper()
	return os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
}
