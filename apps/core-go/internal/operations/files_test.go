package operations

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func TestBackupMadeProgress(t *testing.T) {
	last, restarts := -1, 0
	if backupMadeProgress(&last, &restarts, 3, 0, 0) || last != -1 {
		t.Fatalf("initial busy (pageCount=0, remaining=0) must not lock lastRemaining, got last=%d", last)
	}
	if !backupMadeProgress(&last, &restarts, 3, 428, 300) || last != 300 {
		t.Fatalf("expected initial positive remaining to count as progress, got last=%d", last)
	}
	if backupMadeProgress(&last, &restarts, 3, 428, 300) {
		t.Fatal("unchanged remaining must not count as progress")
	}
	if !backupMadeProgress(&last, &restarts, 3, 428, 172) || last != 172 {
		t.Fatalf("expected decrease to count as progress, got last=%d", last)
	}
	if !backupMadeProgress(&last, &restarts, 3, 428, 200) || last != 200 || restarts != 1 {
		t.Fatalf("bounded write restart should reset timer once, got last=%d restarts=%d", last, restarts)
	}
	restarts = 3
	if backupMadeProgress(&last, &restarts, 3, 428, 300) || last != 200 {
		t.Fatalf("increase past restart cap must not count as progress or overwrite last=%d", last)
	}
	if !backupMadeProgress(&last, &restarts, 3, 428, 0) || last != 0 {
		t.Fatalf("expected reaching 0 to count as progress, got last=%d", last)
	}
}

func TestSnapshotDatabaseMultiStepOver128Pages(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, err := database.Open(filepath.Join(root, "source.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Insert enough payload (>1 MiB) so SQLite allocates well over 128 pages (default 4 KiB/page).
	chunk := bytes.Repeat([]byte("a"), 64*1024)
	for i := 0; i < 20; i++ {
		key := "bulk-" + string(rune('a'+i))
		if _, err = db.Exec(ctx, "INSERT INTO import_sources VALUES(?,?,?, ?,?)", key, key+".bin", "hash", chunk, database.Now()); err != nil {
			t.Fatal(err)
		}
	}
	pages, err := db.One(ctx, "PRAGMA page_count")
	if err != nil {
		t.Fatal(err)
	}
	if pages.Int("page_count") <= 128 {
		t.Fatalf("expected source DB > 128 pages to exercise multi-step backup, got %d", pages.Int("page_count"))
	}

	dest := filepath.Join(root, "snapshot.sqlite")
	if err = snapshotDatabase(ctx, db, dest, func() bool { return true }); err != nil {
		t.Fatalf("multi-step snapshotDatabase failed: %v", err)
	}
	snap, err := database.Open(dest, database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	count, err := snap.One(ctx, "SELECT count(*) n FROM import_sources")
	if err != nil || count.Int("n") != 20 {
		t.Fatalf("snapshot row count mismatch: %v %v", count, err)
	}
}
