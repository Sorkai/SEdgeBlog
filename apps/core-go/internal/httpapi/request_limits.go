package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
)

type requestMetrics struct {
	total    atomic.Int64
	active   atomic.Int64
	rejected atomic.Int64
	timedOut atomic.Int64
}

// recoverPanics is the outermost middleware: a handler panic becomes the same
// structured 500 as any other internal failure. The stack and the request id
// stay in the log; the client only receives the request id.
func (a *App) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strconv.Itoa(os.Getpid()) + "-" + strconv.FormatUint(a.requestIDs.Add(1), 36)
		w.Header().Set("X-Request-Id", id)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("http handler panic", "requestId", id, "method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				writeError(w, apierr.New(500, "INTERNAL", "服务暂时不可用，请稍后重试"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

const longTransferTimeout = 15 * time.Minute

func isLongTransferRoute(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet:
		if p == "/api/admin/export" {
			return true
		}
		if rest, ok := strings.CutPrefix(p, "/api/admin/backups/"); ok && rest != "" && !strings.Contains(rest, "/") {
			return true
		}
	case http.MethodPost:
		return p == "/api/admin/themes/install" || p == "/api/admin/media" || p == "/api/admin/backups"
	case http.MethodPut:
		return strings.Contains(p, "/parts/") && (strings.HasPrefix(p, "/api/admin/assets/uploads/") || strings.HasPrefix(p, "/api/agent/v1/uploads/"))
	}
	return false
}

// Bound admission without buffering responses or spawning uncancellable handlers.
// Database and executor operations observe the request deadline; socket deadlines
// also bound clients that stop reading or writing a streaming body. Long backup
// downloads and archive/part uploads receive a wider deadline so slow links are
// not cut off at the default API timeout.
func bypassesPublicRequestSlots(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/internal/backup"
}

func (a *App) isAuthenticatedForLongTransfer(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/agent/v1/") {
		p, err := a.Security.AuthenticateAgent(r)
		return err == nil && p != nil
	}
	p, err := a.Security.Session(r)
	return err == nil && p != nil
}

func (a *App) requestBounds(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timeout := a.options.RequestTimeout
		if isLongTransferRoute(r) {
			if a.isAuthenticatedForLongTransfer(r) {
				if timeout < longTransferTimeout {
					timeout = longTransferTimeout
				}
			} else if timeout > 10*time.Second {
				// Prevent unauthenticated callers from pinning shared request slots
				// for the 15-minute transfer window before reaching auth middleware.
				timeout = 10 * time.Second
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		control := http.NewResponseController(w)
		_ = control.SetReadDeadline(deadline)
		_ = control.SetWriteDeadline(deadline.Add(time.Second))
		a.metrics.total.Add(1)
		bypass := bypassesPublicRequestSlots(r)
		if !bypass {
			select {
			case a.requestSlots <- struct{}{}:
			default:
				a.metrics.rejected.Add(1)
				w.Header().Set("Retry-After", "1")
				writeError(w, apierr.New(503, "SERVER_BUSY", "服务器正在处理其他请求，请稍后重试"))
				return
			}
		}
		a.metrics.active.Add(1)
		defer func() {
			if !bypass {
				<-a.requestSlots
			}
			a.metrics.active.Add(-1)
		}()

		defer func() {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				a.metrics.timedOut.Add(1)
			}
		}()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) registerMetrics() {
	a.route("GET /api/admin/metrics", true, func(r *http.Request) (response, error) {
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		return response{Data: map[string]any{
			"requestsTotal":    a.metrics.total.Load(),
			"requestsActive":   a.metrics.active.Load(),
			"requestsRejected": a.metrics.rejected.Load(),
			"requestsTimedOut": a.metrics.timedOut.Load(),
			"goHeapBytes":      memory.HeapAlloc,
			"goGoroutines":     runtime.NumGoroutine(),
		}}, nil
	})
}
