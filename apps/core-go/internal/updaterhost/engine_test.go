package updaterhost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

func TestEngineRecoverReconcilesHealthyTargetAfterRestart(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	envBackup := filepath.Join(composeDir, ".env.bak")
	if err := os.WriteFile(envBackup, []byte("SEDGE_CORE_IMAGE=repo/core:v1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","version":"v1.2.3"}`))
	}))
	defer health.Close()

	store := NewStore(stateDir)
	if err := store.Save(State{
		Current: "v1.0.0",
		Run: &updater.Run{
			ID:    "run-1",
			State: updater.StateRestarting,
			From:  "v1.0.0",
			To:    "v1.2.3",
		},
		Recovery: &RecoveryState{
			RunID:         "run-1",
			OldImageRef:   "repo/core:v1.0.0",
			EnvBackupPath: envBackup,
		},
	}); err != nil {
		t.Fatal(err)
	}

	eng, err := NewEngine(Options{
		StateDir:       stateDir,
		ComposeDir:     composeDir,
		ComposeFile:    "docker-compose.yml",
		ComposeProject: "sedgeblog-go",
		Repository:     "docker.cnb.cool/sorkai/sedgeblog/sedge-core",
		HealthURL:      health.URL + "/health",
	})
	if err != nil {
		t.Fatal(err)
	}
	status, err := eng.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Run == nil || status.Run.State != updater.StateSucceeded || status.Current != "v1.2.3" {
		t.Fatalf("unexpected recovered status: %+v", status)
	}
	if _, err := os.Stat(envBackup); !os.IsNotExist(err) {
		t.Fatalf(".env.bak was not cleaned up after success recovery")
	}
}

func TestEngineRecoverRestoresEnvBackupWhenUnhealthy(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	envPath := filepath.Join(composeDir, ".env")
	envBackup := filepath.Join(composeDir, ".env.bak")
	oldEnv := "SEDGE_CORE_IMAGE=repo/core:v1.0.0\n"
	if err := os.WriteFile(envPath, []byte("SEDGE_CORE_IMAGE=repo/core:v1.2.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envBackup, []byte(oldEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer health.Close()

	store := NewStore(stateDir)
	if err := store.Save(State{
		Current: "v1.0.0",
		Run: &updater.Run{
			ID:    "run-2",
			State: updater.StateRestarting,
			From:  "v1.0.0",
			To:    "v1.2.3",
		},
		Recovery: &RecoveryState{
			RunID:         "run-2",
			OldImageRef:   "repo/core:v1.0.0",
			EnvBackupPath: envBackup,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Point Docker binary away via empty PATH or non-existent compose file so ComposeUp fails cleanly after restoring .env.
	eng, err := NewEngine(Options{
		StateDir:       stateDir,
		ComposeDir:     composeDir,
		ComposeFile:    "nonexistent-compose.yml",
		ComposeProject: "sedgeblog-go",
		Repository:     "docker.cnb.cool/sorkai/sedgeblog/sedge-core",
		HealthURL:      health.URL + "/health",
	})
	if err != nil {
		t.Fatal(err)
	}
	gotEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotEnv) != oldEnv {
		t.Fatalf(".env was not restored from .env.bak: got %q", string(gotEnv))
	}
	status, err := eng.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Run == nil || status.Run.State != updater.StateFailed {
		t.Fatalf("expected failed rollback state when docker compose unavailable, got %+v", status.Run)
	}
}
