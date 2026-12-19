// Package releaseworker advances frozen releases and serializes cloud targets.
package releaseworker

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/publishing"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploads"
	"path/filepath"
	"sync"
	"time"
)

type retryBackoff struct {
	until    time.Time
	attempts int
}

type Service struct {
	backoffMu sync.Mutex
	backoff   map[string]retryBackoff
	CandidateCheck func(context.Context, string) error
	DB             *database.Store
	Publishing     *publishing.Service
	Builder        *build.Service
	Uploads        *uploads.Service
	DataDir        string
	Targets        func(context.Context) ([]providers.Target, error)
	Client         providers.Client
	Capacity       func(context.Context, string, []providers.Target, func() bool) (bool, error)
	Preflight      func(context.Context, cryptox.OrderedObject, []providers.Target) error
	// Build overrides are confined to isolated integration fixtures; production uses Builder.
	Build func(context.Context, cryptox.OrderedObject, string) (*build.Artifact, error)
	// AfterReleaseSucceeded fires when every target of a release has deployed.
	// It is best-effort: a failure here never changes the deployment result.
	AfterReleaseSucceeded func(context.Context, string) error
}

func (s *Service) isBackedOff(key string) bool {
	s.backoffMu.Lock()
	defer s.backoffMu.Unlock()
	entry, ok := s.backoff[key]
	if !ok {
		return false
	}
	if time.Now().After(entry.until) {
		return false
	}
	return true
}

func (s *Service) recordBackoff(key string) {
	s.backoffMu.Lock()
	defer s.backoffMu.Unlock()
	if s.backoff == nil {
		s.backoff = map[string]retryBackoff{}
	}
	entry := s.backoff[key]
	entry.attempts++
	delay := 5 * time.Second
	for i := 1; i < entry.attempts && delay < 5*time.Minute; i++ {
		delay *= 2
	}
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	entry.until = time.Now().Add(delay)
	s.backoff[key] = entry
}

func (s *Service) clearBackoff(key string) {
	s.backoffMu.Lock()
	defer s.backoffMu.Unlock()
	delete(s.backoff, key)
}

func (s *Service) RunOne(ctx context.Context, owner string, owns func() bool) (bool, error) {
	if !owns() {
		return false, nil
	}
	targets, e := s.Targets(ctx)
	if e != nil {
		return false, e
	}
	// Only the global lease owner may classify interrupted work.
	if _, e = s.DB.Exec(ctx, "UPDATE deployments SET state='unknown',error='进程中断后需要核对远端结果',lease_owner=NULL WHERE state='uploading' AND (lease_owner IS NULL OR lease_owner!=?)", owner); e != nil {
		return false, e
	}
	if _, e = s.DB.Exec(ctx, "UPDATE jobs SET state='queued',lease_owner=NULL WHERE state='running' AND (lease_owner IS NULL OR lease_owner!=?)", owner); e != nil {
		return false, e
	}
	job, e := s.DB.One(ctx, "SELECT j.id,j.release_id,j.attempts,r.bundle,r.revoked,r.targets FROM jobs j JOIN releases r ON r.id=j.release_id WHERE j.state='queued' AND j.next_attempt<=? ORDER BY r.generation LIMIT 1", time.Now().UnixMilli())
	if e != nil {
		return false, e
	}
	if job != nil {
		return true, s.build(ctx, owner, owns, job, targets)
	}
	return s.deploy(ctx, owner, owns, targets)
}
func (s *Service) build(ctx context.Context, owner string, owns func() bool, job database.Row, targets []providers.Target) error {
	if job.Bool("revoked") {
		_, e := s.DB.Exec(ctx, "UPDATE jobs SET state='cancelled' WHERE id=?", job.String("id"))
		return e
	}
	e := s.DB.Tx(ctx, func(ctx context.Context) error {
		if !owns() {
			return errors.New("worker lease lost")
		}
		if _, e := s.DB.Exec(ctx, "UPDATE jobs SET state='running',attempts=attempts+1,lease_owner=?,lease_until=? WHERE id=?", owner, time.Now().UnixMilli()+45000, job.String("id")); e != nil {
			return e
		}
		_, e := s.DB.Exec(ctx, "UPDATE releases SET state='building',error=NULL WHERE id=?", job.String("release_id"))
		return e
	})
	if e != nil {
		return e
	}
	raw, e := contracts.DecodeJSON([]byte(job.String("bundle")))
	bundle, ok := raw.(cryptox.OrderedObject)
	if e == nil && !ok {
		e = errors.New("release bundle invalid")
	}
	var selected []string
	if e == nil {
		e = json.Unmarshal([]byte(job.String("targets")), &selected)
	}
	filtered := []providers.Target{}
	for _, t := range targets {
		if contains(selected, t.ID) {
			filtered = append(filtered, t)
		}
	}
	if e == nil && s.Preflight != nil {
		e = s.Preflight(ctx, bundle, filtered)
	}
	var artifact *build.Artifact
	if e == nil {
		directory := filepath.Join(s.DataDir, "releases", job.String("release_id"))
		if s.Build != nil {
			artifact, e = s.Build(ctx, bundle, directory)
		} else {
			artifact, e = s.Builder.Build(ctx, bundle, directory)
		}
	}
	if !owns() {
		return nil
	}
	if e != nil {
		// A transport interruption is not evidence that the frozen build failed.
		pending, lookupErr := s.DB.One(ctx, `SELECT 1 FROM go_artifact_builds b JOIN go_executor_tasks x ON x.id=b.executor_task_id WHERE b.release_id=? AND x.state NOT IN ('accepted','failed','cancelled','released')`, job.String("release_id"))
		if lookupErr != nil {
			return lookupErr
		}
		var status interface{ ErrorCode() string }
		unresolved := errors.As(e, &status) && (status.ErrorCode() == "EXECUTOR_UNKNOWN" || status.ErrorCode() == "BUILD_RESULT_PENDING")
		if pending != nil || unresolved {
			_, updateErr := s.DB.Exec(ctx, "UPDATE jobs SET state='queued',lease_owner=NULL,next_attempt=?,error='构建结果正在核对' WHERE id=?", time.Now().UnixMilli()+5000, job.String("id"))
			return updateErr
		}
		message := "构建未完成，请查看构建诊断后重试"
		var public interface {
			error
			ErrorCode() string
		}
		if errors.As(e, &public) {
			message = public.Error()
		}
		return s.DB.Tx(ctx, func(ctx context.Context) error {
			if _, e := s.DB.Exec(ctx, "UPDATE releases SET state='failed',error=? WHERE id=?", message, job.String("release_id")); e != nil {
				return e
			}
			_, e := s.DB.Exec(ctx, "UPDATE jobs SET state='failed',lease_owner=NULL,error=? WHERE id=?", message, job.String("id"))
			return e
		})
	}
	return s.DB.Tx(ctx, func(ctx context.Context) error {
		if !owns() {
			return errors.New("worker lease lost")
		}
		release, e := s.DB.One(ctx, "SELECT revoked,generation FROM releases WHERE id=?", job.String("release_id"))
		if e != nil {
			return e
		}
		if release.Bool("revoked") {
			if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='failed',error='构建期间内容已撤回' WHERE id=?", job.String("release_id")); e != nil {
				return e
			}
			_, e = s.DB.Exec(ctx, "UPDATE jobs SET state='cancelled',lease_owner=NULL WHERE id=?", job.String("id"))
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE releases SET state='built',artifact_dir=? WHERE id=?", artifact.Directory, job.String("release_id")); e != nil {
			return e
		}
		if _, e = s.DB.Exec(ctx, "UPDATE jobs SET state='succeeded',lease_owner=NULL,error=NULL WHERE id=?", job.String("id")); e != nil {
			return e
		}
		for _, target := range selected {
			deployment, e := database.NewID()
			if e != nil {
				return e
			}
			if _, e = s.DB.Exec(ctx, "INSERT OR IGNORE INTO deployments(id,release_id,target,generation) VALUES(?,?,?,?)", deployment, job.String("release_id"), target, release.Int("generation")); e != nil {
				return e
			}
		}
		return nil
	})
}
func contains(values []string, key string) bool {
	for _, v := range values {
		if v == key {
			return true
		}
	}
	return false
}
func unavailable() error {
	return apierr.New(409, "PUBLISH_RECONFIRM", "发布授权或任务归属已改变，请重新确认发布")
}
