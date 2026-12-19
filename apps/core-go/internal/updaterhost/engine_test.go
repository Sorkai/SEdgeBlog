package updaterhost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		RecoverWait:    50 * time.Millisecond,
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

func TestEngineRecoverMatchesBareSemverHealthAndPreservesNewerLatest(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	envBackup := filepath.Join(composeDir, ".env.bak")
	if err := os.WriteFile(envBackup, []byte("SEDGE_CORE_IMAGE=repo/core:v1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// build-image.sh strips leading `v` into SEDGE_RELEASE_VERSION (e.g. "1.2.3").
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","version":"1.2.3"}`))
	}))
	defer health.Close()

	store := NewStore(stateDir)
	if err := store.Save(State{
		Current: "v1.0.0",
		Latest:  "v1.3.0",
		Run: &updater.Run{
			ID:    "run-bare",
			State: updater.StateRestarting,
			From:  "v1.0.0",
			To:    "v1.2.3",
		},
		Recovery: &RecoveryState{
			RunID:         "run-bare",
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
		t.Fatalf("bare semver health did not reconcile to succeeded: %+v", status)
	}
	if status.Latest != "v1.3.0" {
		t.Fatalf("newer Latest overwritten: got %q, want v1.3.0", status.Latest)
	}
}

func TestEngineRollbackFailureIncludesBackupPathAndRejectsDevVersion(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	envPath := filepath.Join(composeDir, ".env")
	envBackup := filepath.Join(composeDir, ".env.bak")
	if err := os.WriteFile(envPath, []byte("SEDGE_CORE_IMAGE=repo/core:v1.2.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envBackup, []byte("SEDGE_CORE_IMAGE=repo/core:v1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok","version":"development"}`))
	}))
	defer health.Close()

	store := NewStore(stateDir)
	if err := store.Save(State{
		Current: "v1.0.0",
		Run: &updater.Run{
			ID:         "run-dev",
			State:      updater.StateRestarting,
			From:       "v1.0.0",
			To:         "v1.2.3",
			BackupPath: "/data/backups/pre-update.sqlite",
		},
		Recovery: &RecoveryState{
			RunID:         "run-dev",
			OldImageRef:   "repo/core:v1.0.0",
			EnvBackupPath: envBackup,
		},
	}); err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine(Options{
		StateDir:       stateDir,
		ComposeDir:     composeDir,
		ComposeFile:    "missing-compose.yml",
		ComposeProject: "sedgeblog-go",
		Repository:     "docker.cnb.cool/sorkai/sedgeblog/sedge-core",
		HealthURL:      health.URL + "/health",
		RecoverWait:    50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	status, err := eng.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Run == nil || status.Run.State != updater.StateFailed {
		t.Fatalf("expected rollback failure for development health, got %+v", status.Run)
	}
	if !strings.Contains(status.Run.Message, "/data/backups/pre-update.sqlite") {
		t.Fatalf("failed rollback message missing backup path: %q", status.Run.Message)
	}
	saved, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Recovery == nil || saved.Recovery.OldImageRef != "repo/core:v1.0.0" || saved.Recovery.EnvBackupPath != envBackup {
		t.Fatalf("failed rollback must preserve Recovery metadata, got %+v", saved.Recovery)
	}
	if !strings.Contains(status.Run.Message, "repo/core:v1.0.0") || !strings.Contains(status.Run.Message, envBackup) {
		t.Fatalf("failed rollback message missing recovery details: %q", status.Run.Message)
	}
}

func TestEngineExecuteRollsBackOnHealthyVersionMismatch(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	binDir := t.TempDir()
	envFile := filepath.Join(composeDir, ".env")
	if err := os.WriteFile(envFile, []byte("SEDGE_CORE_IMAGE=repo/core:v1.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Stub docker CLI so Pull and ComposeUp succeed while the running container
	// stays on v1.0.0.
	stub := filepath.Join(binDir, "docker")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tokenFile := filepath.Join(stateDir, "core-token")
	if err := os.WriteFile(tokenFile, []byte(strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/backup":
			_, _ = w.Write([]byte(`{"data":{"path":"/data/backups/pre.sqlite","sha256":"` + strings.Repeat("b", 64) + `","size":1024}}`))
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"v1.0.0"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer coreSrv.Close()

	eng, err := NewEngine(Options{
		StateDir:       stateDir,
		ComposeDir:     composeDir,
		ComposeFile:    "docker-compose.yml",
		ComposeProject: "sedgeblog-go",
		Repository:     "repo/core",
		CoreURL:        coreSrv.URL,
		CoreTokenFile:  tokenFile,
		HealthURL:      coreSrv.URL + "/health",
		HealthTimeout:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := eng.Apply(context.Background(), "v1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	eng.Wait()
	got, err := eng.Run(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != updater.StateRolledBack {
		t.Fatalf("expected rollback on version mismatch, got %+v", got)
	}
	if !strings.Contains(got.Message, "版本与目标不一致") {
		t.Fatalf("expected version mismatch reason, got %q", got.Message)
	}
	envAfter, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(envAfter) != "SEDGE_CORE_IMAGE=repo/core:v1.0.0\n" {
		t.Fatalf("expected .env restored after rollback, got %q", string(envAfter))
	}
}

// A socket peer must not be able to reinstall an older published tag: the
// sidecar is the only container holding the Docker socket, so moving core
// backwards would bring a fixed vulnerability back.
func TestEngineApplyRejectsDowngrade(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(composeDir, ".env"), []byte("SEDGE_CORE_IMAGE=repo/core:v1.5.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Health reports nothing, so the running version comes from .env.
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer health.Close()

	eng, err := NewEngine(Options{
		StateDir:       stateDir,
		ComposeDir:     composeDir,
		ComposeFile:    "missing-compose.yml",
		ComposeProject: "sedgeblog-go",
		Repository:     "docker.cnb.cool/sorkai/sedgeblog/sedge-core",
		HealthURL:      health.URL + "/health",
		RecoverWait:    50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(context.Background(), "v1.4.0"); err == nil {
		t.Fatal("expected a downgrade to be rejected")
	} else {
		var failure *updater.Error
		if !errors.As(err, &failure) || failure.Code != "DOWNGRADE_REJECTED" {
			t.Fatalf("expected DOWNGRADE_REJECTED, got %v", err)
		}
	}
	// Nothing may have been started.
	status, err := eng.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Run != nil && !status.Run.Terminal() {
		t.Fatalf("a rejected downgrade must not start a run, got %+v", status.Run)
	}
}

func TestEngineEnvTagStripsDigestAndRejectsRecoveryOverwrite(t *testing.T) {
	stateDir := t.TempDir()
	composeDir := t.TempDir()
	digestRef := "docker.cnb.cool:5000/sorkai/sedgeblog/sedge-core:v1.5.0@sha256:" + strings.Repeat("a", 64)
	if err := os.WriteFile(filepath.Join(composeDir, ".env"), []byte("SEDGE_CORE_IMAGE="+digestRef+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer health.Close()

	eng, err := NewEngine(Options{
		StateDir:       stateDir,
		ComposeDir:     composeDir,
		ComposeFile:    "missing-compose.yml",
		ComposeProject: "sedgeblog-go",
		Repository:     "docker.cnb.cool/sorkai/sedgeblog/sedge-core",
		HealthURL:      health.URL + "/health",
		RecoverWait:    50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := eng.envTag(); got != "v1.5.0" {
		t.Fatalf("envTag with digest = %q, want v1.5.0", got)
	}
	if _, err := eng.Apply(context.Background(), "v1.4.0"); err == nil {
		t.Fatal("expected downgrade rejected for digest-pinned image")
	}

	// Persisted Recovery must block a new Apply() instead of overwriting .env.bak.
	store := NewStore(stateDir)
	if err := store.Save(State{
		Current: "v1.5.0",
		Run:     &updater.Run{ID: "run-failed", State: updater.StateFailed, From: "v1.5.0", To: "v1.6.0"},
		Recovery: &RecoveryState{
			RunID:         "run-failed",
			OldImageRef:   "repo/core:v1.5.0",
			EnvBackupPath: filepath.Join(composeDir, ".env.run-failed.bak"),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Apply(context.Background(), "v1.6.0"); err == nil {
		t.Fatal("expected Apply to be refused while Recovery is non-nil")
	} else {
		var failure *updater.Error
		if !errors.As(err, &failure) || failure.Code != "RECOVERY_REQUIRED" {
			t.Fatalf("expected RECOVERY_REQUIRED, got %v", err)
		}
	}
}
