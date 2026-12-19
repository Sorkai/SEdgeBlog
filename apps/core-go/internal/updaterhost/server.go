package updaterhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

// Serve listens on the Unix socket only. There is no TCP listener: the socket
// is mounted into the core container and nowhere else.
func Serve(ctx context.Context, engine *Engine, socket string) error {
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		return err
	}
	// A leftover socket from a killed process would make Listen fail forever.
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("updater socket path is not a socket")
		}
		_ = os.Remove(socket)
	}
	// net.Listen creates the socket file with 0777&^umask and the 0600 chmod
	// below only runs afterwards, so a permissive container umask would leave a
	// window where any local user could connect. Narrow the umask for the
	// create itself; the sidecar writes nothing else that needs a wider mode.
	previous := syscall.Umask(0077)
	listener, err := net.Listen("unix", socket)
	syscall.Umask(previous)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	server := &http.Server{
		Handler:           recoverPanics(routes(engine)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32768,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	slog.Info("updater listening", "socket", socket)
	if err = server.Serve(listener); errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				slog.Error("updater handler panic", "method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				fail(w, http.StatusInternalServerError, "UPDATER_FAILED", "更新服务暂时不可用")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func routes(engine *Engine) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		status, err := engine.Status(r.Context())
		write(w, status, err)
	})
	mux.HandleFunc("GET /v1/check", func(w http.ResponseWriter, r *http.Request) {
		result, err := engine.Check(r.Context())
		write(w, result, err)
	})
	mux.HandleFunc("POST /v1/apply", func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			fail(w, 400, "INVALID_REQUEST", "请求格式无效")
			return
		}
		var request updater.ApplyRequest
		if json.Unmarshal(raw, &request) != nil || !updater.StableTag(request.Tag) {
			fail(w, 400, "INVALID_TAG", "只能安装 vX.Y.Z 稳定版本")
			return
		}
		run, err := engine.Apply(r.Context(), request.Tag)
		if err != nil {
			writeError(w, err)
			return
		}
		write(w, run, nil)
	})
	mux.HandleFunc("GET /v1/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		run, err := engine.Run(r.Context(), r.PathValue("id"))
		write(w, run, err)
	})
	return mux
}

func write(w http.ResponseWriter, value any, err error) {
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	var failure *updater.Error
	if errors.As(err, &failure) {
		fail(w, http.StatusConflict, failure.Code, failure.Message)
		return
	}
	if errors.Is(err, updater.Unavailable) {
		fail(w, http.StatusServiceUnavailable, "UPDATER_UNAVAILABLE", "更新边车尚未就绪")
		return
	}
	slog.Error("updater request failed", "error", err.Error())
	fail(w, http.StatusInternalServerError, "UPDATER_FAILED", "更新服务暂时不可用")
}

func fail(w http.ResponseWriter, status int, code, message string) {
	if strings.ContainsAny(message, "\r\n") {
		message = "更新服务暂时不可用"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(updater.Error{Code: code, Message: message})
}
