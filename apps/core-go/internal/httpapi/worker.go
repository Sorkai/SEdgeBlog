package httpapi

import (
	"context"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/background"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/safego"
	"time"
)

// Run rotates queue classes under a renewable shared business worker lease.
func (a *App) Run(ctx context.Context) {
	assetsDone := make(chan struct{})
	go func() {
		defer close(assetsDone)
		defer safego.Recover("assets.worker", nil)
		a.Assets.Worker(ctx, nil)
	}()
	defer func() { <-assetsDone }()
	snapshotInterval := int64(900)
	if a.options.SnapshotIntervalSeconds != nil {
		snapshotInterval = *a.options.SnapshotIntervalSeconds
	}
	scheduler := background.Scheduler{DB: a.DB, Ready: a.Extensions.BackgroundReady}
	scheduler.Classes = []background.Class{
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.ReleaseWorker.RunOne(c, owner, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.Themes.RunPreviewJob(c, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.Extensions.RunOne(c, owner, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.Operations.RunOne(c, owner, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.searchPushWorker(c, owner, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.Notifications.RunSecurity(c, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			return a.Notifications.RunReply(c, owns)
		},
		func(c context.Context, owner string, owns func() bool) (bool, error) {
			row, e := a.DB.One(c, "SELECT changed_at FROM snapshot_dirty WHERE id=1")
			if e != nil {
				return false, e
			}
			if row != nil && time.Now().UnixMilli()-row.Int("changed_at") > snapshotInterval*1000 {
				targets, e := a.providerTargets(c)
				if e != nil {
					return false, e
				}
				ids := []string{}
				for _, t := range targets {
					ids = append(ids, t.ID)
				}
				_, e = a.Publishing.QueueServiceRefresh(c, ids)
				return true, e
			}
			return false, nil
		},
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	nextMaintenance := time.Now()
	nextCheckpoint := time.Now().Add(5 * time.Minute)
	nextStateCleanup := time.Now().Add(5 * time.Minute)
	for {
		if ctx.Err() != nil {
			return
		}
		worked, e := false, error(nil)
		if a.DB.Maintenance.Enter() {
			worked, e = scheduler.Once(ctx)
			now := time.Now()
			if now.After(nextMaintenance) {
				_ = a.Analytics.Maintain(ctx)
				nextMaintenance = now.Add(time.Minute)
			}
			if now.After(nextCheckpoint) {
				_ = a.DB.Checkpoint(ctx)
				nextCheckpoint = now.Add(5 * time.Minute)
			}
			if now.After(nextStateCleanup) {
				_ = a.cleanupExpiredState(ctx, now)
				nextStateCleanup = now.Add(stateCleanupInterval)
			}
			a.DB.Maintenance.Leave()
		}
		if worked && e == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
