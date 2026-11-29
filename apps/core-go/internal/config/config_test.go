package config

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestMaintenanceUsesCompletePresetDespiteBrokenResourceInputs(t *testing.T) {
	for _, name := range []string{"SEDGE_TARGETS_FILE", "NODE_ENV", "PORT", "HOST", "SEDGE_SMTP_HOST", "SNAPSHOT_INTERVAL_SECONDS"} {
		t.Setenv(name, "")
	}
	t.Setenv("SEDGE_RESOURCES_FILE", filepath.Join(t.TempDir(), "missing.yaml"))
	t.Setenv("SEDGE_MEMORY_BUDGET", "1MiB")
	if _, err := Load(); err == nil {
		t.Fatal("ordinary startup ignored invalid resource configuration")
	}
	c, err := LoadMaintenance()
	if err != nil || c.Resources.Profile != "compact" {
		t.Fatal("maintenance configuration unavailable", err)
	}
	if err := c.Resources.Validate(false); err != nil {
		t.Fatal("inconsistent maintenance preset", err)
	}
}

func TestDatabaseOverrideSeparatesSecretsAndData(t *testing.T) {
	t.Setenv("SEDGE_DATA_DIR", "")
	t.Setenv("SEDGE_STORAGE_SECRETS_FILE", "")
	t.Setenv("SEDGE_ASSET_ROOT", "")
	t.Setenv("SEDGE_THEME_ROOT", "")
	var c Config
	path := filepath.Join(t.TempDir(), "data", "blog.sqlite")
	if e := c.SetPaths(path, ""); e != nil {
		t.Fatal(e)
	}
	if c.HTTP.DataDir != filepath.Dir(path) || c.HTTP.Assets.Root != filepath.Join(filepath.Dir(path), "assets") {
		t.Fatalf("paths %+v", c.HTTP)
	}
	if filepath.Clean(c.HTTP.Storage.SecretsFile) != filepath.Join(filepath.Dir(filepath.Dir(path)), "keys", "storage-secrets.json") {
		t.Fatal("credentials stored inside data")
	}
}
func TestClientIPUsesSocketUnlessProxyExplicitlyTrusted(t *testing.T) {
	for _, name := range []string{"SEDGE_RESOURCES_FILE", "SEDGE_TARGETS_FILE", "NODE_ENV", "PORT", "HOST", "TRUSTED_PROXY_CIDRS"} {
		t.Setenv(name, "")
	}
	t.Setenv("TRUST_PROXY", "")
	c, e := Load()
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "http://localhost/", nil)
	r.RemoteAddr = "203.0.113.8:12345"
	r.Header.Set("X-Forwarded-For", "198.51.100.9")
	if c.HTTP.ClientIP(r) != "203.0.113.8" {
		t.Fatal("untrusted forwarded header used")
	}
	// Fail-closed: TRUST_PROXY=1 without TRUSTED_PROXY_CIDRS must still reject XFF from an untrusted public peer.
	t.Setenv("TRUST_PROXY", "1")
	if got := c.HTTP.ClientIP(r); got != "203.0.113.8" {
		t.Fatalf("untrusted public peer spoofed XFF: got %q", got)
	}
	// Trusted loopback reverse proxy honors XFF.
	r.RemoteAddr = "127.0.0.1:12345"
	if got := c.HTTP.ClientIP(r); got != "198.51.100.9" {
		t.Fatalf("trusted loopback proxy address ignored: got %q", got)
	}
	// Explicit TRUSTED_PROXY_CIDRS allows a designated external proxy peer.
	t.Setenv("TRUSTED_PROXY_CIDRS", "203.0.113.8/32")
	r.RemoteAddr = "203.0.113.8:12345"
	if got := c.HTTP.ClientIP(r); got != "198.51.100.9" {
		t.Fatalf("explicitly trusted proxy address ignored: got %q", got)
	}
}
