package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestPruneStaleTasksRemovesOldTerminalAndAcceptedDirs(t *testing.T) {
	dir := t.TempDir()
	db, err := database.Open(filepath.Join(dir, "executor.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	root := filepath.Join(dir, "executor-tasks")
	mgr := New(db, Options{
		Root: root,
		Now:  func() time.Time { return now },
	})
	if err := mgr.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}

	oldTS := now.Add(-25 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	freshTS := now.Add(-1 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	fixtures := []struct {
		id         string
		state      string
		updatedAt  string
		wantPruned bool
	}{
		{"old-failed", "failed", oldTS, true},
		{"old-cancelled", "cancelled", oldTS, true},
		{"fresh-failed", "failed", freshTS, false},
		// An accepted task nobody released for longer than maxAge is orphaned:
		// the asset pipeline never released its media/inspect directories.
		{"old-accepted", "accepted", oldTS, true},
		{"fresh-accepted", "accepted", freshTS, false},
	}
	for _, f := range fixtures {
		taskDir := filepath.Join(root, f.id)
		if err := os.MkdirAll(taskDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(taskDir, "input"), []byte("payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(context.Background(),
			"INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?)",
			f.id, "build", filepath.Join(taskDir, "input"), "digest", f.state, f.updatedAt, f.updatedAt); err != nil {
			t.Fatal(err)
		}
	}

	mgr.PruneStaleTasks(context.Background(), 24*time.Hour)

	for _, f := range fixtures {
		_, statErr := os.Stat(filepath.Join(root, f.id))
		if f.wantPruned && !os.IsNotExist(statErr) {
			t.Fatalf("expected stale task dir %s to be pruned", f.id)
		}
		if !f.wantPruned && statErr != nil {
			t.Fatalf("expected task dir %s to be preserved: %v", f.id, statErr)
		}
		// Ledger row must always remain for auditability.
		row, err := db.One(context.Background(), "SELECT id,state FROM go_executor_tasks WHERE id=?", f.id)
		if err != nil || row == nil {
			t.Fatalf("ledger row %s missing after prune: %v", f.id, err)
		}
		// A pruned accepted row must become 'released' so a late retry gets the
		// explicit EXECUTOR_RELEASED answer instead of a path that is gone.
		if f.state == "accepted" && f.wantPruned && row.String("state") != "released" {
			t.Fatalf("expected pruned accepted row %s to become released, got %q", f.id, row.String("state"))
		}
	}
}

func TestNodeMaxOldSpaceMB(t *testing.T) {
	t.Setenv("SEDGE_NODE_MAX_OLD_SPACE_MB", "")
	if got := nodeMaxOldSpaceMB(); got != "512" {
		t.Fatalf("default = %q, want 512", got)
	}
	t.Setenv("SEDGE_NODE_MAX_OLD_SPACE_MB", "1024")
	if got := nodeMaxOldSpaceMB(); got != "1024" {
		t.Fatalf("override 1024 = %q, want 1024", got)
	}
	for _, invalid := range []string{"abc", "128", "99999"} {
		t.Setenv("SEDGE_NODE_MAX_OLD_SPACE_MB", invalid)
		if got := nodeMaxOldSpaceMB(); got != "512" {
			t.Fatalf("invalid %q returned %q, want 512", invalid, got)
		}
	}
}
