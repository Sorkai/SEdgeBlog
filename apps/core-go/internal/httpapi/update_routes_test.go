package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

func TestUpdatesStatusReturnsUnmanagedWhenSocketAbsent(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	db, e := database.Open(filepath.Join(root, "site.sqlite"), database.Options{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	if _, e = db.Exec(ctx, "INSERT INTO admins VALUES('owner','synthetic-password-unusable')"); e != nil {
		t.Fatal(e)
	}
	app, e := New(db, Options{
		Security: security.Options{Origins: []string{"http://localhost"}, RPID: "localhost"},
		Updates: UpdateOptions{
			Version: "v1.0.0",
			Client:  updater.NewClient(filepath.Join(root, "absent.sock")),
		},
		InternalToken: strings.Repeat("a", 64),
		DataDir:       root,
	})
	if e != nil {
		t.Fatal(e)
	}
	owner, e := app.Security.ResolveActor(ctx, "owner")
	if e != nil {
		t.Fatal(e)
	}
	token, csrf := "synthetic-update-session", "synthetic-update-csrf"
	hash := cryptox.SHA256(token)
	if _, e = db.Exec(ctx, "INSERT INTO sessions VALUES(?,?,?,?)", hash, owner.Username, csrf, time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)); e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(ctx, "INSERT INTO session_security VALUES(?,?,?,?,?,?,?,?)", hash, "password", database.Now(), database.Now(), owner.SecurityVersion, owner.PermissionsVersion, "fixture", owner.AccountID); e != nil {
		t.Fatal(e)
	}
	w := themeCall(app, token, csrf, "GET", "/api/admin/updates/status", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"managed":false`) {
		t.Fatalf("GET /api/admin/updates/status = %d %s, want 200 managed:false", w.Code, w.Body.String())
	}

	// Empty RemoteAddr must be denied on /internal/backup.
	req := httptest.NewRequest(http.MethodPost, "/internal/backup", nil)
	req.RemoteAddr = ""
	req.Header.Set("X-Sedge-Updater-Token", strings.Repeat("a", 64))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("POST /internal/backup empty RemoteAddr = %d, want 403", rec.Code)
	}

	// Loopback with valid token succeeds.
	req2 := httptest.NewRequest(http.MethodPost, "/internal/backup", nil)
	req2.RemoteAddr = "127.0.0.1:4444"
	req2.Header.Set("X-Sedge-Updater-Token", strings.Repeat("a", 64))
	rec2 := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("POST /internal/backup loopback = %d %s, want 200", rec2.Code, rec2.Body.String())
	}

	// Requests carrying reverse-proxy forwarding headers must be denied even from 127.0.0.1.
	for _, hdr := range []string{"X-Forwarded-For", "Forwarded", "X-Real-IP", "X-Forwarded-Host"} {
		reqProxy := httptest.NewRequest(http.MethodPost, "/internal/backup", nil)
		reqProxy.RemoteAddr = "127.0.0.1:4444"
		reqProxy.Header.Set("X-Sedge-Updater-Token", strings.Repeat("a", 64))
		reqProxy.Header.Set(hdr, "203.0.113.10")
		recProxy := httptest.NewRecorder()
		app.Handler().ServeHTTP(recProxy, reqProxy)
		if recProxy.Code != 403 {
			t.Fatalf("POST /internal/backup with %s = %d, want 403", hdr, recProxy.Code)
		}
	}
}
