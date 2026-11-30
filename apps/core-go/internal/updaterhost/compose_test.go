package updaterhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleEnv = `# managed by the updater: only SEDGE_CORE_IMAGE is rewritten
SEDGE_ROOT=/opt/sedgeblog
SEDGE_CORE_IMAGE=registry/sedge-core:v1.0.0
SEDGE_CORE_MEMORY=1024MiB
SEDGE_AUTH_ORIGINS=https://admin.example.com
`

func TestReplaceImageTouchesOnlyTheImageLine(t *testing.T) {
	raw, err := replaceImage([]byte(sampleEnv), "registry/sedge-core:v1.2.3")
	if err != nil {
		t.Fatalf("replaceImage: %v", err)
	}
	if !strings.Contains(string(raw), "SEDGE_CORE_IMAGE=registry/sedge-core:v1.2.3\n") {
		t.Fatalf("image line not rewritten:\n%s", raw)
	}
	for _, untouched := range []string{
		"# managed by the updater",
		"SEDGE_ROOT=/opt/sedgeblog",
		"SEDGE_CORE_MEMORY=1024MiB",
		"SEDGE_AUTH_ORIGINS=https://admin.example.com",
	} {
		if !strings.Contains(string(raw), untouched) {
			t.Errorf("replaceImage dropped %q", untouched)
		}
	}
}

func TestReplaceImageKeepsTrailingComment(t *testing.T) {
	raw, err := replaceImage([]byte("SEDGE_CORE_IMAGE=old:v1 # pinned by ops\n"), "new:v2")
	if err != nil {
		t.Fatalf("replaceImage: %v", err)
	}
	if string(raw) != "SEDGE_CORE_IMAGE=new:v2 # pinned by ops\n" {
		t.Fatalf("raw = %q", raw)
	}
}

func TestReplaceImageRefusesAmbiguousInput(t *testing.T) {
	cases := map[string]string{
		"missing key":    "SEDGE_ROOT=/opt\n",
		"duplicate key":  "SEDGE_CORE_IMAGE=a:v1\nSEDGE_CORE_IMAGE=b:v1\n",
		"space in image": "SEDGE_CORE_IMAGE=a:v1\n",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			image := "a:v2"
			if name == "space in image" {
				image = "a:v2 extra"
			}
			if _, err := replaceImage([]byte(raw), image); err == nil {
				t.Fatal("expected a refusal")
			}
		})
	}
}

func TestAtomicWriteReplacesContentWithOwnerOnlyMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(path, []byte("new\n")); err != nil {
		t.Fatalf("atomicWrite: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "new\n" {
		t.Fatalf("content = %q, want new", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %o, want 600", perm)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %d entries", len(entries))
	}
}

func TestReadEnvReportsCurrentImage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(sampleEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	_, current, err := readEnv(dir)
	if err != nil {
		t.Fatalf("readEnv: %v", err)
	}
	if current != "registry/sedge-core:v1.0.0" {
		t.Fatalf("current = %q", current)
	}
	if _, _, err := readEnv(t.TempDir()); err == nil {
		t.Fatal("missing .env accepted")
	}
}

func TestReadEnvStripsCommentsAndQuotes(t *testing.T) {
	dir := t.TempDir()
	content := "SEDGE_CORE_IMAGE=\"registry/sedge-core:v1.2.3\" # pinned\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_, current, err := readEnv(dir)
	if err != nil {
		t.Fatalf("readEnv: %v", err)
	}
	if current != "registry/sedge-core:v1.2.3" {
		t.Fatalf("current = %q, want registry/sedge-core:v1.2.3", current)
	}
	content2 := "SEDGE_CORE_IMAGE=registry/sedge-core:v1.2.4 # note\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content2), 0o600); err != nil {
		t.Fatal(err)
	}
	_, current2, err := readEnv(dir)
	if err != nil {
		t.Fatalf("readEnv: %v", err)
	}
	if current2 != "registry/sedge-core:v1.2.4" {
		t.Fatalf("current2 = %q, want registry/sedge-core:v1.2.4", current2)
	}
}

func TestSanitizeRedactsCredentials(t *testing.T) {
	if got := sanitize("Error: Authorization: Basic abc"); !strings.Contains(got, "redacted") {
		t.Fatalf("sanitize = %q, want a redaction notice", got)
	}
	if got := sanitize("permission denied"); got != "permission denied" {
		t.Fatalf("sanitize = %q, want the original message", got)
	}
	long := strings.Repeat("x", 2000)
	if got := sanitize(long); len(got) != 800 {
		t.Fatalf("sanitize length = %d, want 800", len(got))
	}
}

func TestWriteDockerAuthConfigWrites0600RegistryCredentials(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "docker")
	if err := writeDockerAuthConfig(dir, "docker.cnb.cool/sorkai/sedgeblog/sedge-core", "cnb", "secret-token"); err != nil {
		t.Fatalf("writeDockerAuthConfig: %v", err)
	}
	path := filepath.Join(dir, "config.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %o, want 600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"docker.cnb.cool"`) || !strings.Contains(string(raw), `"auth"`) {
		t.Fatalf("unexpected docker config: %s", raw)
	}
}
