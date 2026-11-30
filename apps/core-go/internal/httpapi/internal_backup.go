package httpapi

import (
	"crypto/subtle"
	"net"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

// registerInternalBackup exposes one internal-network-only endpoint for the
// update sidecar. It exists because only the core can take a consistent SQLite
// snapshot of the database it owns; the sidecar never mounts /data.
func (a *App) registerInternalBackup() {
	if a.options.InternalToken == "" {
		return
	}
	a.mux.HandleFunc("POST /internal/backup", func(w http.ResponseWriter, r *http.Request) {
		if !isInternalPeer(r.RemoteAddr) {
			writeError(w, apierr.New(403, "FORBIDDEN", "仅允许内部网络访问"))
			return
		}
		provided := r.Header.Get("X-Sedge-Updater-Token")
		if len(provided) != len(a.options.InternalToken) || subtle.ConstantTimeCompare([]byte(provided), []byte(a.options.InternalToken)) != 1 {
			writeError(w, apierr.New(401, "AUTH_REQUIRED", "需要更新边车凭据"))
			return
		}
		receipt, err := a.Operations.CreateBackup(r.Context())
		if err != nil {
			writeError(w, apierr.New(503, "BACKUP_FAILED", "更新前备份失败，请检查数据目录空间"))
			return
		}
		writeJSON(w, 200, map[string]any{"data": receipt})
	})
}

func isInternalPeer(remoteAddr string) bool {
	if remoteAddr == "" {
		return true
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
