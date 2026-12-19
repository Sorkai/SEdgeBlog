package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
)

func TestCleanupExpiredStatePrunesOnlyExpiredRows(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "cleanup.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app, err := New(db, Options{Security: security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"}})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	const isoFmt = "2006-01-02T15:04:05.000Z"
	oldISO := now.Add(-48 * time.Hour).Format(isoFmt)
	futureISO := now.Add(24 * time.Hour).Format(isoFmt)
	veryOldISO := now.Add(-120 * 24 * time.Hour).Format(isoFmt)
	recentISO := now.Add(-24 * time.Hour).Format(isoFmt)

	digest := strings.Repeat("a", 64)
	stmts := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO admins VALUES('owner','unused')", nil},
		{"INSERT INTO rate_limits VALUES('expired',5,?)", []any{now.Add(-time.Minute).UnixMilli()}},
		{"INSERT INTO rate_limits VALUES('active',1,?)", []any{now.Add(time.Minute).UnixMilli()}},
		{"INSERT INTO visitors VALUES('v-old',?)", []any{oldISO}},
		{"INSERT INTO visitors VALUES('v-new',?)", []any{futureISO}},
		{"INSERT INTO sessions VALUES('s-old','owner','c1',?)", []any{oldISO}},
		{"INSERT INTO sessions VALUES('s-new','owner','c2',?)", []any{futureISO}},
		{"INSERT INTO session_security VALUES('s-old','password',?,?,1,1,'d1','a1')", []any{oldISO, oldISO}},
		{"INSERT INTO session_security VALUES('s-new','password',?,?,1,1,'d2','a1')", []any{recentISO, recentISO}},
		{"INSERT INTO themes VALUES(?,'sedge.test','1.0.0','{}','{}',?,1,1,'fixture')", []any{digest, recentISO}},
		{"INSERT INTO theme_previews VALUES('prev-1','ready','{}','fp',1,?,1,?,?,NULL,NULL,NULL)", []any{digest, recentISO, futureISO}},
		{"INSERT INTO theme_preview_tickets VALUES('t-old','prev-1',?)", []any{oldISO}},
		{"INSERT INTO theme_preview_tickets VALUES('t-new','prev-1',?)", []any{futureISO}},
		{"INSERT INTO theme_preview_sessions VALUES('ps-old','prev-1',?)", []any{oldISO}},
		{"INSERT INTO theme_preview_sessions VALUES('ps-new','prev-1',?)", []any{futureISO}},
		{"INSERT INTO auth_challenges VALUES('ch-old','login',NULL,'e','b',?,0,NULL,1,NULL)", []any{oldISO}},
		{"INSERT INTO auth_challenges VALUES('ch-queued','login',NULL,'e','b',?,0,NULL,1,NULL)", []any{oldISO}},
		{"INSERT INTO auth_challenges VALUES('ch-new','login',NULL,'e','b',?,0,NULL,1,NULL)", []any{futureISO}},
		{"INSERT INTO security_mail_jobs VALUES('mail-1','ch-queued','a1','u@example.test','s','b','queued',?,?,NULL)", []any{oldISO, oldISO}},
		{"INSERT INTO operations VALUES('actor','op-old','h1','{}',?)", []any{veryOldISO}},
		{"INSERT INTO operations VALUES('actor','op-new','h2','{}',?)", []any{recentISO}},
	}
	for _, s := range stmts {
		if _, err = db.Exec(ctx, s.sql, s.args...); err != nil {
			t.Fatalf("%s: %v", s.sql, err)
		}
	}

	if err = app.cleanupExpiredState(ctx, now); err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		table string
		want  int64
	}{
		{"rate_limits", 1},
		{"visitors", 1},
		{"sessions", 1},
		{"session_security", 1},
		{"theme_preview_tickets", 1},
		{"theme_preview_sessions", 1},
		{"auth_challenges", 2}, // ch-queued + ch-new survive
		{"operations", 1},
	}
	for _, c := range checks {
		row, err := db.One(ctx, "SELECT count(*) n FROM "+c.table)
		if err != nil {
			t.Fatal(err)
		}
		if row.Int("n") != c.want {
			t.Fatalf("%s: got %d rows, want %d", c.table, row.Int("n"), c.want)
		}
	}
}

func TestProxyClientIPAndRequestOriginWiredToExtensionsAndSubscriptions(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "proxy.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	app, err := New(db, Options{
		Security: security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"},
		ClientIP: func(r *http.Request) string {
			if v := r.Header.Get("X-Test-Client"); v != "" {
				return v
			}
			return "direct"
		},
		RequestOrigin: func(r *http.Request) string {
			if r.Header.Get("X-Test-Proto") == "https" {
				return "https://" + r.Host
			}
			return "http://" + r.Host
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify extensions and analytics share the injected ClientIP function.
	probe := httptest.NewRequest(http.MethodPost, "/api/public/subscriptions", nil)
	probe.RemoteAddr = "172.18.0.2:1234"
	probe.Header.Set("X-Test-Client", "198.51.100.7")
	if app.Extensions.Options.ClientIP == nil || app.Extensions.Options.ClientIP(probe) != "198.51.100.7" {
		t.Fatal("ClientIP not propagated to extensions service")
	}
	if app.Analytics.Options.ClientIP == nil || app.Analytics.Options.ClientIP(probe) != "198.51.100.7" {
		t.Fatal("ClientIP not propagated to analytics service")
	}

	// Same-origin HTTPS subscription confirm POST behind TLS-terminating proxy must pass origin check.
	req := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", bytes.NewBufferString(`{"token":"invalid"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://blog.example")
	req.Header.Set("X-Test-Proto", "https")
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("expected trusted HTTPS same-origin subscription POST not to return 403, got %d: %s", rec.Code, rec.Body.String())
	}

	// Untrusted HTTP origin must still be rejected with 403 ORIGIN_DENIED.
	bad := httptest.NewRequest(http.MethodPost, "http://blog.example/api/public/subscriptions/confirm", bytes.NewBufferString(`{"token":"invalid"}`))
	bad.Header.Set("Content-Type", "application/json")
	bad.Header.Set("Origin", "https://evil.example")
	bad.Header.Set("X-Test-Proto", "https")
	badRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(badRec, bad)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected cross-origin subscription POST to return 403, got %d: %s", badRec.Code, badRec.Body.String())
	}
}
