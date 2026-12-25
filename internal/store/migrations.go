package store

import (
	"context"
	"fmt"
)

const active = "status IN ('pending','downloading','paused','moving')"

// 已发布的迁移只追加，不修改历史版本。
var migrations = []string{`
CREATE TABLE app_settings (
    key TEXT PRIMARY KEY NOT NULL,
    value TEXT NOT NULL DEFAULT '',
    encrypted INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE tg_dialogs_cache (
    peer_key TEXT PRIMARY KEY NOT NULL,
    peer_type TEXT NOT NULL DEFAULT '',
    raw_peer_id INTEGER NOT NULL DEFAULT 0,
    tdl_chat_arg TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE sources (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    peer_type TEXT NOT NULL DEFAULT '',
    raw_peer_id INTEGER NOT NULL DEFAULT 0,
    tdl_chat_arg TEXT NOT NULL DEFAULT '',
    title TEXT NOT NULL DEFAULT '',
    username TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 0,
    auto_watch INTEGER NOT NULL DEFAULT 0,
    poll_interval_sec INTEGER NOT NULL DEFAULT 0,
    watermark_initialized INTEGER NOT NULL DEFAULT 0,
    last_seen_msg_id INTEGER NOT NULL DEFAULT 0,
    last_polled_at INTEGER,
    target_dir TEXT NOT NULL DEFAULT '',
    media_mode TEXT NOT NULL DEFAULT '',
    naming_template TEXT NOT NULL DEFAULT '',
    filter_rules_json TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(account_id,peer_key)
);

CREATE TABLE pending_media_groups (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL REFERENCES sources(id),
    peer_key TEXT NOT NULL DEFAULT '',
    grouped_id INTEGER NOT NULL DEFAULT 0,
    origin TEXT NOT NULL DEFAULT '',
    messages_json TEXT NOT NULL DEFAULT '',
    first_seen_at INTEGER NOT NULL DEFAULT (unixepoch()),
    last_seen_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(peer_key,grouped_id,origin)
);

CREATE TABLE source_season_counters (
    source_id INTEGER NOT NULL REFERENCES sources(id),
    season_year INTEGER NOT NULL DEFAULT 0,
    next_episode INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY(source_id,season_year)
);

CREATE TABLE scan_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL REFERENCES sources(id),
    mode TEXT NOT NULL DEFAULT '',
    params_json TEXT NOT NULL DEFAULT '',
    upper_bound_msg_id INTEGER NOT NULL DEFAULT 0,
    cursor_msg_id INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT '',
    scanned_count INTEGER NOT NULL DEFAULT 0,
    matched_count INTEGER NOT NULL DEFAULT 0,
    skipped_count INTEGER NOT NULL DEFAULT 0,
    error_msg TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE download_batches (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    namespace TEXT NOT NULL DEFAULT '',
    batch_dir TEXT NOT NULL DEFAULT '',
    manifest_files_json TEXT NOT NULL DEFAULT '',
    task_ids_json TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    interrupted_reason TEXT NOT NULL DEFAULT '',
    can_continue INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE download_tasks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL REFERENCES sources(id),
    scan_job_id INTEGER REFERENCES scan_jobs(id) ON DELETE SET NULL,
    batch_id INTEGER REFERENCES download_batches(id),
    attempt_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    grouped_id INTEGER NOT NULL DEFAULT 0,
    part_index INTEGER NOT NULL DEFAULT 0,
    part_total INTEGER NOT NULL DEFAULT 0,
    tg_file_unique_id TEXT NOT NULL DEFAULT '',
    file_name TEXT NOT NULL DEFAULT '',
    file_size INTEGER NOT NULL DEFAULT 0,
    duration_sec REAL NOT NULL DEFAULT 0,
    width INTEGER NOT NULL DEFAULT 0,
    height INTEGER NOT NULL DEFAULT 0,
    mime_type TEXT NOT NULL DEFAULT '',
    caption TEXT NOT NULL DEFAULT '',
    msg_date INTEGER NOT NULL DEFAULT 0,
    tdl_msg_json TEXT NOT NULL DEFAULT '',
    season_year INTEGER NOT NULL DEFAULT 0,
    episode_num INTEGER NOT NULL DEFAULT 0,
    download_verified_at INTEGER,
    verified_size INTEGER NOT NULL DEFAULT 0,
    verified_sha256 TEXT NOT NULL DEFAULT '',
    publish_state TEXT NOT NULL DEFAULT '',
    intended_final_path TEXT NOT NULL DEFAULT '',
    staging_path TEXT NOT NULL DEFAULT '',
    final_path TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    pause_reason TEXT NOT NULL DEFAULT 'none',
    downloaded_bytes INTEGER NOT NULL DEFAULT 0,
    retry_count INTEGER NOT NULL DEFAULT 0,
    error_code TEXT NOT NULL DEFAULT '',
    error_msg TEXT NOT NULL DEFAULT '',
    nfo_generated INTEGER NOT NULL DEFAULT 0,
    poster_generated INTEGER NOT NULL DEFAULT 0,
    priority INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    completed_at INTEGER,
    CHECK(status IN ('pending','downloading','moving','paused','failed','completed','cancelled'))
);

CREATE TABLE downloaded_index (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    tg_file_unique_id TEXT NOT NULL DEFAULT '',
    file_size INTEGER NOT NULL DEFAULT 0,
    file_sha256 TEXT NOT NULL DEFAULT '',
    final_path TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(account_id,peer_key,msg_id)
);

CREATE TABLE audit_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    level TEXT NOT NULL DEFAULT '',
    category TEXT NOT NULL DEFAULT '',
    source_id INTEGER,
    task_id INTEGER,
    message TEXT NOT NULL DEFAULT '',
    detail_json TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE INDEX idx_scan_source_status ON scan_jobs(source_id,status);
CREATE INDEX idx_task_queue ON download_tasks(status,priority DESC,created_at ASC);
CREATE UNIQUE INDEX uq_active_download ON download_tasks(account_id,peer_key,msg_id) WHERE ` + active + `;
CREATE INDEX idx_active_file_uid ON download_tasks(account_id,tg_file_unique_id) WHERE ` + active + `;
CREATE INDEX idx_downloaded_uid ON downloaded_index(account_id,tg_file_unique_id);
`, `
ALTER TABLE sources ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0;
`, `
ALTER TABLE sources ADD COLUMN routing_rules_json TEXT NOT NULL DEFAULT '';
ALTER TABLE sources ADD COLUMN context_tag_json TEXT NOT NULL DEFAULT '';
ALTER TABLE sources ADD COLUMN is_system INTEGER NOT NULL DEFAULT 0;

ALTER TABLE download_tasks ADD COLUMN redownload_strategy TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN replaces_task_id INTEGER;
ALTER TABLE download_tasks ADD COLUMN matched_rule_name TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN matched_tags_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE download_tasks ADD COLUMN resolved_target_dir TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN resolved_media_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN resolved_category TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN resolved_template TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN nfo_genres_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE download_tasks ADD COLUMN extra_tags_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE download_tasks ADD COLUMN stall_retry_count INTEGER NOT NULL DEFAULT 0;
`, `
ALTER TABLE download_tasks ADD COLUMN superseded_by_task_id INTEGER;
CREATE INDEX idx_task_active_final_path ON download_tasks(final_path) WHERE status='completed' AND final_path != '' AND superseded_by_task_id IS NULL;
UPDATE download_tasks
   SET superseded_by_task_id = (
     SELECT newer.id FROM download_tasks newer
      WHERE newer.replaces_task_id = download_tasks.id
        AND newer.status = 'completed'
      ORDER BY newer.id DESC LIMIT 1
   )
 WHERE status = 'completed'
   AND superseded_by_task_id IS NULL
   AND EXISTS (
     SELECT 1 FROM download_tasks newer
      WHERE newer.replaces_task_id = download_tasks.id
        AND newer.status = 'completed'
   );
`, `
ALTER TABLE download_tasks ADD COLUMN asset_warning TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN media_refresh_state TEXT NOT NULL DEFAULT 'none';
ALTER TABLE download_tasks ADD COLUMN media_refresh_error TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN media_refreshed_at INTEGER;

CREATE TABLE media_refresh_jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_ids_json TEXT NOT NULL DEFAULT '[]',
    items_json TEXT NOT NULL DEFAULT '[]',
    target_url TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_retry_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX idx_media_refresh_due ON media_refresh_jobs(status, next_retry_at);
`, `
CREATE INDEX idx_group_active_uid ON download_tasks(tg_file_unique_id) WHERE ` + active + `;
CREATE INDEX idx_group_downloaded_uid ON downloaded_index(tg_file_unique_id);
`}

func (s *Store) Migrate() error {
	return s.Write(context.Background(), func(tx *Tx) error {
		var version int
		if err := tx.db.Get(&version, "PRAGMA user_version"); err != nil {
			return err
		}
		if version < 0 || version > len(migrations) {
			return fmt.Errorf("不支持的数据库版本 %d", version)
		}
		for i := version; i < len(migrations); i++ {
			if _, err := tx.db.Exec(migrations[i]); err != nil {
				return fmt.Errorf("迁移到版本 %d 失败: %w", i+1, err)
			}
			if _, err := tx.db.Exec(fmt.Sprintf("PRAGMA user_version=%d", i+1)); err != nil {
				return err
			}
		}
		return nil
	})
}
