package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

// registerInternalBackup exposes one internal-network-only endpoint for the
// update sidecar. It exists because only the core can take a consistent SQLite
// snapshot of the database it owns; the sidecar never mounts /data.
func (a *App) registerInternalBackup() {
	if a.options.InternalToken == "" {
		return
	}
	var mu sync.Mutex
	a.mux.HandleFunc("POST /internal/backup", func(w http.ResponseWriter, r *http.Request) {
		if !isInternalPeer(r.RemoteAddr) || hasProxyHeaders(r.Header) {
			writeError(w, apierr.New(403, "FORBIDDEN", "仅允许内部网络访问"))
			return
		}
		provided := r.Header.Get("X-Sedge-Updater-Token")
		if len(provided) != len(a.options.InternalToken) || subtle.ConstantTimeCompare([]byte(provided), []byte(a.options.InternalToken)) != 1 {
			writeError(w, apierr.New(401, "AUTH_REQUIRED", "需要更新边车凭据"))
			return
		}
		if !mu.TryLock() {
			writeError(w, apierr.New(409, "BACKUP_IN_PROGRESS", "已有备份任务正在进行，请稍后重试"))
			return
		}
		defer mu.Unlock()
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		receipt, err := a.Operations.CreateBackup(ctx)
		if err != nil {
			var typed *apierr.Error
			if errors.As(err, &typed) && typed.Code == "BACKUP_IN_PROGRESS" {
				writeError(w, typed)
				return
			}
			writeError(w, apierr.New(503, "BACKUP_FAILED", "更新前备份失败，请检查数据目录空间"))
			return
		}
		writeJSON(w, 200, map[string]any{"data": receipt})
	})
}

func hasProxyHeaders(h http.Header) bool {
	return len(h.Values("X-Forwarded-For")) > 0 ||
		len(h.Values("Forwarded")) > 0 ||
		len(h.Values("X-Real-IP")) > 0 ||
		len(h.Values("X-Forwarded-Host")) > 0 ||
		len(h.Values("X-Forwarded-Proto")) > 0
}

func isInternalPeer(remoteAddr string) bool {
	if remoteAddr == "" {
		return false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}
