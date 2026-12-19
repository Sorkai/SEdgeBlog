package updaterhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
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
	checkMu  sync.Mutex
	wg       sync.WaitGroup
}

func NewEngine(options Options) (*Engine, error) {
	store := NewStore(options.StateDir)
	e := &Engine{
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
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	e.Recover(ctx)
	return e, nil
}

// Wait blocks until any in-flight update or rollback goroutine finishes.
func (e *Engine) Wait() {
	e.wg.Wait()
}

// Recover reconciles an interrupted update left behind by a sidecar crash.
func (e *Engine) Recover(ctx context.Context) {
	state, err := e.Store.Load()
	if err != nil {
		slog.Warn("failed to load updater state on startup", "error", err.Error())
		return
	}
	if state.Run == nil {
		return
	}
	if state.Run.State == updater.StateRestarting && state.Recovery != nil && state.Recovery.RunID == state.Run.ID {
		recoverWait := e.Options.RecoverWait
		if recoverWait <= 0 {
			recoverWait = 15 * time.Second
		}
		if health, waitErr := waitHealthyMatch(ctx, e.Options.HealthURL, recoverWait, func(v string) bool {
			return isSameStableVersion(v, state.Run.To)
		}); waitErr == nil && isSameStableVersion(health, state.Run.To) {
			e.mu.Lock()
			if current, loadErr := e.Store.Load(); loadErr == nil && current.Run != nil && current.Run.ID == state.Run.ID {
				current.Run.State = updater.StateSucceeded
				current.Run.Message = ""
				current.Run.FinishedAt = updater.Now()
				current.Current = state.Run.To
				if current.Latest == "" || updater.CompareTags(state.Run.To, current.Latest) > 0 {
					current.Latest = state.Run.To
				}
				envBackup := state.Recovery.EnvBackupPath
				current.Recovery = nil
				if saveErr := e.Store.Save(current); saveErr != nil {
					slog.Warn("failed to persist recovered success state", "error", saveErr.Error())
				} else if envBackup != "" {
					_ = removeEnvBackup(envBackup)
				}
			}
			e.mu.Unlock()
			return
		}
		if state.Recovery.EnvBackupPath != "" {
			if raw, readErr := readRegularBounded(state.Recovery.EnvBackupPath, 1<<20); readErr == nil {
				e.rollback(ctx, state.Run.ID, raw, state.Recovery.OldImageRef, state.Recovery.OldImageID, state.Recovery.EnvBackupPath, "更新边车重启，未检测到新版本健康就绪，已自动回滚")
				return
			} else {
				// The .env was already rewritten to the new image, so this run
				// cannot be rolled back automatically. Cleanup would drop the
				// recovery record and hide the problem behind a generic message,
				// leaving the site on the new image with no hint that a manual
				// restore is required. Keep the recovery record and say so.
				slog.Error("failed to read persisted .env.bak for crash recovery; manual restore required",
					"error", readErr.Error(), "envBackup", state.Recovery.EnvBackupPath)
				e.markManualRecoveryRequired(state)
				return
			}
		}
	}
	e.Store.Cleanup()
}

// markManualRecoveryRequired records an interrupted update that could not be
// rolled back automatically. The run becomes terminal so the UI stops waiting,
// but the recovery record survives so the operator keeps the old image and the
// .env.bak path needed to restore by hand.
func (e *Engine) markManualRecoveryRequired(state State) {
	e.mu.Lock()
	defer e.mu.Unlock()
	current, err := e.Store.Load()
	if err != nil || current.Run == nil || current.Run.ID != state.Run.ID {
		return
	}
	current.Run.State = updater.StateFailed
	current.Run.FinishedAt = updater.Now()
	current.Run.Message = "自动回滚失败，需要人工恢复：把 " + state.Recovery.EnvBackupPath +
		" 覆盖回 compose/.env 后，执行 docker compose up -d core，并核对镜像为 " + state.Recovery.OldImageRef
	// Recovery stays non-nil on purpose: it carries OldImageRef/OldImageID and
	// the backup path that the operator needs.
	if saveErr := e.Store.Save(current); saveErr != nil {
		slog.Error("failed to persist manual recovery state", "error", saveErr.Error())
	}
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
	e.checkMu.Lock()
	defer e.checkMu.Unlock()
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
	if state.Recovery != nil {
		return updater.Run{}, &updater.Error{Code: "RECOVERY_REQUIRED", Message: "上次更新回滚未完成，请先按恢复信息修复后再发起新更新"}
	}
	from := e.envTag()
	if health := e.healthVersion(ctx); health != "" {
		from = health
	}
	// The socket is reachable by anything running as the container user, so a
	// compromised core could otherwise drive this sidecar — the only container
	// holding the Docker socket — to reinstall an older published tag and bring
	// back a fixed vulnerability. The HTTP side already requires owner plus
	// step-up; this keeps the socket side from moving backwards.
	if from != "" && updater.CompareTags(tag, from) < 0 {
		return updater.Run{}, &updater.Error{Code: "DOWNGRADE_REJECTED", Message: "不允许降级到低于当前运行版本的标签"}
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
	state.Recovery = nil
	if err = e.Store.Save(state); err != nil {
		return updater.Run{}, err
	}
	e.wg.Add(1)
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

func (e *Engine) coreTokenPath() string {
	if e.Options.CoreTokenFile != "" {
		return e.Options.CoreTokenFile
	}
	if e.Options.Socket != "" {
		return filepath.Join(filepath.Dir(e.Options.Socket), "core-token")
	}
	return filepath.Join(e.Options.StateDir, "core-token")
}

func removeEnvBackup(path string) error {
	if path == "" {
		return nil
	}
	return os.Remove(path)
}

func (e *Engine) execute(ctx context.Context, run *updater.Run) {
	defer e.wg.Done()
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
	backup, err := backupCore(ctx, e.Options.CoreURL, readCoreToken(e.coreTokenPath()))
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

	envBackupPath := envPath(e.Options.ComposeDir) + "." + run.ID + ".bak"
	if err = atomicWrite(envBackupPath, raw); err != nil {
		fail("写入 .env.bak 失败，站点保持原版本：" + err.Error())
		return
	}

	e.mu.Lock()
	state, loadErr := e.Store.Load()
	var persistErr error
	if loadErr != nil {
		persistErr = loadErr
	} else if state.Run == nil || state.Run.ID != run.ID {
		persistErr = os.ErrNotExist
	} else {
		state.Run.State = updater.StateRestarting
		state.Recovery = &RecoveryState{
			RunID:         run.ID,
			OldImageRef:   oldImageRef,
			OldImageID:    oldImageID,
			EnvBackupPath: envBackupPath,
		}
		persistErr = e.Store.Save(state)
	}
	e.mu.Unlock()
	if persistErr != nil {
		_ = removeEnvBackup(envBackupPath)
		fail("保存恢复状态失败，已中止更新并保持原版本：" + persistErr.Error())
		return
	}

	if err = atomicWrite(envPath(e.Options.ComposeDir), patched); err != nil {
		_ = removeEnvBackup(envBackupPath)
		e.clearRecovery(run.ID)
		fail("写入 .env 失败，站点保持原版本：" + err.Error())
		return
	}
	if err = e.Docker.ComposeUp(ctx); err != nil {
		e.rollback(ctx, run.ID, raw, oldImageRef, oldImageID, envBackupPath, "编排未能启动新核心："+err.Error())
		return
	}
	healthWaitTimeout := e.Options.HealthTimeout
	if healthWaitTimeout <= 0 {
		healthWaitTimeout = 150 * time.Second
	}
	if health, waitErr := waitHealthyMatch(ctx, e.Options.HealthURL, healthWaitTimeout, func(v string) bool {
		return isSameStableVersion(v, run.To)
	}); waitErr != nil {
		if health != "" && !isSameStableVersion(health, run.To) {
			e.rollback(ctx, run.ID, raw, oldImageRef, oldImageID, envBackupPath, "新版本健康检查返回版本与目标不一致：期望 "+run.To+"，实际 "+health)
		} else {
			e.rollback(ctx, run.ID, raw, oldImageRef, oldImageID, envBackupPath, "新版本健康检查未通过："+waitErr.Error())
		}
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
		if state.Latest == "" || updater.CompareTags(run.To, state.Latest) > 0 {
			state.Latest = run.To
		}
		state.Recovery = nil
		if saveErr := e.Store.Save(state); saveErr != nil {
			slog.Warn("failed to save succeeded state", "error", saveErr.Error())
		}
	}
	e.mu.Unlock()
	_ = removeEnvBackup(envBackupPath)
	slog.Info("update succeeded", "from", run.From, "to", run.To, "backup", backup.Path)
}

func (e *Engine) clearRecovery(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state, err := e.Store.Load()
	if err != nil {
		return
	}
	if state.Recovery != nil && state.Recovery.RunID == id {
		state.Recovery = nil
		if saveErr := e.Store.Save(state); saveErr != nil {
			slog.Warn("failed to clear recovery state", "error", saveErr.Error())
		}
	}
}

func (e *Engine) rollback(ctx context.Context, id string, raw []byte, oldImageRef, oldImageID, envBackupPath, reason string) {
	// Rollback must survive a parent context whose budget was spent during
	// the failed upgrade attempt.
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
	defer cancel()
	e.setPhase(id, updater.StateRestarting)
	if oldImageID != "" && oldImageRef != "" {
		// Re-pin the old tag to the exact pre-update image ID in case the tag
		// was overwritten or untagged locally. Strip any @sha256 digest suffix
		// because `docker tag` only accepts a repository[:tag] target.
		tagRef := oldImageRef
		if at := strings.IndexByte(tagRef, '@'); at >= 0 {
			tagRef = tagRef[:at]
		}
		if tagRef != "" {
			if tagErr := e.Docker.Tag(rollbackCtx, oldImageID, tagRef); tagErr != nil {
				slog.Warn("failed to re-pin old image tag during rollback", "imageID", oldImageID, "ref", tagRef, "error", tagErr.Error())
			}
		}
	}
	if err := atomicWrite(envPath(e.Options.ComposeDir), raw); err != nil {
		e.finish(id, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = withRecoveryHint(reason+"；同时无法恢复旧 .env："+err.Error(), oldImageRef, oldImageID, envBackupPath, r.BackupPath)
		})
		return
	}
	if err := e.Docker.ComposeUp(rollbackCtx); err != nil {
		e.finish(id, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = withRecoveryHint(reason+"；回滚启动失败："+err.Error(), oldImageRef, oldImageID, envBackupPath, r.BackupPath)
		})
		return
	}
	healthWaitTimeout := e.Options.HealthTimeout
	if healthWaitTimeout <= 0 {
		healthWaitTimeout = 150 * time.Second
	}
	if err := waitHealthy(rollbackCtx, e.Options.HealthURL, healthWaitTimeout); err != nil {
		e.finish(id, func(r *updater.Run) {
			r.State = updater.StateFailed
			r.Message = withRecoveryHint(reason+"；回滚后核心仍未恢复健康："+err.Error(), oldImageRef, oldImageID, envBackupPath, r.BackupPath)
		})
		return
	}
	_ = removeEnvBackup(envBackupPath)
	e.clearRecovery(id)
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
	if saveErr := e.Store.Save(state); saveErr != nil {
		slog.Warn("failed to persist updater run state", "runId", id, "error", saveErr.Error())
	}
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
	if at := strings.IndexByte(current, '@'); at >= 0 {
		current = current[:at]
	}
	index := strings.LastIndexByte(current, ':')
	slash := strings.LastIndexByte(current, '/')
	if index < 0 || index < slash {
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

func isSameStableVersion(health, target string) bool {
	if health == "" || !updater.StableTag(target) {
		return false
	}
	normalized := "v" + strings.TrimPrefix(health, "v")
	return updater.StableTag(normalized) && updater.CompareTags(normalized, target) == 0
}

func withRecoveryHint(message, oldImageRef, oldImageID, envBackupPath, backupPath string) string {
	var details []string
	if oldImageRef != "" {
		details = append(details, "旧镜像="+oldImageRef)
	}
	if oldImageID != "" {
		details = append(details, "旧镜像ID="+oldImageID)
	}
	if envBackupPath != "" {
		details = append(details, "环境备份="+envBackupPath)
	}
	if len(details) > 0 {
		message += "；保留恢复信息：" + strings.Join(details, "，")
	}
	return withBackupHint(message, backupPath)
}

func withBackupHint(message, backupPath string) string {
	if backupPath == "" {
		return message
	}
	return message + "；更新前备份位于 " + backupPath + "（如涉及数据库结构变更请按备份离线恢复）"
}

func newRunID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "run-" + time.Now().UTC().Format("20060102T150405")
	}
	return hex.EncodeToString(raw[:])
}
