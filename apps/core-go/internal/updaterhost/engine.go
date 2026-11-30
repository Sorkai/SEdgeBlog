package updaterhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

// Engine is the single-task update state machine. It never runs two updates at
// once, and every failure path either keeps the old container or restores it.
type Engine struct {
	Options  Options
	Registry *Registry
	Docker   *Docker
	Store    *Store
	mu       sync.Mutex
}

func NewEngine(options Options) (*Engine, error) {
	store := NewStore(options.StateDir)
	store.Cleanup()
	return &Engine{
		Options:  options,
		Registry: NewRegistry(options.Repository, options.RegistryUser, options.RegistryPass, nil),
		Docker: &Docker{
			ComposeDir:   options.ComposeDir,
			ComposeFile:  options.ComposeFile,
			Project:      options.ComposeProject,
			Repository:   options.Repository,
			RegistryUser: options.RegistryUser,
			RegistryPass: options.RegistryPass,
		},
		Store: store,
	}, nil
}

func (e *Engine) Status(ctx context.Context) (updater.Status, error) {
	state, err := e.Store.Load()
	if err != nil {
		return updater.Status{}, err
	}
	status := updater.Status{
		Current:   state.Current,
		Latest:    state.Latest,
		CheckedAt: state.CheckedAt,
		Run:       state.Run,
	}
	if status.Current == "" {
		if health := e.healthVersion(ctx); health != "" {
			status.Current = health
		} else {
			status.Current = e.envTag()
		}
	}
	if status.Latest != "" && (status.Current == "" || updater.CompareTags(status.Latest, status.Current) > 0) {
		status.Available = true
	}
	return status, nil
}

func (e *Engine) Check(ctx context.Context) (updater.CheckResult, error) {
	tags, err := e.Registry.Tags(ctx)
	if err != nil {
		return updater.CheckResult{}, err
	}
	current := e.envTag()
	if health := e.healthVersion(ctx); health != "" {
		current = health
	}
	result := updater.CheckResult{Current: current, CheckedAt: updater.Now()}
	if len(tags) > 0 {
		result.Latest = tags[0]
		result.Available = current == "" || updater.CompareTags(tags[0], current) > 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	state, err := e.Store.Load()
	if err != nil {
		return updater.CheckResult{}, err
	}
	state.Current, state.Latest, state.CheckedAt = result.Current, result.Latest, result.CheckedAt
	if err = e.Store.Save(state); err != nil {
		return updater.CheckResult{}, err
	}
	return result, nil
}

func (e *Engine) Apply(ctx context.Context, tag string) (updater.Run, error) {
	if !updater.StableTag(tag) {
		return updater.Run{}, &updater.Error{Code: "INVALID_TAG", Message: "只能安装 vX.Y.Z 稳定版本"}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	state, err := e.Store.Load()
	if err != nil {
		return updater.Run{}, err
	}
	if state.Run != nil && !state.Run.Terminal() && state.Run.State != updater.StateIdle {
		return *state.Run, &updater.Error{Code: "UPDATE_RUNNING", Message: "已有更新任务在进行，请等待完成"}
	}
	from := e.envTag()
	if health := e.healthVersion(ctx); health != "" {
		from = health
	}
	run := &updater.Run{
		ID:        newRunID(),
		State:     updater.StateBackingUp,
		From:      from,
		To:        tag,
		StartedAt: updater.Now(),
	}
	state.Run = run
	state.Current = from
	if err = e.Store.Save(state); err != nil {
		return updater.Run{}, err
	}
	go e.execute(context.WithoutCancel(ctx), run)
	return *run, nil
}

func (e *Engine) Run(ctx context.Context, id string) (updater.Run, error) {
	state, err := e.Store.Load()
	if err != nil {
		return updater.Run{}, err
	}
	if state.Run == nil || state.Run.ID != id {
		return updater.Run{}, &updater.Error{Code: "UPDATE_RUN_UNKNOWN", Message: "没有找到这条更新记录"}
	}
	return *state.Run, nil
}

func (e *Engine) execute(ctx context.Context, run *updater.Run) {
	// The HTTP request that started the update has already returned; a generous
	// ceiling still prevents a wedged Docker call from pinning the lock forever.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	fail := func(message string) {
		e.finish(run.ID, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = message
		})
	}
	image := e.Options.Repository + ":" + run.To

	e.setPhase(run.ID, updater.StateBackingUp)
	backup, err := backupCore(ctx, e.Options.CoreURL, readCoreToken(e.Options.StateDir))
	if err != nil {
		fail("数据库备份失败，已中止更新：" + err.Error())
		return
	}
	e.update(run.ID, func(r *updater.Run) { r.BackupPath = backup.Path })

	raw, oldImageRef, err := readEnv(e.Options.ComposeDir)
	if err != nil {
		fail("读取编排目录 .env 失败，已中止更新：" + err.Error())
		return
	}
	oldImageID := e.Docker.ImageID(ctx)
	patched, err := replaceImage(raw, image)
	if err != nil {
		fail("更新 .env 失败，已中止更新：" + err.Error())
		return
	}

	e.setPhase(run.ID, updater.StatePulling)
	if err = e.Docker.Pull(ctx, image); err != nil {
		// The old container is untouched: the .env still names the old image.
		fail("拉取新镜像失败，站点保持原版本：" + err.Error())
		return
	}

	e.setPhase(run.ID, updater.StateRestarting)
	if err = atomicWrite(envPath(e.Options.ComposeDir), patched); err != nil {
		fail("写入 .env 失败，站点保持原版本：" + err.Error())
		return
	}
	if err = e.Docker.ComposeUp(ctx); err != nil {
		e.rollback(ctx, run.ID, raw, oldImageRef, oldImageID, "编排未能启动新核心："+err.Error())
		return
	}
	if err = waitHealthy(ctx, e.Options.HealthURL, 90*time.Second); err != nil {
		e.rollback(ctx, run.ID, raw, oldImageRef, oldImageID, "新版本健康检查未通过："+err.Error())
		return
	}
	e.mu.Lock()
	if state, loadErr := e.Store.Load(); loadErr == nil {
		if state.Run != nil && state.Run.ID == run.ID {
			state.Run.State = updater.StateSucceeded
			state.Run.Message = ""
			state.Run.FinishedAt = updater.Now()
		}
		state.Current = run.To
		state.Latest = run.To
		_ = e.Store.Save(state)
	}
	e.mu.Unlock()
	slog.Info("update succeeded", "from", run.From, "to", run.To, "backup", backup.Path)
}

func (e *Engine) rollback(ctx context.Context, id string, raw []byte, oldImageRef, oldImageID, reason string) {
	e.setPhase(id, updater.StateRestarting)
	if oldImageID != "" && oldImageRef != "" {
		// Re-pin the old tag to the exact pre-update image ID in case the tag
		// was overwritten or untagged locally.
		_ = e.Docker.Tag(ctx, oldImageID, oldImageRef)
	}
	if err := atomicWrite(envPath(e.Options.ComposeDir), raw); err != nil {
		e.finish(id, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = reason + "；同时无法恢复旧 .env：" + err.Error()
		})
		return
	}
	if err := e.Docker.ComposeUp(ctx); err != nil {
		e.finish(id, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = reason + "；回滚启动失败：" + err.Error()
		})
		return
	}
	if err := waitHealthy(ctx, e.Options.HealthURL, 90*time.Second); err != nil {
		e.finish(id, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = reason + "；回滚后核心仍未恢复健康：" + err.Error()
		})
		return
	}
	e.finish(id, func(r *updater.Run) {
		r.State = updater.StateRolledBack
		r.Message = reason
	})
	slog.Warn("update rolled back", "reason", reason)
}

func (e *Engine) setPhase(id string, phase updater.State) {
	e.update(id, func(r *updater.Run) { r.State = phase })
}

func (e *Engine) update(id string, change func(*updater.Run)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state, err := e.Store.Load()
	if err != nil || state.Run == nil || state.Run.ID != id {
		return
	}
	change(state.Run)
	_ = e.Store.Save(state)
}

func (e *Engine) finish(id string, change func(*updater.Run)) {
	e.update(id, func(r *updater.Run) {
		change(r)
		r.FinishedAt = updater.Now()
	})
}

func (e *Engine) envTag() string {
	_, current, err := readEnv(e.Options.ComposeDir)
	if err != nil {
		return ""
	}
	index := strings.LastIndex(current, ":")
	if index < 0 {
		return ""
	}
	return current[index+1:]
}

func (e *Engine) healthVersion(ctx context.Context) string {
	version, err := readHealthVersion(ctx, e.Options.HealthURL)
	if err != nil {
		return ""
	}
	return version
}

func newRunID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "run-" + time.Now().UTC().Format("20060102T150405")
	}
	return hex.EncodeToString(raw[:])
}
