package httpapi

import (
	"context"
	"time"
)

const (
	stateCleanupBatchSize  = 500
	stateCleanupMaxBatches = 10
	stateCleanupInterval   = time.Hour
	operationsRetention    = 90 * 24 * time.Hour
	challengeRetention     = 24 * time.Hour
	// Small safety margin avoids lexicographical edge cases between RFC3339Nano
	// and millisecond-precision ISO UTC timestamps within the same minute.
	isoExpiryMargin = time.Minute
)

// cleanupExpiredState prunes expired ephemeral rows in bounded batches so
// long-running instances do not grow SQLite and backup times unboundedly.
func (a *App) cleanupExpiredState(ctx context.Context, now time.Time) error {
	utcNow := now.UTC()
	const isoFmt = "2006-01-02T15:04:05.000Z"
	safeNowISO := utcNow.Add(-isoExpiryMargin).Format(isoFmt)
	challengeCutoff := utcNow.Add(-challengeRetention).Format(isoFmt)
	operationsCutoff := utcNow.Add(-operationsRetention).Format(isoFmt)
	nowMs := utcNow.UnixMilli()

	queries := []struct {
		sql string
		arg any
	}{
		{"DELETE FROM rate_limits WHERE key IN (SELECT key FROM rate_limits WHERE expires_at<=? LIMIT 500)", nowMs},
		{"DELETE FROM visitors WHERE token_hash IN (SELECT token_hash FROM visitors WHERE expires_at<? LIMIT 500)", safeNowISO},
		{"DELETE FROM sessions WHERE token_hash IN (SELECT token_hash FROM sessions WHERE expires_at<? LIMIT 500)", safeNowISO},
		{"DELETE FROM theme_preview_tickets WHERE token_hash IN (SELECT token_hash FROM theme_preview_tickets WHERE expires_at<? LIMIT 500)", safeNowISO},
		{"DELETE FROM theme_preview_sessions WHERE token_hash IN (SELECT token_hash FROM theme_preview_sessions WHERE expires_at<? LIMIT 500)", safeNowISO},
		{"DELETE FROM auth_challenges WHERE id IN (SELECT id FROM auth_challenges WHERE expires_at<? AND id NOT IN (SELECT event_id FROM security_mail_jobs WHERE state='queued') LIMIT 500)", challengeCutoff},
		{"DELETE FROM operations WHERE rowid IN (SELECT rowid FROM operations WHERE created_at<? LIMIT 500)", operationsCutoff},
	}

	for _, q := range queries {
		for range stateCleanupMaxBatches {
			if err := ctx.Err(); err != nil {
				return err
			}
			var affected int64
			err := a.DB.Tx(ctx, func(txCtx context.Context) error {
				res, e := a.DB.Exec(txCtx, q.sql, q.arg)
				if e != nil {
					return e
				}
				affected, e = res.RowsAffected()
				return e
			})
			if err != nil {
				return err
			}
			if affected < stateCleanupBatchSize {
				break
			}
		}
	}
	return nil
}
