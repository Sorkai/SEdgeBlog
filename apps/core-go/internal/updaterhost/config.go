// Package updaterhost is the `sedge-updater` sidecar. It is the only component
// that mounts the Docker socket: it lists stable tags in the CNB registry, asks
// the core for a consistent SQLite backup, rewrites one line of the compose
// `.env`, restarts the core container and rolls back when health never returns.
package updaterhost

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Options struct {
	Socket         string
	StateDir       string
	CoreTokenFile  string
	ComposeDir     string
	ComposeFile    string
	ComposeProject string
	Repository     string
	HealthURL      string
	CoreURL        string
	RegistryUser   string
	RegistryPass   string
	HealthTimeout  time.Duration
	RecoverWait    time.Duration
	Now            func() time.Time
}

func FromEnv() (Options, error) {
	o := Options{
		Socket:         os.Getenv("SEDGE_UPDATER_SOCKET"),
		StateDir:       os.Getenv("SEDGE_UPDATER_STATE"),
		CoreTokenFile:  os.Getenv("SEDGE_CORE_TOKEN_FILE"),
		ComposeDir:     os.Getenv("SEDGE_COMPOSE_DIR"),
		ComposeFile:    os.Getenv("SEDGE_COMPOSE_FILE"),
		ComposeProject: os.Getenv("SEDGE_COMPOSE_PROJECT"),
		Repository:     os.Getenv("SEDGE_IMAGE_REPO"),
		HealthURL:      os.Getenv("SEDGE_CORE_HEALTH_URL"),
		CoreURL:        os.Getenv("SEDGE_CORE_URL"),
		RegistryUser:   os.Getenv("SEDGE_REGISTRY_USERNAME"),
		RegistryPass:   os.Getenv("SEDGE_REGISTRY_PASSWORD"),
		Now:            time.Now,
	}
	if o.Socket == "" {
		o.Socket = "/updater-socket/updater.sock"
	}
	if o.StateDir == "" {
		o.StateDir = "/updater-state"
	}
	if o.CoreTokenFile == "" {
		o.CoreTokenFile = filepath.Join(filepath.Dir(o.Socket), "core-token")
	}
	if o.ComposeFile == "" {
		o.ComposeFile = "docker-compose.yml"
	}
	if o.Repository == "" {
		o.Repository = "docker.cnb.cool/sorkai/sedgeblog/sedge-core"
	}
	if o.HealthURL == "" {
		o.HealthURL = "http://core:3000/health"
	}
	if o.CoreURL == "" {
		o.CoreURL = "http://core:3000"
	}
	if o.ComposeDir == "" {
		return o, errors.New("compose directory required")
	}
	if o.ComposeProject == "" {
		return o, errors.New("compose project required")
	}
	if err := ValidateRepository(o.Repository); err != nil {
		return o, err
	}
	if _, err := url.Parse(o.HealthURL); err != nil {
		return o, errors.New("invalid core health URL")
	}
	if _, err := filepath.Abs(o.ComposeDir); err != nil {
		return o, err
	}
	return o, nil
}

// ValidateRepository keeps the update channel pinned to one registry path.
// Accepting an arbitrary reference would let a compromised `.env` turn the
// sidecar into a way to run any image with the host's Docker socket.
func ValidateRepository(repository string) error {
	if strings.Count(repository, "/") < 2 || strings.ContainsAny(repository, " \t\r\n@") {
		return fmt.Errorf("invalid core image repository %q", repository)
	}
	parts := strings.SplitN(repository, "/", 2)
	if !strings.Contains(parts[0], ".") && !strings.Contains(parts[0], ":") {
		return fmt.Errorf("invalid registry host in %q", repository)
	}
	if strings.Contains(parts[1], "..") || strings.HasPrefix(parts[1], "/") {
		return fmt.Errorf("invalid repository path in %q", repository)
	}
	return nil
}
