// Package executor runs build, render, media and inspect jobs inside the core
// process. There is no controller, no container per task and no lease: one row
// in go_executor_tasks is the durable record, and a bounded worker pool runs it
// with an explicit timeout.
package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/safego"
)

type KindSpec struct {
	Concurrency int
	Timeout     time.Duration
	MaxOutput   int64
	InputLimits map[string]int64
}

var kinds = map[string]KindSpec{
	"build":         {Concurrency: 1, Timeout: 10 * time.Minute, MaxOutput: 96 << 20, InputLimits: map[string]int64{"bundle.json": 16 << 20, "theme.zip": 24 << 20}},
	"render":        {Concurrency: 1, Timeout: 2 * time.Minute, MaxOutput: 8 << 20, InputLimits: map[string]int64{"render.json": 8 << 20}},
	"theme-inspect": {Concurrency: 1, Timeout: 2 * time.Minute, MaxOutput: 4 << 20, InputLimits: map[string]int64{"theme.zip": 24 << 20}},
	"media":         {Concurrency: 1, Timeout: 2 * time.Minute, MaxOutput: 80 << 20, InputLimits: map[string]int64{"image.json": 64 << 10, "source.bin": 15 << 20}},
	"inspect":       {Concurrency: 2, Timeout: 30 * time.Second, MaxOutput: 64 << 10, InputLimits: map[string]int64{"inspect.json": 64 << 10, "source.bin": 200 << 20}},
}

// Options carries the local binary locations. Nothing here is a remote address:
// a missing binary disables its capability and the rest of the blog keeps
// working.
type Options struct {
	Root     string
	Node     string
	CodeRoot string
	Media    string
	FFprobe  string
	WorkRoot string
	Now      func() time.Time
}

type Manager struct {
	DB           *database.Store
	Root         string
	Options      Options
	nodeOnce     sync.Once
	nodeErr      error
	mediaOnce    sync.Once
	mediaOK      bool
	mediaErr     error
	running      map[string]int
	heavyRunning int
	active        map[string]context.CancelFunc
	pendingCancel map[string]bool
	wg            sync.WaitGroup
	mu            sync.Mutex
}

var heavyKinds = map[string]bool{
	"build":         true,
	"theme-inspect": true,
	"media":         true,
}

func New(db *database.Store, options Options) *Manager {
	m := &Manager{
		DB:      db,
		Root:    options.Root,
		Options: options,
		running: map[string]int{},
		active:        map[string]context.CancelFunc{},
		pendingCancel: map[string]bool{},
	}
	if m.Options.Now == nil {
		m.Options.Now = time.Now
	}
	return m
}

func (m *Manager) now() string { return m.Options.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// Available reports whether the local runtime for a kind exists. The admin
// capabilities page uses it; it never claims a processor is ready when the
// binary is missing.
func (m *Manager) Available(kind string) bool {
	if m == nil {
		return false
	}
	switch kind {
	case "build", "render", "theme-inspect":
		m.nodeOnce.Do(func() {
			path := m.Options.Node
			if path == "" {
				path = "node"
			}
			resolved, err := executable(path)
			if err != nil {
				m.nodeErr = err
				return
			}
			if m.Options.CodeRoot == "" {
				m.nodeErr = errors.New("code root missing")
				return
			}
			m.Options.Node = resolved
		})
		return m.nodeErr == nil
	case "media":
		m.checkMedia()
		return m.mediaOK
	case "inspect":
		return true
	default:
		return false
	}
}

func (m *Manager) checkMedia() {
	m.mediaOnce.Do(func() {
		path := m.Options.Media
		if path == "" {
			m.mediaErr = errors.New("media processor not configured")
			return
		}
		resolved, err := executable(path)
		if err != nil {
			m.mediaErr = err
			return
		}
		m.Options.Media = resolved
		m.mediaOK = true
	})
}

func executable(path string) (string, error) {
	if path == "" {
		return "", errors.New("binary missing")
	}
	if !filepath.IsAbs(path) && !strings.ContainsRune(path, filepath.Separator) {
		lookedUp, err := exec.LookPath(path)
		if err != nil {
			return "", errors.New("binary unavailable")
		}
		path = lookedUp
	}
	resolved, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return "", errors.New("binary unavailable")
	}
	return resolved, nil
}

func (m *Manager) spec(kind string) (KindSpec, bool) {
	spec, ok := kinds[kind]
	return spec, ok
}

func (m *Manager) Initialize(ctx context.Context) error {
	if m.DB == nil || m.Root == "" {
		return errors.New("executor configuration required")
	}
	if err := os.MkdirAll(m.Root, 0700); err != nil {
		return err
	}
	// Scratch space for child processes. MkdirTemp needs its parent to exist, and
	// the data volume starts empty on a fresh install: without this every build,
	// render and theme inspection would fail with ENOENT on the first task.
	if m.Options.WorkRoot != "" {
		if err := os.MkdirAll(m.Options.WorkRoot, 0700); err != nil {
			return err
		}
	}
	// The previous process owned every running task. There is no remote worker
	// left to reconcile with, so an interrupted row becomes a retryable failure.
	if _, err := m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='failed',error_code='INTERRUPTED',updated_at=? WHERE state='running'", m.now()); err != nil {
		return err
	}
	m.cleanWorkRoots()
	m.PruneStaleTasks(ctx, 24*time.Hour)
	return nil
}

// PruneStaleTasks deletes leftover input/output directories for terminal
// failed or cancelled tasks older than maxAge while preserving ledger rows.
// Accepted tasks are included: nothing awaits a result for longer than maxAge,
// and the asset pipeline never released its media/inspect task directories, so
// leaving them alone grew the data volume without bound. A stale accepted row
// is first moved to 'released' so a late retry gets the explicit
// EXECUTOR_RELEASED answer instead of an output path that no longer exists.
func (m *Manager) PruneStaleTasks(ctx context.Context, maxAge time.Duration) {
	if m.DB == nil || m.Root == "" || maxAge <= 0 {
		return
	}
	cutoff := m.Options.Now().Add(-maxAge).UTC().Format("2006-01-02T15:04:05.000Z")
	rows, err := m.DB.Query(ctx, "SELECT id,state FROM go_executor_tasks WHERE state IN ('failed','cancelled','accepted') AND updated_at < ?", cutoff)
	if err != nil {
		slog.Warn("failed to query stale executor tasks", "error", err.Error())
		return
	}
	for _, row := range rows {
		id := row.String("id")
		if id == "" || strings.ContainsAny(id, "/\\") {
			continue
		}
		if row.String("state") == "accepted" {
			if _, err = m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='released',output_path='',updated_at=? WHERE id=? AND state='accepted'", m.now(), id); err != nil {
				slog.Warn("failed to release stale accepted executor task", "id", id, "error", err.Error())
				continue
			}
		}
		dir := filepath.Join(m.Root, id)
		if _, statErr := os.Lstat(dir); statErr == nil {
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				slog.Warn("failed to prune stale executor task directory", "id", id, "error", rmErr.Error())
			}
		}
	}
}

// cleanWorkRoots removes leftover scratch directories at startup. Task inputs
// and outputs live under Root and are left untouched here.
func (m *Manager) cleanWorkRoots() {
	if m.Options.WorkRoot == "" {
		return
	}
	entries, err := os.ReadDir(m.Options.WorkRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		_ = os.RemoveAll(filepath.Join(m.Options.WorkRoot, entry.Name()))
	}
}

func (m *Manager) Enqueue(ctx context.Context, kind, input string) (string, error) {
	return m.EnqueueLinked(ctx, kind, input, nil)
}

// EnqueueLinked commits the task row and the caller's durable mapping inside one
// transaction, so a crash cannot lose ownership of a submitted task.
func (m *Manager) EnqueueLinked(ctx context.Context, kind, input string, link func(context.Context, string) error) (string, error) {
	spec, ok := m.spec(kind)
	if !ok || !m.Available(kind) {
		return "", apierr.New(503, "EXECUTOR_UNAVAILABLE", "此任务的执行服务尚未配置")
	}
	id, err := database.NewID()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(m.Root, id)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(dir)
		}
	}()
	target := filepath.Join(dir, "input")
	digest, err := copyInput(input, target, spec.InputLimits)
	if err != nil {
		return "", err
	}
	now := m.now()
	err = m.DB.Tx(ctx, func(ctx context.Context) error {
		if _, err := m.DB.Exec(ctx, "INSERT INTO go_executor_tasks(id,kind,input_path,input_digest,state,created_at,updated_at) VALUES(?,?,?,?,'queued',?,?)", id, kind, target, digest, now, now); err != nil {
			return err
		}
		if link != nil {
			return link(ctx, id)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	success = true
	return id, nil
}

func copyInput(source, target string, limits map[string]int64) (string, error) {
	in, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("executor input invalid")
	}
	const inputHeaderSlack int64 = 64 << 10
	total := int64(0)
	for _, limit := range limits {
		total += limit
	}
	if total > 0 && info.Size() > total+inputHeaderSlack {
		return "", errors.New("executor input exceeds limit")
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, info.Size()+1))
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n != info.Size() {
		return "", errors.New("executor input changed")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// Await blocks until the row reaches a terminal state. The worker, not the
// caller, owns the deadline; this loop only guards against a lost callback.
func (m *Manager) Await(ctx context.Context, id string) (string, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		row, err := m.DB.One(ctx, "SELECT state,output_path,error_code FROM go_executor_tasks WHERE id=?", id)
		if err != nil {
			return "", err
		}
		if row == nil {
			return "", errors.New("executor task missing")
		}
		switch row.String("state") {
		case "accepted":
			return row.String("output_path"), nil
		case "failed", "cancelled":
			code := row.String("error_code")
			if code == "" {
				code = "EXECUTOR_FAILED"
			}
			return "", apierr.New(503, "EXECUTOR_FAILED", failureMessage(code))
		case "released":
			return "", apierr.New(409, "EXECUTOR_RELEASED", "任务产物已清理，请重新执行")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func failureMessage(code string) string {
	switch code {
	case "INTERRUPTED":
		return "执行在重启时中断，请重试"
	case "TIMEOUT":
		return "执行超时，请缩小输入或稍后重试"
	case "THEME_OUTPUT_INVALID", "THEME_BUILD_INPUT", "ARTIFACT_SIZE":
		return "构建产物无效或超过处理限制"
	default:
		return "任务未完成，请检查输入与执行资源后重试"
	}
}

// Release drops the copied blobs but keeps the ledger row: release and render
// cache rows reference it, and the audit trail must stay readable.
func (m *Manager) Release(ctx context.Context, id string) error {
	row, err := m.DB.One(ctx, "SELECT state FROM go_executor_tasks WHERE id=?", id)
	if err != nil {
		return err
	}
	if row == nil || row.String("state") == "released" {
		return nil
	}
	if row.String("state") != "accepted" {
		return nil
	}
	if _, err = m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='released',output_path='',updated_at=? WHERE id=? AND state='accepted'", m.now(), id); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(m.Root, id))
}

// Cancel aborts a queued or running task so disconnected callers (such as
// debounced markdown previews) stop saturating the worker pool.
func (m *Manager) Cancel(ctx context.Context, id string) error {
	m.mu.Lock()
	cancel := m.active[id]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		return nil
	}
	result, err := m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='cancelled',error_code='CANCELLED',updated_at=? WHERE id=? AND state='queued'", m.now(), id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n > 0 {
		return nil
	}
	// Close the race window where claim() flipped the row to 'running' before
	// execute() registered its cancel func in m.active.
	row, rowErr := m.DB.One(ctx, "SELECT state FROM go_executor_tasks WHERE id=?", id)
	if rowErr != nil || row == nil || row.String("state") != "running" {
		return rowErr
	}
	m.mu.Lock()
	if cancel = m.active[id]; cancel != nil {
		m.mu.Unlock()
		cancel()
		return nil
	}
	m.pendingCancel[id] = true
	m.mu.Unlock()
	return nil
}

// Discard removes a failed or cancelled task together with its copied blobs.
// Only preview rendering uses it: the row is not referenced by any cache.
func (m *Manager) Discard(ctx context.Context, id string) error {
	row, err := m.DB.One(ctx, "SELECT state FROM go_executor_tasks WHERE id=?", id)
	if err != nil {
		return err
	}
	if row == nil {
		return nil
	}
	switch row.String("state") {
	case "queued", "running":
		return nil
	}
	if _, err = m.DB.Exec(ctx, "DELETE FROM go_executor_tasks WHERE id=? AND state IN ('accepted','failed','cancelled')", id); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(m.Root, id))
}

// Run claims queued rows and executes them with bounded concurrency. It
// waits for active child processes before returning on shutdown.
func (m *Manager) Run(ctx context.Context) {
	defer m.wg.Wait()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	pruneTicker := time.NewTicker(time.Hour)
	defer pruneTicker.Stop()
	for {
		m.dispatch(ctx)
		select {
		case <-ctx.Done():
			return
		case <-pruneTicker.C:
			m.PruneStaleTasks(ctx, 24*time.Hour)
		case <-ticker.C:
		}
	}
}

func (m *Manager) dispatch(ctx context.Context) {
	for kind, spec := range kinds {
		if !m.Available(kind) {
			continue
		}
		for {
			m.mu.Lock()
			remaining := spec.Concurrency - m.running[kind]
			if heavyKinds[kind] && m.heavyRunning >= 1 {
				remaining = 0
			}
			m.mu.Unlock()
			if remaining <= 0 {
				break
			}
			id, ok := m.claim(ctx, kind)
			if !ok {
				break
			}
			m.mu.Lock()
			m.running[kind]++
			if heavyKinds[kind] {
				m.heavyRunning++
			}
			m.mu.Unlock()
			m.wg.Add(1)
			go func(kind, id string, spec KindSpec) {
				defer func() {
					m.mu.Lock()
					m.running[kind]--
					if heavyKinds[kind] {
						m.heavyRunning--
					}
					m.mu.Unlock()
					m.wg.Done()
				}()
				defer safego.Recover("executor.task", func(any) {
					if _, dbErr := m.DB.Exec(context.WithoutCancel(ctx), "UPDATE go_executor_tasks SET state='failed',error_code='PANIC',updated_at=? WHERE id=? AND state='running'", m.now(), id); dbErr != nil {
						slog.Error("failed to persist panicked executor task state", "id", id, "kind", kind, "error", dbErr.Error())
					}
				})
				m.execute(ctx, kind, id, spec)
			}(kind, id, spec)
		}
	}
}

func (m *Manager) claim(ctx context.Context, kind string) (string, bool) {
	for {
		row, err := m.DB.One(ctx, "SELECT id FROM go_executor_tasks WHERE kind=? AND state='queued' ORDER BY created_at,rowid LIMIT 1", kind)
		if err != nil || row == nil {
			return "", false
		}
		id := row.String("id")
		result, err := m.DB.Exec(ctx, "UPDATE go_executor_tasks SET state='running',updated_at=? WHERE id=? AND state='queued'", m.now(), id)
		if err != nil {
			return "", false
		}
		if n, _ := result.RowsAffected(); n == 1 {
			return id, true
		}
	}
}

func (m *Manager) execute(ctx context.Context, kind, id string, spec KindSpec) {
	taskCtx, taskCancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.active[id] = taskCancel
	cancelledEarly := m.pendingCancel[id]
	delete(m.pendingCancel, id)
	m.mu.Unlock()
	if cancelledEarly {
		taskCancel()
	}
	defer func() {
		taskCancel()
		m.mu.Lock()
		delete(m.active, id)
		delete(m.pendingCancel, id)
		m.mu.Unlock()
	}()
	dir := filepath.Join(m.Root, id)
	output := filepath.Join(dir, "output")
	runErr := m.run(taskCtx, kind, filepath.Join(dir, "input"), output, dir, spec)
	if runErr != nil {
		code := "EXECUTOR_FAILED"
		nextState := "failed"
		var failure *OutputError
		switch {
		case errors.Is(runErr, ErrTimeout):
			code = "TIMEOUT"
		case errors.As(runErr, &failure):
			code = failure.Code
		case taskCtx.Err() != nil:
			code = "CANCELLED"
			nextState = "cancelled"
		}
		if _, dbErr := m.DB.Exec(context.WithoutCancel(ctx), "UPDATE go_executor_tasks SET state=?,error_code=?,updated_at=? WHERE id=? AND state='running'", nextState, code, m.now(), id); dbErr != nil {
			slog.Error("failed to persist failed executor task state", "id", id, "kind", kind, "error", dbErr.Error())
		}
		return
	}
	if _, dbErr := m.DB.Exec(context.WithoutCancel(ctx), "UPDATE go_executor_tasks SET state='accepted',output_path=?,updated_at=? WHERE id=? AND state='running'", output, m.now(), id); dbErr != nil {
		slog.Error("failed to persist accepted executor task state", "id", id, "kind", kind, "error", dbErr.Error())
	}
}

func (m *Manager) run(ctx context.Context, kind, input, output, dir string, spec KindSpec) error {
	switch kind {
	case "build", "render", "theme-inspect":
		return m.runNode(ctx, kind, input, output, spec)
	case "media":
		return m.runMedia(ctx, kind, input, output, spec)
	case "inspect":
		return m.runInspect(ctx, input, output, spec)
	default:
		return errors.New("unsupported executor kind")
	}
}
