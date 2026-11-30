package updaterhost

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

func TestStoreRoundTripMarksStateManaged(t *testing.T) {
	store := NewStore(t.TempDir())
	empty, err := store.Load()
	if err != nil {
		t.Fatalf("Load on empty dir: %v", err)
	}
	if empty.Managed || empty.Run != nil {
		t.Fatalf("empty state = %+v, want zero value", empty)
	}
	state := State{
		Current:   "v1.0.0",
		Latest:    "v1.2.3",
		CheckedAt: "2026-11-30T00:00:00Z",
		Run:       &updater.Run{ID: "r1", State: updater.StateIdle, From: "v1.0.0", To: "v1.2.3"},
	}
	if err := store.Save(state); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !loaded.Managed || loaded.Current != "v1.0.0" || loaded.Latest != "v1.2.3" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded.Run == nil || loaded.Run.ID != "r1" {
		t.Fatalf("run = %+v", loaded.Run)
	}
	info, err := os.Stat(filepath.Join(store.path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %o, want 600", perm)
	}
}

func TestStoreRejectsUnreadableState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(dir).Load(); err == nil {
		t.Fatal("corrupt state was accepted")
	}
	symDir := t.TempDir()
	realFile := filepath.Join(symDir, "real.json")
	_ = os.WriteFile(realFile, []byte(`{"current":"v1.0.0"}`), 0o600)
	_ = os.Symlink(realFile, filepath.Join(symDir, "state.json"))
	if _, err := NewStore(symDir).Load(); err == nil {
		t.Fatal("symlink state.json was accepted")
	}
}

// A sidecar restart in the middle of an update must not leave the admin page
// showing "restarting" forever.
func TestCleanupFailsInterruptedRuns(t *testing.T) {
	store := NewStore(t.TempDir())
	store.Save(State{Run: &updater.Run{ID: "r1", State: updater.StateRestarting}})
	store.Cleanup()
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if state.Run == nil || state.Run.State != updater.StateFailed || state.Run.FinishedAt == "" {
		t.Fatalf("run = %+v, want a failed run with a timestamp", state.Run)
	}
}

func TestCleanupLeavesTerminalRunsAlone(t *testing.T) {
	store := NewStore(t.TempDir())
	store.Save(State{Run: &updater.Run{ID: "r1", State: updater.StateSucceeded, FinishedAt: "2026-11-30T00:00:00Z"}})
	store.Cleanup()
	state, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if state.Run.State != updater.StateSucceeded {
		t.Fatalf("state = %q, want succeeded", state.Run.State)
	}
}
