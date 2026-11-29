package database

import (
	"context"
	"errors"
)

// The instance has never been deployed, so the Go schema is created in one step
// instead of replaying historical migrations. A database created by the former
// multi-runtime design is refused rather than silently rewritten: its executor,
// upload and scan tables describe a topology that no longer exists.
const LatestGoSchema = 1

func (s *Store) migrateGo(ctx context.Context, fresh bool) error {
	return s.Tx(ctx, func(ctx context.Context) error {
		if _, e := s.Exec(ctx, `CREATE TABLE IF NOT EXISTS go_schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)`); e != nil {
			return e
		}
		row, e := s.One(ctx, "SELECT max(version) version FROM go_schema_migrations")
		if e != nil {
			return e
		}
		if row.Int("version") > LatestGoSchema {
			return errors.New("database was created by a newer core runtime; start from a fresh data directory after taking a backup")
		}
		if row.Int("version") == LatestGoSchema {
			return nil
		}
		if _, e = s.Exec(ctx, schemaGo); e != nil {
			return e
		}
		// Historical releases predate the reference index; backfill it so a
		// withdrawal can find what each release froze.
		if e = s.backfillReleaseIndex(ctx); e != nil {
			return e
		}
		if _, e = s.Exec(ctx, "INSERT INTO go_schema_migrations VALUES(?,?)", LatestGoSchema, Now()); e != nil {
			return e
		}
		_ = fresh
		return nil
	})
}

// schemaGo owns everything the Go core adds to the frozen content schema.
const schemaGo = `
CREATE TABLE go_executor_tasks(
 id TEXT PRIMARY KEY,kind TEXT NOT NULL,input_path TEXT NOT NULL,input_digest TEXT NOT NULL,
 state TEXT NOT NULL,output_path TEXT,error_code TEXT,created_at TEXT NOT NULL,updated_at TEXT NOT NULL);
CREATE INDEX go_executor_tasks_pending ON go_executor_tasks(kind,state,created_at);

CREATE TABLE asset_executor_jobs(asset_job_id TEXT NOT NULL,stage TEXT NOT NULL,execution_job_id TEXT NOT NULL,PRIMARY KEY(asset_job_id,stage));

CREATE TABLE go_artifact_builds(output_dir TEXT PRIMARY KEY,bundle_sha256 TEXT NOT NULL,release_id TEXT NOT NULL,executor_task_id TEXT,created_at TEXT NOT NULL);

CREATE TABLE go_render_cache(cache_key TEXT PRIMARY KEY,executor_task_id TEXT NOT NULL,created_at TEXT NOT NULL);

CREATE TABLE go_upload_tasks(task_key TEXT PRIMARY KEY,intent_digest TEXT NOT NULL,result_json TEXT,created_at TEXT NOT NULL);

CREATE TABLE deployment_target_bindings(deployment_id TEXT PRIMARY KEY,target_snapshot TEXT NOT NULL);
INSERT OR IGNORE INTO deployment_target_bindings(deployment_id,target_snapshot) SELECT d.id,p.target_snapshot FROM deployments d JOIN deployment_preflights p ON p.release_id=d.release_id AND p.target_id=d.target WHERE p.target_snapshot!='null';

CREATE TABLE agent_grants(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,instance_id TEXT NOT NULL,token_hash TEXT UNIQUE,grant_json TEXT NOT NULL,security_version INTEGER NOT NULL,permissions_version INTEGER NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL,revoked_at TEXT);
CREATE INDEX agent_grants_account ON agent_grants(account_id);
CREATE TABLE agent_oauth_sessions(signature TEXT PRIMARY KEY,kind TEXT NOT NULL,request_id TEXT NOT NULL,payload TEXT NOT NULL,active INTEGER NOT NULL DEFAULT 1);
CREATE INDEX agent_oauth_requests ON agent_oauth_sessions(request_id,kind);
CREATE TABLE agent_oauth_consents(id TEXT PRIMARY KEY,account_id TEXT NOT NULL,session_hash TEXT NOT NULL,authorize_query TEXT NOT NULL,expires_at TEXT NOT NULL,consumed_at TEXT);
CREATE TABLE agent_operations(id TEXT NOT NULL,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,operation TEXT NOT NULL,request_hash TEXT NOT NULL,state TEXT NOT NULL,result_json TEXT,error_code TEXT,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,request_json TEXT NOT NULL DEFAULT '{}',PRIMARY KEY(grant_id,id));
CREATE INDEX agent_operations_account ON agent_operations(account_id,created_at);
CREATE TABLE agent_plans(id TEXT PRIMARY KEY,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,operation TEXT NOT NULL,digest TEXT NOT NULL,state TEXT NOT NULL,plan_json TEXT NOT NULL,input_json TEXT NOT NULL,fingerprint TEXT NOT NULL,created_at TEXT NOT NULL,expires_at TEXT NOT NULL,approved_at TEXT,executed_at TEXT,result_json TEXT);
CREATE INDEX agent_plans_account ON agent_plans(account_id,created_at);
CREATE TABLE agent_job_grants(kind TEXT NOT NULL,job_id TEXT NOT NULL,grant_id TEXT NOT NULL,operation TEXT NOT NULL,approval_id TEXT NOT NULL DEFAULT '',oauth_scopes TEXT,PRIMARY KEY(kind,job_id));
CREATE TABLE agent_diagnostics(id TEXT PRIMARY KEY,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,report_json TEXT NOT NULL,created_at TEXT NOT NULL);
CREATE TABLE agent_candidates(id TEXT PRIMARY KEY,grant_id TEXT NOT NULL,account_id TEXT NOT NULL,request_json TEXT NOT NULL,fingerprint TEXT NOT NULL,bundle_json TEXT NOT NULL,artifact_json TEXT,state TEXT NOT NULL,error_code TEXT,created_at TEXT NOT NULL,expires_at TEXT NOT NULL);

CREATE TABLE IF NOT EXISTS release_operations(actor_id TEXT NOT NULL,operation_id TEXT NOT NULL,request_hash TEXT NOT NULL,result TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(actor_id,operation_id));
CREATE TABLE IF NOT EXISTS release_summaries(release_id TEXT PRIMARY KEY REFERENCES releases(id),theme TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS release_content_refs(release_id TEXT NOT NULL REFERENCES releases(id),content_id TEXT NOT NULL,PRIMARY KEY(release_id,content_id));
CREATE INDEX IF NOT EXISTS release_content_refs_content ON release_content_refs(content_id);
CREATE TABLE IF NOT EXISTS release_comment_refs(release_id TEXT NOT NULL REFERENCES releases(id),comment_id TEXT NOT NULL,PRIMARY KEY(release_id,comment_id));
CREATE INDEX IF NOT EXISTS release_comment_refs_comment ON release_comment_refs(comment_id);

CREATE TABLE IF NOT EXISTS search_push_settings(id INTEGER PRIMARY KEY CHECK(id=1),value TEXT NOT NULL,revision INTEGER NOT NULL,updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS search_submissions(
 id TEXT PRIMARY KEY,release_id TEXT NOT NULL REFERENCES releases(id),engine TEXT NOT NULL,
 urls TEXT NOT NULL,truncated INTEGER NOT NULL DEFAULT 0,state TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,next_attempt INTEGER NOT NULL DEFAULT 0,
 status_code INTEGER,submitted INTEGER,message TEXT,
 created_at TEXT NOT NULL,updated_at TEXT NOT NULL,UNIQUE(release_id,engine));
CREATE INDEX IF NOT EXISTS search_submissions_due ON search_submissions(state,next_attempt);

CREATE TABLE IF NOT EXISTS legacy_stats(
 subject_id TEXT PRIMARY KEY,
 views INTEGER NOT NULL DEFAULT 0 CHECK(views>=0),
 likes INTEGER NOT NULL DEFAULT 0 CHECK(likes>=0),
 updated_at TEXT NOT NULL);
`

// backfillReleaseIndex records which contents and comments each existing release
// froze, plus the small theme summary the release list reads. Without it a
// withdrawal would have to decode every historical bundle inside the single
// write transaction, and the list would load full bundles to show a theme name.
func (s *Store) backfillReleaseIndex(ctx context.Context) error {
	rows, err := s.Query(ctx, `SELECT r.id id,r.bundle bundle FROM releases r
WHERE r.id NOT IN (SELECT release_id FROM release_content_refs)
  AND r.id NOT IN (SELECT release_id FROM release_comment_refs)`)
	if err != nil {
		return err
	}
	for _, row := range rows {
		contents, comments, err := ReleaseBundleRefs(row.String("bundle"))
		if err != nil {
			return err
		}
		id := row.String("id")
		for _, content := range contents {
			if _, err = s.Exec(ctx, "INSERT OR IGNORE INTO release_content_refs VALUES(?,?)", id, content); err != nil {
				return err
			}
		}
		for _, comment := range comments {
			if _, err = s.Exec(ctx, "INSERT OR IGNORE INTO release_comment_refs VALUES(?,?)", id, comment); err != nil {
				return err
			}
		}
	}
	rows, err = s.Query(ctx, "SELECT r.id id,r.bundle bundle FROM releases r WHERE r.id NOT IN (SELECT release_id FROM release_summaries)")
	if err != nil {
		return err
	}
	for _, row := range rows {
		summary, err := ReleaseThemeSummary(row.String("bundle"))
		if err != nil {
			return err
		}
		if _, err = s.Exec(ctx, "INSERT OR REPLACE INTO release_summaries VALUES(?,?)", row.String("id"), summary); err != nil {
			return err
		}
	}
	return nil
}
