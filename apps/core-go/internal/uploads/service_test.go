package uploads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
)

func fixture(t *testing.T) (*Service, *database.Store, uploadtask.Plan, string) {
	t.Helper()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "db"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	source := filepath.Join(root, "source.bin")
	if e = os.WriteFile(source, []byte("synthetic object bytes"), 0600); e != nil {
		t.Fatal(e)
	}
	hash := sha256.Sum256([]byte("synthetic object bytes"))
	config := storage.Config{Endpoint: "https://objects.example", Bucket: "bucket", ForcePathStyle: true}
	plan := uploadtask.Plan{SchemaVersion: 1, Operation: "storage-object", Storage: &uploadtask.StoragePlan{
		Driver: "s3", Config: config, Identity: storage.Identity("s3", config), Key: "object/key",
		Expected: storage.Object{Owner: "file", Size: int64(len("synthetic object bytes")), SHA256: hex.EncodeToString(hash[:])},
	}}
	return &Service{DB: db, Root: filepath.Join(root, "work")}, db, plan, source
}

func intentDigest(t *testing.T, plan uploadtask.Plan) string {
	t.Helper()
	intent := plan
	if intent.Storage != nil {
		p := *intent.Storage
		p.Checkpoint = nil
		intent.Storage = &p
	}
	encoded, e := json.Marshal(intent)
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// A repeated call for a completed intent must return the stored receipt without
// reading credentials, contacting the network, or uploading the object twice.
func TestCompletedIntentReplaysWithoutSideEffects(t *testing.T) {
	ctx := context.Background()
	s, db, plan, source := fixture(t)
	stored := uploadtask.Result{SchemaVersion: 1, Verified: true, Manifest: map[string]string{"object/key": plan.Storage.Expected.SHA256}}
	raw, _ := json.Marshal(stored)
	if _, e := db.Exec(ctx, "INSERT INTO go_upload_tasks(task_key,intent_digest,result_json,created_at) VALUES(?,?,?,?)", "asset:one", intentDigest(t, plan), string(raw), database.Now()); e != nil {
		t.Fatal(e)
	}
	calls := 0
	result, e := s.Execute(ctx, Request{
		Key: "asset:one", Plan: plan, Source: source,
		Secrets: uploadtask.Secrets{Storage: storage.Credentials{AccessKeyID: "synthetic", SecretAccessKey: "never-used"}},
		Expires: time.Now().Add(time.Hour),
		Guard:   func(context.Context) error { calls++; return nil },
	})
	if e != nil || !result.Verified || calls != 1 {
		t.Fatalf("replay %v guard=%d err=%v", result, calls, e)
	}
}

func TestFrozenIntentAndGuardAreEnforced(t *testing.T) {
	ctx := context.Background()
	s, db, plan, source := fixture(t)
	stored := uploadtask.Result{SchemaVersion: 1, Verified: true}
	raw, _ := json.Marshal(stored)
	if _, e := db.Exec(ctx, "INSERT INTO go_upload_tasks(task_key,intent_digest,result_json,created_at) VALUES(?,?,?,?)", "asset:one", intentDigest(t, plan), string(raw), database.Now()); e != nil {
		t.Fatal(e)
	}
	changed := plan
	storageCopy := *plan.Storage
	storageCopy.Key = "object/other"
	changed.Storage = &storageCopy
	base := Request{Key: "asset:one", Source: source, Expires: time.Now().Add(time.Hour), Guard: func(context.Context) error { return nil }}
	base.Plan = changed
	if _, e := s.Execute(ctx, base); e == nil {
		t.Fatal("changed frozen object accepted")
	}
	base.Plan = plan
	base.Guard = func(context.Context) error { return errors.New("revoked") }
	if _, e := s.Execute(ctx, base); e == nil {
		t.Fatal("revoked caller obtained a receipt")
	}
	base.Guard = func(context.Context) error { return nil }
	base.Expires = time.Now().Add(-time.Minute)
	if _, e := s.Execute(ctx, base); e == nil {
		t.Fatal("expired credential window accepted")
	}
	row, e := db.One(ctx, "SELECT count(*) n FROM go_upload_tasks")
	if e != nil || row.Int("n") != 1 {
		t.Fatalf("unexpected task rows %v %v", row, e)
	}
}

// The upload path must never turn into an internal scanner. The shared client is
// the enforcement point in the merged runtime.
func TestStorageHTTPClientRejectsPrivateEndpoints(t *testing.T) {
	client := storage.HTTPClient(false, "")
	request, e := http.NewRequestWithContext(context.Background(), "GET", "https://127.0.0.1/", nil)
	if e != nil {
		t.Fatal(e)
	}
	resp, e := client.Do(request)
	if e == nil {
		_ = resp.Body.Close()
		t.Fatal("private address accepted")
	}
}
