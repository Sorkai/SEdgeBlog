package uploadtask

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

type testBridge struct {
	secrets    Secrets
	credErr    error
	client     *http.Client
	checkpoint func(context.Context, BridgeCheckpoint) error
}

func (b *testBridge) Credentials(context.Context) (Secrets, error) {
	if b.credErr != nil {
		return Secrets{}, b.credErr
	}
	return b.secrets, nil
}

func (b *testBridge) HTTPClient() *http.Client         { return b.client }
func (b *testBridge) DeliveryHTTPClient() *http.Client { return b.client }

func (b *testBridge) Checkpoint(ctx context.Context, cp BridgeCheckpoint) error {
	if b.checkpoint != nil {
		return b.checkpoint(ctx, cp)
	}
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeTestSource(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "source.bin")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func makeS3Plan(endpoint string, key string, data []byte, mime string) Plan {
	cfg := storage.Config{
		Endpoint:       endpoint,
		Bucket:         "test-bucket",
		Prefix:         "assets",
		PublicBaseURL:  endpoint + "/public",
		ForcePathStyle: true,
	}
	return Plan{
		SchemaVersion: 1,
		Operation:     "storage-object",
		Storage: &StoragePlan{
			Driver:   "s3",
			Config:   cfg,
			Identity: storage.Identity("s3", cfg),
			Key:      key,
			URL:      cfg.PublicBaseURL + "/" + key,
			Expected: storage.Object{
				Owner:  "owner-1",
				SHA256: sha256Hex(data),
				Size:   int64(len(data)),
				MIME:   mime,
			},
		},
	}
}

type mockS3State struct {
	mu           sync.Mutex
	headCount    int
	initCount    int
	partCount    int
	completeHit  int
	present      bool
	objectData   []byte
	objectOwner  string
	objectSHA    string
	objectMIME   string
	conflictOnCo bool
	noSuchUpload bool
	parts        map[int][]byte
	uploadID     string
	onPart       func(int)
}

func newMockS3Server(t *testing.T, st *mockS3State) *httptest.Server {
	t.Helper()
	if st.parts == nil {
		st.parts = map[int][]byte{}
	}
	if st.uploadID == "" {
		st.uploadID = "upload-1"
	}
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		// Public CDN delivery simulation for VerifyDelivery under /public/.
		if strings.HasPrefix(r.URL.Path, "/public/") {
			if !st.present {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", st.objectMIME)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", `attachment; filename="clip.mp4"`)
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", strconv.Itoa(len(st.objectData)))
				w.WriteHeader(http.StatusOK)
				return
			}
			if r.Header.Get("Range") == "bytes=0-0" {
				w.Header().Set("Content-Range", "bytes 0-0/"+strconv.Itoa(len(st.objectData)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(st.objectData[:1])
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Bucket Check (HeadBucket -> HEAD /test-bucket)
		if r.Method == http.MethodHead && r.URL.Path == "/test-bucket" {
			w.WriteHeader(http.StatusOK)
			return
		}
		// HeadObject
		if r.Method == http.MethodHead {
			st.headCount++
			if !st.present {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(st.objectData)))
			w.Header().Set("Content-Type", st.objectMIME)
			w.Header().Set("x-amz-meta-sedgeblog", st.objectOwner)
			w.Header().Set("x-amz-meta-sha256", st.objectSHA)
			w.WriteHeader(http.StatusOK)
			return
		}
		// GetObject
		if r.Method == http.MethodGet {
			if !st.present {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", st.objectMIME)
			w.Header().Set("Content-Length", strconv.Itoa(len(st.objectData)))
			_, _ = w.Write(st.objectData)
			return
		}
		// InitiateMultipartUpload (POST /test-bucket/key?uploads=)
		if r.Method == http.MethodPost && r.URL.Query().Has("uploads") {
			st.initCount++
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>test-bucket</Bucket><Key>k</Key><UploadId>`+st.uploadID+`</UploadId></InitiateMultipartUploadResult>`)
			return
		}
		// UploadPart (PUT /test-bucket/key?partNumber=N&uploadId=...)
		if r.Method == http.MethodPut && r.URL.Query().Has("partNumber") {
			if st.noSuchUpload {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `<Error><Code>NoSuchUpload</Code></Error>`)
				return
			}
			n, _ := strconv.Atoi(r.URL.Query().Get("partNumber"))
			body, _ := io.ReadAll(r.Body)
			st.partCount++
			st.parts[n] = body
			if st.onPart != nil {
				st.mu.Unlock()
				st.onPart(n)
				st.mu.Lock()
			}
			w.Header().Set("ETag", `"etag-`+strconv.Itoa(n)+`"`)
			w.WriteHeader(http.StatusOK)
			return
		}
		// CompleteMultipartUpload (POST /test-bucket/key?uploadId=...)
		if r.Method == http.MethodPost && r.URL.Query().Has("uploadId") {
			st.completeHit++
			if st.conflictOnCo {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code></Error>`)
				return
			}
			var combined bytes.Buffer
			for i := 1; i <= len(st.parts); i++ {
				combined.Write(st.parts[i])
			}
			st.objectData = combined.Bytes()
			st.present = true
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><ETag>"final"</ETag></CompleteMultipartUploadResult>`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
}

func testSecrets() Secrets {
	return Secrets{
		Storage: storage.Credentials{
			AccessKeyID:     "synthetic-ak",
			SecretAccessKey: "synthetic-sk",
		},
		Provider: providers.TransferSecrets{
			JWT: "cf-synthetic-jwt",
		},
	}
}

func TestExecuteRejectsInvalidPlanAndNilBridge(t *testing.T) {
	src := writeTestSource(t, []byte("hello"))
	work := t.TempDir()

	if res, err := Execute(context.Background(), Plan{}, src, work, &testBridge{client: &http.Client{}}); err == nil || res.ErrorCode != "UPLOAD_FAILED" {
		t.Fatalf("schema=0 accepted: res=%+v err=%v", res, err)
	}
	if res, err := Execute(context.Background(), Plan{SchemaVersion: 1}, src, work, nil); err == nil || res.ErrorCode != "UPLOAD_FAILED" {
		t.Fatalf("nil bridge accepted: res=%+v err=%v", res, err)
	}
	if _, err := Execute(context.Background(), Plan{SchemaVersion: 1, Operation: "unknown"}, src, work, &testBridge{client: nil}); err == nil {
		t.Fatal("nil http client accepted")
	}
	if _, err := Execute(context.Background(), Plan{SchemaVersion: 1, Operation: "storage-object", Provider: &providers.TransferPlan{}, Storage: &StoragePlan{}}, src, work, &testBridge{client: &http.Client{}}); err == nil {
		t.Fatal("both provider and storage accepted")
	}
	if _, err := Execute(context.Background(), Plan{SchemaVersion: 1, Operation: "storage-object"}, filepath.Join(t.TempDir(), "missing"), work, &testBridge{client: &http.Client{}}); err == nil {
		t.Fatal("missing source accepted")
	}
	emptySrc := writeTestSource(t, []byte{})
	if _, err := Execute(context.Background(), Plan{SchemaVersion: 1, Operation: "storage-object"}, emptySrc, work, &testBridge{client: &http.Client{}}); err == nil {
		t.Fatal("empty source accepted")
	}
}

func TestExecuteCredentialsFailureStopsBeforeNetwork(t *testing.T) {
	src := writeTestSource(t, []byte("hello"))
	work := t.TempDir()
	called := false
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, errors.New("unexpected network")
	})}
	res, err := Execute(context.Background(), Plan{SchemaVersion: 1, Operation: "storage-object"}, src, work, &testBridge{
		credErr: errors.New("creds denied"),
		client:  client,
	})
	if err == nil || res.ErrorCode != "UPLOAD_FAILED" || called {
		t.Fatalf("expected credentials error before network, res=%+v err=%v called=%v", res, err, called)
	}
	entries, _ := os.ReadDir(work)
	if len(entries) != 0 {
		t.Fatalf("work dir not cleaned: %v", entries)
	}
}

func TestStorageExecuteReusesAlreadyPresentRemoteObject(t *testing.T) {
	data := []byte("existing-object")
	st := &mockS3State{
		present:     true,
		objectData:  data,
		objectOwner: "owner-1",
		objectSHA:   sha256Hex(data),
		objectMIME:  "image/png",
	}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	plan := makeS3Plan(srv.URL, "assets/existing.png", data, "image/png")
	src := writeTestSource(t, data)
	res, err := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err != nil || !res.Verified || st.initCount != 0 || st.partCount != 0 {
		t.Fatalf("expected remote object reuse, res=%+v err=%v init=%d part=%d", res, err, st.initCount, st.partCount)
	}
}

func TestStorageExecuteReconcileOnlyBehavior(t *testing.T) {
	data := []byte("reconcile-payload")
	st := &mockS3State{present: false}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	plan := makeS3Plan(srv.URL, "assets/rec.pdf", data, "application/pdf")
	plan.Storage.ReconcileOnly = true
	// ReconcileOnly should not even require reading source.bin.
	res, err := Execute(context.Background(), plan, filepath.Join(t.TempDir(), "absent"), t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err == nil || res.ErrorCode != "OBJECT_MISMATCH" || st.initCount != 0 {
		t.Fatalf("ReconcileOnly absent: res=%+v err=%v init=%d", res, err, st.initCount)
	}

	st.present = true
	st.objectData = data
	st.objectOwner = "owner-1"
	st.objectSHA = sha256Hex(data)
	st.objectMIME = "application/pdf"
	res, err = Execute(context.Background(), plan, filepath.Join(t.TempDir(), "absent"), t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err != nil || !res.Verified {
		t.Fatalf("ReconcileOnly present: res=%+v err=%v", res, err)
	}
}

func TestStorageExecuteLocalSourceDigestMismatchPrevented(t *testing.T) {
	expectedData := []byte("expected-bytes")
	actualData := []byte("corrupt!-bytes")
	st := &mockS3State{present: false}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	plan := makeS3Plan(srv.URL, "assets/bad.bin", expectedData, "application/octet-stream")
	src := writeTestSource(t, actualData)
	res, err := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err == nil || res.ErrorCode != "OBJECT_MISMATCH" || st.initCount != 0 {
		t.Fatalf("expected OBJECT_MISMATCH before Write, res=%+v err=%v init=%d", res, err, st.initCount)
	}
}

func TestStorageExecuteRejectsNonHTTPSAndIdentityMismatch(t *testing.T) {
	data := []byte("hello")
	src := writeTestSource(t, data)
	bridge := &testBridge{secrets: testSecrets(), client: &http.Client{}}

	cases := []func(*Plan){
		func(p *Plan) { p.Storage.Driver = "local-bundle" },
		func(p *Plan) { p.Storage.Identity = "wrong" },
		func(p *Plan) { p.Storage.Expected.SHA256 = "not-hex" },
		func(p *Plan) { p.Storage.Expected.Size = (200 << 20) + 1 },
		func(p *Plan) {
			p.Storage.Config.Endpoint = "http://insecure.example"
			p.Storage.Identity = storage.Identity("s3", p.Storage.Config)
		},
		func(p *Plan) {
			p.Storage.VerifyDelivery = true
			p.Storage.URL = "http://insecure.example/assets/k"
		},
	}
	for i, mutate := range cases {
		p := makeS3Plan("https://objects.example", "assets/k", data, "application/octet-stream")
		mutate(&p)
		if _, err := Execute(context.Background(), p, src, t.TempDir(), bridge); err == nil {
			t.Errorf("case %d accepted invalid storage plan", i)
		}
	}
}

func TestStorageExecuteMultipartCheckpointsAndResume(t *testing.T) {
	// 11 MiB -> 3 parts (5 MiB, 5 MiB, 1 MiB)
	data := bytes.Repeat([]byte("A"), 11*1024*1024)
	st := &mockS3State{
		objectOwner: "owner-1",
		objectSHA:   sha256Hex(data),
		objectMIME:  "application/octet-stream",
	}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	plan := makeS3Plan(srv.URL, "assets/large.bin", data, "application/octet-stream")
	src := writeTestSource(t, data)

	var recorded []BridgeCheckpoint
	res, err := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
		checkpoint: func(_ context.Context, cp BridgeCheckpoint) error {
			recorded = append(recorded, cp)
			return nil
		},
	})
	if err != nil || !res.Verified {
		t.Fatalf("multipart upload failed: res=%+v err=%v", res, err)
	}
	if len(recorded) != 4 || len(recorded[3].Parts) != 3 || st.initCount != 1 || st.partCount != 3 {
		t.Fatalf("unexpected multipart counts: checkpoints=%d init=%d parts=%d", len(recorded), st.initCount, st.partCount)
	}

	// Resume from parts 1 & 2 already completed; only part 3 should upload.
	st.present = false
	st.initCount = 0
	st.partCount = 0
	st.parts = map[int][]byte{
		1: data[:5*1024*1024],
		2: data[5*1024*1024 : 10*1024*1024],
	}
	plan.Storage.Checkpoint = &storage.Checkpoint{
		Version:  1,
		Identity: plan.Storage.Identity,
		Key:      plan.Storage.Key,
		SHA256:   plan.Storage.Expected.SHA256,
		Size:     plan.Storage.Expected.Size,
		UploadID: "upload-1",
		Parts:    []storage.Part{{Number: 1, ETag: `"etag-1"`}, {Number: 2, ETag: `"etag-2"`}},
	}
	res2, err2 := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err2 != nil || !res2.Verified || st.initCount != 0 || st.partCount != 1 {
		t.Fatalf("resume failed: res=%+v err=%v init=%d parts=%d", res2, err2, st.initCount, st.partCount)
	}
}

func TestStorageExecuteRejectsCorruptCheckpointAndAbortsOnSaveFailure(t *testing.T) {
	data := []byte("small-payload")
	st := &mockS3State{present: false}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	plan := makeS3Plan(srv.URL, "assets/file.bin", data, "application/octet-stream")
	src := writeTestSource(t, data)
	plan.Storage.Checkpoint = &storage.Checkpoint{
		Version:  1,
		Identity: plan.Storage.Identity,
		Key:      plan.Storage.Key,
		SHA256:   plan.Storage.Expected.SHA256,
		Size:     plan.Storage.Expected.Size,
		UploadID: "u1",
		Parts:    []storage.Part{{Number: 2, ETag: "bad-gap"}},
	}
	res, err := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err == nil || res.ErrorCode != "OBJECT_MISMATCH" {
		t.Fatalf("corrupt checkpoint: res=%+v err=%v", res, err)
	}

	plan.Storage.Checkpoint = nil
	res2, err2 := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
		checkpoint: func(context.Context, BridgeCheckpoint) error {
			return errors.New("lease lost")
		},
	})
	if err2 == nil || st.partCount != 0 {
		t.Fatalf("checkpoint failure did not abort before part upload: res=%+v err=%v parts=%d", res2, err2, st.partCount)
	}
}

func TestStorageExecuteMapsWriteConflictAndVerifyDelivery(t *testing.T) {
	data := []byte("video-bytes")
	st := &mockS3State{
		objectOwner:  "owner-1",
		objectSHA:    sha256Hex(data),
		objectMIME:   "video/mp4",
		conflictOnCo: true,
	}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	plan := makeS3Plan(srv.URL, "assets/clip.mp4", data, "video/mp4")
	src := writeTestSource(t, data)
	res, err := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err == nil || res.ErrorCode != "OBJECT_MISMATCH" {
		t.Fatalf("S3 412 WriteConflict: res=%+v err=%v, want OBJECT_MISMATCH", res, err)
	}

	// Now succeed and exercise VerifyDelivery (HEAD + Range 206 for video under a public HTTPS CDN domain).
	st.conflictOnCo = false
	cfg := storage.Config{
		Endpoint:       srv.URL,
		Bucket:         "test-bucket",
		Prefix:         "assets",
		PublicBaseURL:  "https://cdn.example.test/public",
		ForcePathStyle: true,
	}
	plan.Storage.Config = cfg
	plan.Storage.Identity = storage.Identity("s3", cfg)
	plan.Storage.URL = cfg.PublicBaseURL + "/assets/clip.mp4"
	plan.Storage.VerifyDelivery = true
	plan.Storage.Download = true
	baseClient := srv.Client()
	origTransport := baseClient.Transport
	cdnClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "cdn.example.test" {
			cloned := r.Clone(r.Context())
			cloned.URL.Scheme = "https"
			cloned.URL.Host = strings.TrimPrefix(srv.URL, "https://")
			return origTransport.RoundTrip(cloned)
		}
		return origTransport.RoundTrip(r)
	})}
	res2, err2 := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  cdnClient,
	})
	if err2 != nil || !res2.Verified {
		t.Fatalf("VerifyDelivery failed: res=%+v err=%v", res2, err2)
	}
}

func TestStorageExecuteContextCancellation(t *testing.T) {
	data := []byte("cancel-payload")
	ctx, cancel := context.WithCancel(context.Background())
	st := &mockS3State{
		onPart: func(int) {
			cancel()
		},
	}
	srv := newMockS3Server(t, st)
	defer srv.Close()

	work := t.TempDir()
	plan := makeS3Plan(srv.URL, "assets/cancel.bin", data, "application/octet-stream")
	src := writeTestSource(t, data)
	res, err := Execute(ctx, plan, src, work, &testBridge{
		secrets: testSecrets(),
		client:  srv.Client(),
	})
	if err == nil || res.ErrorCode != "UPLOAD_CANCELLED" {
		t.Fatalf("expected UPLOAD_CANCELLED, res=%+v err=%v", res, err)
	}
	entries, _ := os.ReadDir(work)
	if len(entries) != 0 {
		t.Fatalf("work dir leaked after cancel: %v", entries)
	}
}

func TestStorageExecuteBlocksPrivateIPsAndRedirects(t *testing.T) {
	data := []byte("ssrf-check")
	src := writeTestSource(t, data)
	plan := makeS3Plan("https://127.0.0.1:4444", "assets/ssrf.bin", data, "application/octet-stream")
	if _, err := Execute(context.Background(), plan, src, t.TempDir(), &testBridge{
		secrets: testSecrets(),
		client:  storage.HTTPClient(false, ""),
	}); err == nil {
		t.Fatal("private IP endpoint was allowed")
	}

	redirTargetHit := atomic.Bool{}
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirTargetHit.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redir := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redir.Close()
	c := storage.HTTPClient(true, "127.0.0.1/32")
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, redir.URL, nil)
	if _, err := c.Do(req); err == nil || redirTargetHit.Load() {
		t.Fatalf("redirect was followed: err=%v hit=%v", err, redirTargetHit.Load())
	}
}

func makeArtifactZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "artifact.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProviderExecuteVerifiesArtifactZipAndTransfersCleanly(t *testing.T) {
	zipPath := makeArtifactZip(t, map[string]string{
		"index.html": "<h1>ok</h1>",
	})
	idxBytes := []byte("<h1>ok</h1>")
	files := []build.File{{Path: "index.html", Bytes: int64(len(idxBytes)), SHA256: sha256Hex(idxBytes)}}

	// Inventory mismatch (tampered sha256) must reject before network.
	tampered := make([]build.File, len(files))
	copy(tampered, files)
	tampered[0].SHA256 = strings.Repeat("0", 64)
	badPlan := Plan{
		SchemaVersion: 1,
		Operation:     "cloudflare-assets",
		Provider: &providers.TransferPlan{
			Operation: "cloudflare-assets",
			Files:     tampered,
		},
	}
	networkHit := false
	badClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		networkHit = true
		return nil, errors.New("unexpected")
	})}
	if _, err := Execute(context.Background(), badPlan, zipPath, t.TempDir(), &testBridge{secrets: testSecrets(), client: badClient}); err == nil || networkHit {
		t.Fatalf("tampered inventory not rejected before network: err=%v hit=%v", err, networkHit)
	}

	// Operation mismatch rejected.
	mismatchOp := badPlan
	mismatchOp.Provider = &providers.TransferPlan{Operation: "edgeone-assets", Files: files}
	if _, err := Execute(context.Background(), mismatchOp, zipPath, t.TempDir(), &testBridge{secrets: testSecrets(), client: badClient}); err == nil {
		t.Fatal("operation mismatch accepted")
	}

	// Happy path Cloudflare transfer with mocked HTTPS transport, verifying Directory is not mutated on caller's Plan.
	cfClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"success":true,"result":{}}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-missing"):
			body = `{"success":true,"result":[]}`
		case strings.HasSuffix(r.URL.Path, "/upsert-hashes"):
			body = `{"success":true,"result":true}`
		}
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		return resp, nil
	})}
	cfPlan := Plan{
		SchemaVersion: 1,
		Operation:     "cloudflare-assets",
		Provider: &providers.TransferPlan{
			Operation: "cloudflare-assets",
			Files:     files,
		},
	}
	work := t.TempDir()
	res, err := Execute(context.Background(), cfPlan, zipPath, work, &testBridge{secrets: testSecrets(), client: cfClient})
	if err != nil || !res.Verified || len(res.Manifest) != 1 {
		t.Fatalf("Cloudflare transfer failed: res=%+v err=%v", res, err)
	}
	if cfPlan.Provider.Directory != "" {
		t.Fatalf("caller Plan.Provider.Directory was mutated: %q", cfPlan.Provider.Directory)
	}
	entries, _ := os.ReadDir(work)
	if len(entries) != 0 {
		t.Fatalf("work dir leaked: %v", entries)
	}
}
