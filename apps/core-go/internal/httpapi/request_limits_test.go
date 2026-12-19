package httpapi

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

func limitsApp(t *testing.T, options Options) *App {
	t.Helper()
	db, e := database.Open(filepath.Join(t.TempDir(), "test.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	app, e := New(db, options)
	if e != nil {
		t.Fatal(e)
	}
	return app
}
func TestRequestAdmissionDoesNotBufferStreamingResponses(t *testing.T) {
	app := limitsApp(t, Options{MaxRequests: 1, RequestTimeout: 5 * time.Second})
	release := make(chan struct{})
	app.mux.HandleFunc("GET /stream-test", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "last\n")
	})
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	res, e := http.Get(server.URL + "/stream-test")
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	first := make([]byte, 6)
	if _, e = io.ReadFull(res.Body, first); e != nil || string(first) != "first\n" {
		t.Fatal(e, string(first))
	}
	busy, e := http.Get(server.URL + "/api/public/subjects/missing")
	if e != nil {
		t.Fatal(e)
	}
	bytes, _ := io.ReadAll(busy.Body)
	busy.Body.Close()
	if busy.StatusCode != 503 || busy.Header.Get("Retry-After") != "1" || !strings.Contains(string(bytes), "SERVER_BUSY") {
		t.Fatal(busy.StatusCode, string(bytes))
	}
	// /health must bypass public admission slots and remain 200.
	health, e := http.Get(server.URL + "/health")
	if e != nil {
		t.Fatal(e)
	}
	health.Body.Close()
	if health.StatusCode != 200 {
		t.Fatalf("expected /health 200 while slots saturated, got %d", health.StatusCode)
	}
	close(release)
	bytes, e = io.ReadAll(res.Body)
	if e != nil || string(bytes) != "last\n" {
		t.Fatal(e, string(bytes))
	}
	if app.metrics.rejected.Load() != 1 {
		t.Fatal("missing admission metric")
	}
}
func TestRequestDeadlineCancelsHandlerAndReleasesAdmission(t *testing.T) {
	app := limitsApp(t, Options{MaxRequests: 1, RequestTimeout: 30 * time.Millisecond})
	app.route("GET /deadline-test", false, func(r *http.Request) (response, error) { <-r.Context().Done(); return response{}, r.Context().Err() })
	recorder := httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/deadline-test", nil))
	if recorder.Code != 504 || !strings.Contains(recorder.Body.String(), "REQUEST_TIMEOUT") {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
	if app.metrics.active.Load() != 0 || app.metrics.timedOut.Load() != 1 || len(app.requestSlots) != 0 {
		t.Fatal("request quota was not released")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder = httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/health", nil).WithContext(ctx))
	if len(app.requestSlots) != 0 {
		t.Fatal("cancelled request leaked quota")
	}
}
func TestMetricsRequiresAnAdministrativeSession(t *testing.T) {
	app := limitsApp(t, Options{})
	recorder := httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/api/admin/metrics", nil))
	if recorder.Code != 401 {
		t.Fatal(recorder.Code, recorder.Body.String())
	}
}

func TestSocketDeadlineSurvivesUnreadBodyDrainAndBusyResponse(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprint(busy), func(t *testing.T) {
			app := limitsApp(t, Options{MaxRequests: 1, RequestTimeout: 50 * time.Millisecond})
			if busy {
				app.requestSlots <- struct{}{}
				defer func() { <-app.requestSlots }()
			}
			server := httptest.NewServer(app.Handler())
			defer server.Close()
			connection, e := net.Dial("tcp", server.Listener.Addr().String())
			if e != nil {
				t.Fatal(e)
			}
			defer connection.Close()
			connection.SetDeadline(time.Now().Add(time.Second))
			if _, e = io.WriteString(connection, "GET /api/public/subjects/missing HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10\r\n\r\nx"); e != nil {
				t.Fatal(e)
			}
			reply, e := http.ReadResponse(bufio.NewReader(connection), nil)
			if e != nil {
				t.Fatal("handler returned but unread body drain outlived socket deadline", e)
			}
			defer reply.Body.Close()
			expected := 404
			if busy {
				expected = 503
			}
			if reply.StatusCode != expected {
				t.Fatal(reply.StatusCode)
			}
		})
	}
}

func TestLongTransferRoutesAreRecognized(t *testing.T) {
	cases := []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/admin/backups/123e4567-e89b-12d3-a456-426614174000", true},
		{"GET", "/api/admin/backups", false},
		{"GET", "/api/admin/export", true},
		{"POST", "/api/admin/themes/install", true},
		{"POST", "/api/admin/media", true},
		{"PUT", "/api/admin/assets/uploads/id-1/parts/0", true},
		{"PUT", "/api/agent/v1/uploads/id-1/parts/0", true},
		{"GET", "/api/admin/contents", false},
		{"POST", "/api/admin/backups", true},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if got := isLongTransferRoute(r); got != tc.want {
			t.Fatalf("%s %s: got %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestUnauthenticatedLongTransferDoesNotGetLongDeadline(t *testing.T) {
	app := limitsApp(t, Options{MaxRequests: 2, RequestTimeout: 120 * time.Second})
	var gotRemaining time.Duration
	started := time.Now()
	app.requestBounds(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("expected request deadline")
		}
		gotRemaining = deadline.Sub(started)
		w.WriteHeader(http.StatusUnauthorized)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/admin/media", nil))
	if gotRemaining > 15*time.Second {
		t.Fatalf("unauthenticated long-transfer route received excessive deadline: %v", gotRemaining)
	}
}

func TestChunkedBodyExceedingMiddlewareLimitIsRejected(t *testing.T) {
	app := limitsApp(t, Options{})
	app.mux.HandleFunc("POST /api/test-limit", func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	pr, pw := io.Pipe()
	go func() {
		buf := make([]byte, 1<<20)
		for range 17 {
			if _, err := pw.Write(buf); err != nil {
				return
			}
		}
		_ = pw.Close()
	}()
	req := httptest.NewRequest("POST", "/api/test-limit", pr)
	req.ContentLength = -1
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized chunked body, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHealthBypassesMaintenanceGateAndInternalBackupBypassesPublicSlots(t *testing.T) {
	app := limitsApp(t, Options{MaxRequests: 1, InternalToken: "test-internal-token"})
	app.requestSlots <- struct{}{}
	defer func() { <-app.requestSlots }()

	// /internal/backup must bypass the saturated public slot pool (reaches auth check -> 401 instead of 503 SERVER_BUSY).
	req := httptest.NewRequest(http.MethodPost, "/internal/backup", nil)
	req.RemoteAddr = "127.0.0.1:4321"
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected /internal/backup to bypass public slots and return 401, got %d: %s", rec.Code, rec.Body.String())
	}

	// /health must still return 200 when maintenance gate is closed.
	app.DB.Maintenance.Close()
	defer app.DB.Maintenance.Open()
	hrec := httptest.NewRecorder()
	app.Handler().ServeHTTP(hrec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if hrec.Code != http.StatusOK {
		t.Fatalf("expected /health 200 during maintenance, got %d: %s", hrec.Code, hrec.Body.String())
	}
}

func TestViewLimiterRateAndDedup(t *testing.T) {
	var l viewLimiter
	now := time.Now()
	for i := 0; i < viewRateMax; i++ {
		if !l.allow("203.0.113.10", now) {
			t.Fatalf("unexpected deny at request %d", i+1)
		}
	}
	if l.allow("203.0.113.10", now) {
		t.Fatal("expected request beyond viewRateMax to be denied")
	}
	if !l.allow("203.0.113.11", now) {
		t.Fatal("separate IP must have its own bucket")
	}
	if l.hasSeen("sub-1", "actor-1", "2026-12-19") {
		t.Fatal("unseen view reported as seen")
	}
	l.markSeen("sub-1", "actor-1", "2026-12-19")
	if !l.hasSeen("sub-1", "actor-1", "2026-12-19") {
		t.Fatal("marked view must be seen on same day")
	}
	if l.hasSeen("sub-1", "actor-1", "2026-12-20") {
		t.Fatal("marked view must expire on next day")
	}
}
