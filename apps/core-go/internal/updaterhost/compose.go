package updaterhost

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// EnvFile is the single line of the compose `.env` the updater owns. Everything
// else in that file belongs to the operator and must survive byte for byte.
const envImageKey = "SEDGE_CORE_IMAGE="

func envPath(dir string) string { return filepath.Join(dir, ".env") }

func stripEnvValue(raw string) string {
	val := strings.TrimSpace(raw)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		return val[1 : len(val)-1]
	}
	for _, sep := range []string{" #", "\t#"} {
		if idx := strings.Index(val, sep); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
	}
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = val[1 : len(val)-1]
	}
	return val
}

func readEnv(dir string) ([]byte, string, error) {
	raw, err := os.ReadFile(envPath(dir))
	if err != nil {
		return nil, "", err
	}
	current := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, envImageKey) {
			current = stripEnvValue(strings.TrimPrefix(trimmed, envImageKey))
		}
	}
	return raw, current, nil
}

// replaceImage rewrites only the SEDGE_CORE_IMAGE assignment, keeping comments,
// ordering and every unrelated variable. A file without that key is refused
// rather than guessed at.
func replaceImage(raw []byte, image string) ([]byte, error) {
	if strings.ContainsAny(image, " \t\r\n\"'") {
		return nil, errors.New("invalid image reference")
	}
	lines := strings.Split(string(raw), "\n")
	found := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, envImageKey) {
			continue
		}
		found++
		comment := ""
		if index := strings.Index(line, " #"); index > 0 {
			comment = line[index:]
		}
		lines[i] = envImageKey + image + comment
	}
	if found == 0 {
		return nil, errors.New(".env has no SEDGE_CORE_IMAGE line")
	}
	if found > 1 {
		return nil, errors.New(".env defines SEDGE_CORE_IMAGE more than once")
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func atomicWrite(path string, raw []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".env-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if _, err = temp.Write(raw); err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Chmod(name, 0600); err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// Docker wraps the CLI calls the sidecar makes. Every argument is passed as an
// array element; no shell is involved.
type Docker struct {
	ComposeDir    string
	ComposeFile   string
	Project       string
	ContainerName string
	Repository    string
	RegistryUser  string
	RegistryPass  string
	ConfigDir     string
}

func (d *Docker) configDir() string {
	if d.ConfigDir != "" {
		return d.ConfigDir
	}
	return "/tmp/.docker"
}

func (d *Docker) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(runCtx, "docker", args...)
	command.Dir = d.ComposeDir
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error {
		if command.Process == nil {
			return nil
		}
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		return nil
	}
	command.WaitDelay = 5 * time.Second
	command.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/tmp",
		"DOCKER_CONFIG=" + d.configDir(),
		"GOMAXPROCS=1",
		"GOMEMLIMIT=64MiB",
	}
	var stdout, stderr bytes.Buffer
	command.Stdout = &limitedWriter{buffer: &stdout, limit: 1 << 20}
	command.Stderr = &limitedWriter{buffer: &stderr, limit: 1 << 20}
	if err := command.Run(); err != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			return "", errors.New("docker command timed out")
		}
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = "docker command failed"
		}
		return "", errors.New(sanitizeWithSecrets(message, d.RegistryPass))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// sanitize keeps log output free of registry credentials that a CLI may echo.
func sanitize(message string) string {
	return sanitizeWithSecrets(message)
}

func sanitizeWithSecrets(message string, extraSecrets ...string) string {
	for _, secret := range extraSecrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	if len(message) > 800 {
		message = message[:800]
	}
	for _, line := range strings.Split(message, "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "authorization") || strings.Contains(lower, "bearer") || strings.Contains(lower, "token") || strings.Contains(lower, "password") {
			return "docker command failed (details redacted)"
		}
	}
	return message
}

func (d *Docker) Pull(ctx context.Context, image string) error {
	if d.RegistryUser != "" {
		repo := d.Repository
		if repo == "" {
			repo = image
		}
		if err := writeDockerAuthConfig(d.configDir(), repo, d.RegistryUser, d.RegistryPass); err != nil {
			return err
		}
		defer func() { _ = os.Remove(filepath.Join(d.configDir(), "config.json")) }()
	}
	_, err := d.run(ctx, 10*time.Minute, "pull", image)
	return err
}

func writeDockerAuthConfig(configDir, repository, username, password string) error {
	host, _, err := splitRepository(repository)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(configDir, 0700); err != nil {
		return err
	}
	payload := map[string]any{
		"auths": map[string]any{
			host: map[string]string{
				"auth": base64.StdEncoding.EncodeToString([]byte(username + ":" + password)),
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(configDir, "config.json"), append(raw, '\n'))
}

func (d *Docker) ComposeUp(ctx context.Context) error {
	args := []string{"compose", "-p", d.Project, "-f", filepath.Join(d.ComposeDir, d.ComposeFile), "up", "-d", "core"}
	_, err := d.run(ctx, 5*time.Minute, args...)
	return err
}

func (d *Docker) ContainerID(ctx context.Context) string {
	out, err := d.run(ctx, 30*time.Second, "compose", "-p", d.Project, "-f", filepath.Join(d.ComposeDir, d.ComposeFile), "ps", "-q", "core")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.Split(out, "\n")[0])
}

func (d *Docker) ImageID(ctx context.Context) string {
	cid := d.ContainerID(ctx)
	if cid == "" {
		return ""
	}
	out, err := d.run(ctx, 30*time.Second, "inspect", "--format", "{{.Image}}", cid)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (d *Docker) Tag(ctx context.Context, imageID, target string) error {
	_, err := d.run(ctx, 30*time.Second, "tag", imageID, target)
	return err
}

type limitedWriter struct {
	buffer *bytes.Buffer
	limit  int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if remaining := w.limit - w.buffer.Len(); remaining > 0 {
		if len(p) < remaining {
			w.buffer.Write(p)
		} else {
			w.buffer.Write(p[:remaining])
		}
	}
	return len(p), nil
}

// Backup asks the running core for a consistent SQLite snapshot. The token is
// written by the core into the shared socket directory; it never travels over
// TCP and never appears in a command line.
type Backup struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func backupCore(ctx context.Context, coreURL, token string) (Backup, error) {
	out := Backup{}
	if token == "" {
		return out, errors.New("core backup token missing")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(coreURL, "/")+"/internal/backup", nil)
	if err != nil {
		return out, err
	}
	request.Header.Set("X-Sedge-Updater-Token", token)
	client := &http.Client{Timeout: 2 * time.Minute}
	response, err := client.Do(request)
	if err != nil {
		return out, errors.New("core backup endpoint unavailable")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if err != nil {
		return out, err
	}
	if response.StatusCode != http.StatusOK {
		return out, fmt.Errorf("core backup answered HTTP %d", response.StatusCode)
	}
	var envelope struct {
		Data Backup `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Data.Path == "" || len(envelope.Data.SHA256) != 64 || envelope.Data.Size <= 0 {
		return out, errors.New("core backup receipt invalid")
	}
	if !filepath.IsAbs(envelope.Data.Path) {
		return out, errors.New("core backup path invalid")
	}
	return envelope.Data, nil
}

func readCoreToken(tokenPath string) string {
	raw, err := readRegularBounded(tokenPath, 128)
	if err != nil {
		return ""
	}
	token := strings.TrimSpace(string(raw))
	if len(token) != 64 {
		return ""
	}
	return token
}

// waitHealthy polls the core's own health route. It returns nil only for HTTP
// 200; anything else keeps polling until the deadline.
func waitHealthy(ctx context.Context, url string, timeout time.Duration) error {
	_, err := waitHealthyMatch(ctx, url, timeout, nil)
	return err
}

// waitHealthyMatch polls the core's health route until it answers HTTP 200 and
// (when match is non-nil) its reported version satisfies match. Returning the
// version from the same HTTP 200 response avoids a flaky second probe after
// waiting for a rolling restart.
func waitHealthyMatch(ctx context.Context, url string, timeout time.Duration, match func(string) bool) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(timeout)
	lastVersion := ""
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return "", err
		}
		response, err := client.Do(request)
		if err == nil {
			raw, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<16))
			response.Body.Close()
			if readErr == nil && response.StatusCode == http.StatusOK {
				var payload struct {
					Version string `json:"version"`
				}
				if json.Unmarshal(raw, &payload) == nil && len(payload.Version) <= 100 {
					lastVersion = payload.Version
				}
				if match == nil || match(lastVersion) {
					return lastVersion, nil
				}
			}
		}
		if time.Now().After(deadline) {
			if match != nil && lastVersion != "" {
				return lastVersion, errors.New("core health version mismatch")
			}
			return lastVersion, errors.New("core health check timed out")
		}
		select {
		case <-ctx.Done():
			return lastVersion, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// readHealthVersion returns the version the running core reports. The admin page
// shows the binary that is actually serving, not the tag someone typed.
func readHealthVersion(ctx context.Context, url string) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if err != nil || response.StatusCode != http.StatusOK {
		return "", errors.New("core health unavailable")
	}
	var payload struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Version) > 100 {
		return "", errors.New("core health payload invalid")
	}
	return payload.Version, nil
}
