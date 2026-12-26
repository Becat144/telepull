package store

import (
	"context"
	"fmt"
)

const active = "status IN ('pending','downloading','paused','moving')"

// v25AssetBackfill 把既有下载索引回填进资产索引，可安全重复执行。
const v25AssetBackfill = `
INSERT OR IGNORE INTO assets(account_id, peer_key, msg_id, kind, final_path, size, sha256, created_at)
SELECT account_id, peer_key, msg_id, 'telegram', final_path, file_size, file_sha256, created_at
  FROM downloaded_index
 WHERE final_path != '' AND final_path NOT LIKE 'https://%';

INSERT OR IGNORE INTO asset_links(asset_id, index_id, role)
SELECT a.id, d.id, 'primary'
  FROM downloaded_index d
  JOIN assets a ON a.account_id = d.account_id AND a.final_path = d.final_path
 WHERE d.final_path != '' AND d.final_path NOT LIKE 'https://%';
`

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
`, `
ALTER TABLE sources ADD COLUMN scope_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE sources ADD COLUMN ad_policy_json TEXT NOT NULL DEFAULT '{}';

ALTER TABLE download_tasks ADD COLUMN manual_rank INTEGER NOT NULL DEFAULT 0;
ALTER TABLE download_tasks ADD COLUMN intake_id TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN codec_hint TEXT NOT NULL DEFAULT '';
ALTER TABLE download_tasks ADD COLUMN pool_id INTEGER NOT NULL DEFAULT 0;
UPDATE download_tasks SET manual_rank = id * 1024 WHERE manual_rank = 0;

CREATE TABLE plans (
    id TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1,
    expires_at INTEGER NOT NULL,
    request_hash TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE plan_items (
    plan_id TEXT NOT NULL,
    item_key TEXT NOT NULL,
    version TEXT NOT NULL DEFAULT '',
    decision TEXT NOT NULL DEFAULT '',
    selected INTEGER NOT NULL DEFAULT 0,
    payload_json TEXT NOT NULL DEFAULT '{}',
    result TEXT NOT NULL DEFAULT '',
    task_id INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(plan_id, item_key)
);

CREATE TABLE plan_commits (
    account_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL,
    request_id TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    response_json TEXT NOT NULL,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY(account_id, kind, request_id)
);

CREATE TABLE jobs (
    id TEXT PRIMARY KEY,
    account_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL,
    dedupe_key TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'pending',
    progress INTEGER NOT NULL DEFAULT 0,
    cursor TEXT NOT NULL DEFAULT '',
    payload_json TEXT NOT NULL DEFAULT '{}',
    result_json TEXT NOT NULL DEFAULT '{}',
    lease_until INTEGER NOT NULL DEFAULT 0,
    attempt INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    error_code TEXT NOT NULL DEFAULT '',
    error_msg TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX idx_jobs_state_next ON jobs(state, next_at);
CREATE INDEX idx_jobs_active_dedupe ON jobs(account_id, kind, dedupe_key) WHERE state IN ('pending','running');

CREATE TABLE quota_reservations (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    day TEXT NOT NULL,
    task_id INTEGER NOT NULL,
    generation INTEGER NOT NULL DEFAULT 0,
    bytes INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'reserved',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(account_id, task_id, generation)
);

CREATE TABLE completion_actions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    scope TEXT NOT NULL DEFAULT 'current_active',
    task_ids_json TEXT NOT NULL DEFAULT '[]',
    trigger_mode TEXT NOT NULL DEFAULT 'all_terminal',
    actions_json TEXT NOT NULL DEFAULT '[]',
    state TEXT NOT NULL DEFAULT 'active',
    receipts_json TEXT NOT NULL DEFAULT '{}',
    revision INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE reply_watches (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL,
    post_id INTEGER NOT NULL,
    discussion_peer TEXT NOT NULL DEFAULT '',
    root_id INTEGER NOT NULL DEFAULT 0,
    cursor INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'active',
    updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(source_id, post_id)
);

CREATE TABLE task_origins (
    task_id INTEGER PRIMARY KEY,
    parent_source_id INTEGER NOT NULL DEFAULT 0,
    post_id INTEGER NOT NULL DEFAULT 0,
    discussion_peer TEXT NOT NULL DEFAULT '',
    comment_msg_id INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE catalog_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    grouped_id INTEGER NOT NULL DEFAULT 0,
    msg_date INTEGER NOT NULL DEFAULT 0,
    sender_kind TEXT NOT NULL DEFAULT '',
    sender_id INTEGER NOT NULL DEFAULT 0,
    topic_id INTEGER NOT NULL DEFAULT 0,
    caption_excerpt TEXT NOT NULL DEFAULT '',
    tags_text TEXT NOT NULL DEFAULT '',
    file_name TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    duration REAL NOT NULL DEFAULT 0,
    width INTEGER NOT NULL DEFAULT 0,
    height INTEGER NOT NULL DEFAULT 0,
    rotation INTEGER NOT NULL DEFAULT 0,
    codec_hint TEXT NOT NULL DEFAULT '',
    raw_json TEXT NOT NULL DEFAULT '',
    revision TEXT NOT NULL DEFAULT '',
    expires_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE(account_id, peer_key, msg_id)
);
CREATE INDEX idx_catalog_source_date ON catalog_items(account_id, source_id, msg_date DESC);
CREATE INDEX idx_catalog_date ON catalog_items(account_id, msg_date DESC, id DESC);

CREATE TABLE catalog_decisions (
    item_id INTEGER NOT NULL,
    decision_source_id INTEGER NOT NULL,
    rule_rev TEXT NOT NULL DEFAULT '',
    decision_json TEXT NOT NULL DEFAULT '{}',
    PRIMARY KEY(item_id, decision_source_id)
);

CREATE TABLE message_revisions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    revision TEXT NOT NULL DEFAULT '',
    edit_date INTEGER NOT NULL DEFAULT 0,
    document_id INTEGER NOT NULL DEFAULT 0,
    file_size INTEGER NOT NULL DEFAULT 0,
    caption_norm TEXT NOT NULL DEFAULT '',
    decision_json TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'pending',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(account_id, peer_key, msg_id, revision)
);

CREATE TABLE command_receipts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    channel TEXT NOT NULL,
    external_id TEXT NOT NULL,
    account_id INTEGER NOT NULL DEFAULT 0,
    action TEXT NOT NULL,
    result_json TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(channel, external_id)
);

CREATE TABLE source_health (
    source_id INTEGER PRIMARY KEY,
    state TEXT NOT NULL DEFAULT 'healthy',
    last_ok INTEGER,
    reason TEXT NOT NULL DEFAULT '',
    consecutive INTEGER NOT NULL DEFAULT 0,
    next_check INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE assets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL DEFAULT 'telegram',
    root_id TEXT NOT NULL DEFAULT '',
    relative_path TEXT NOT NULL DEFAULT '',
    final_path TEXT NOT NULL DEFAULT '',
    caption TEXT NOT NULL DEFAULT '',
    device INTEGER NOT NULL DEFAULT 0,
    inode INTEGER NOT NULL DEFAULT 0,
    size INTEGER NOT NULL DEFAULT 0,
    mtime_ns INTEGER NOT NULL DEFAULT 0,
    sha256 TEXT NOT NULL DEFAULT '',
    file_version INTEGER NOT NULL DEFAULT 1,
    state TEXT NOT NULL DEFAULT 'healthy',
    protected INTEGER NOT NULL DEFAULT 0,
    favorite INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(account_id, final_path)
);
CREATE INDEX idx_assets_dedup ON assets(account_id, size, sha256);

CREATE TABLE asset_links (
    asset_id INTEGER NOT NULL,
    index_id INTEGER NOT NULL,
    role TEXT NOT NULL DEFAULT 'primary',
    PRIMARY KEY(asset_id, index_id)
);

CREATE TABLE fingerprints (
    asset_id INTEGER NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    frame_no INTEGER NOT NULL,
    hash INTEGER NOT NULL DEFAULT 0,
    quality INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY(asset_id, version, frame_no)
);

CREATE TABLE similar_pairs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    left_id INTEGER NOT NULL,
    right_id INTEGER NOT NULL,
    score REAL NOT NULL DEFAULT 0,
    decision TEXT NOT NULL DEFAULT 'pending',
    version INTEGER NOT NULL DEFAULT 1,
    preferred_asset_id INTEGER NOT NULL DEFAULT 0,
    policy_rev INTEGER NOT NULL DEFAULT 0,
    explanation TEXT NOT NULL DEFAULT '',
    UNIQUE(left_id, right_id)
);

CREATE TABLE skip_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    file_name TEXT NOT NULL DEFAULT '',
    caption_excerpt TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    duration_sec REAL NOT NULL DEFAULT 0,
    width INTEGER NOT NULL DEFAULT 0,
    height INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    rule_rev TEXT NOT NULL DEFAULT '',
    first_at INTEGER NOT NULL DEFAULT (unixepoch()),
    last_at INTEGER NOT NULL DEFAULT (unixepoch()),
    count INTEGER NOT NULL DEFAULT 1,
    details_json TEXT NOT NULL DEFAULT '{}',
    UNIQUE(account_id, source_id, peer_key, msg_id, reason, rule_rev)
);

CREATE TABLE rule_templates (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    body_json TEXT NOT NULL DEFAULT '{}',
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE source_rule_history (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    source_id INTEGER NOT NULL,
    template_id INTEGER NOT NULL DEFAULT 0,
    prev_filter_json TEXT NOT NULL DEFAULT '{}',
    prev_routing_json TEXT NOT NULL DEFAULT '{}',
    revision INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE ad_templates (
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL DEFAULT 0,
    day TEXT NOT NULL,
    norm_hash TEXT NOT NULL,
    sample_excerpt TEXT NOT NULL DEFAULT '',
    hits INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY(account_id, source_id, day, norm_hash)
);

CREATE TABLE media_probe (
    asset_id INTEGER PRIMARY KEY,
    file_version INTEGER NOT NULL DEFAULT 1,
    probe_version INTEGER NOT NULL DEFAULT 1,
    format TEXT NOT NULL DEFAULT '',
    video_codec TEXT NOT NULL DEFAULT '',
    audio_codecs_json TEXT NOT NULL DEFAULT '[]',
    subtitle_streams_json TEXT NOT NULL DEFAULT '[]',
    width INTEGER NOT NULL DEFAULT 0,
    height INTEGER NOT NULL DEFAULT 0,
    fps TEXT NOT NULL DEFAULT '',
    streams_json TEXT NOT NULL DEFAULT '[]',
    duration_ms INTEGER NOT NULL DEFAULT 0,
    bit_rate INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'ok',
    checked_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE asset_derivatives (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    asset_id INTEGER NOT NULL,
    kind TEXT NOT NULL,
    source_version INTEGER NOT NULL DEFAULT 1,
    preset TEXT NOT NULL DEFAULT 'default',
    relative_path TEXT NOT NULL DEFAULT '',
    output_asset_id INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'pending',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(asset_id, kind, source_version, preset)
);

CREATE TABLE subtitle_candidates (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    source_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    grouped_id INTEGER NOT NULL DEFAULT 0,
    reply_to INTEGER NOT NULL DEFAULT 0,
    file_name TEXT NOT NULL DEFAULT '',
    stem TEXT NOT NULL DEFAULT '',
    ext TEXT NOT NULL DEFAULT '',
    lang TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL DEFAULT 0,
    paired_asset_id INTEGER NOT NULL DEFAULT 0,
    match_basis TEXT NOT NULL DEFAULT '',
    local_path TEXT NOT NULL DEFAULT '',
    expires_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE(account_id, peer_key, msg_id)
);

CREATE TABLE storage_pools (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    strategy TEXT NOT NULL DEFAULT 'ordered',
    enabled INTEGER NOT NULL DEFAULT 1,
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE pool_members (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    pool_id INTEGER NOT NULL,
    root_path TEXT NOT NULL,
    subdir TEXT NOT NULL DEFAULT '',
    priority_order INTEGER NOT NULL DEFAULT 0,
    weight INTEGER NOT NULL DEFAULT 1,
    reserve_bytes INTEGER NOT NULL DEFAULT 0,
    mount_fingerprint TEXT NOT NULL DEFAULT ''
);

CREATE TABLE trash_entries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    asset_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    original_path TEXT NOT NULL,
    trash_path TEXT NOT NULL,
    companion_json TEXT NOT NULL DEFAULT '[]',
    size INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    purge_after INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'trashed',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE retention_exclusions (
    account_id INTEGER NOT NULL DEFAULT 0,
    peer_key TEXT NOT NULL DEFAULT '',
    msg_id INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY(account_id, peer_key, msg_id)
);

CREATE TABLE remote_objects (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id INTEGER NOT NULL UNIQUE,
    provider TEXT NOT NULL,
    account_ref TEXT NOT NULL,
    object_key TEXT NOT NULL,
    upload_id TEXT NOT NULL DEFAULT '',
    confirmed_offset INTEGER NOT NULL DEFAULT 0,
    parts_json TEXT NOT NULL DEFAULT '[]',
    checksum_kind TEXT NOT NULL DEFAULT '',
    checksum_value TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'uploading',
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE proxy_failover_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    from_node_id TEXT NOT NULL DEFAULT '',
    to_node_id TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE node_samples (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    node_id TEXT NOT NULL,
    config_rev INTEGER NOT NULL DEFAULT 0,
    at INTEGER NOT NULL DEFAULT (unixepoch()),
    ok INTEGER NOT NULL DEFAULT 0,
    rtt_ms INTEGER NOT NULL DEFAULT 0,
    probe_bps INTEGER NOT NULL DEFAULT 0,
    observed_bps INTEGER NOT NULL DEFAULT 0,
    bytes INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE asset_checks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    asset_id INTEGER NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    run_id TEXT NOT NULL DEFAULT '',
    mode TEXT NOT NULL DEFAULT 'quick',
    state TEXT NOT NULL DEFAULT 'healthy',
    checked_at INTEGER NOT NULL DEFAULT (unixepoch()),
    observed_size INTEGER NOT NULL DEFAULT 0,
    observed_sha256 TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT ''
);

CREATE TABLE repairs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    asset_id INTEGER NOT NULL,
    expected_sha256 TEXT NOT NULL DEFAULT '',
    generation INTEGER NOT NULL DEFAULT 1,
    task_id INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL DEFAULT 'pending',
    attempt INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    reason TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE transfer_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL DEFAULT 0,
    task_id INTEGER NOT NULL,
    generation INTEGER NOT NULL DEFAULT 0,
    attempt_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL DEFAULT 'download',
    event TEXT NOT NULL,
    seq INTEGER NOT NULL DEFAULT 0,
    bytes INTEGER NOT NULL DEFAULT 0,
    at INTEGER NOT NULL DEFAULT (unixepoch()),
    source_id INTEGER NOT NULL DEFAULT 0,
    UNIQUE(account_id, task_id, generation, attempt_id, event, seq)
);

CREATE TABLE stats_hourly (
    account_id INTEGER NOT NULL DEFAULT 0,
    hour_ts INTEGER NOT NULL,
    source_id INTEGER NOT NULL DEFAULT 0,
    kind TEXT NOT NULL DEFAULT 'download',
    downloaded_bytes INTEGER NOT NULL DEFAULT 0,
    uploaded_bytes INTEGER NOT NULL DEFAULT 0,
    ingested_files INTEGER NOT NULL DEFAULT 0,
    ingested_bytes INTEGER NOT NULL DEFAULT 0,
    success_count INTEGER NOT NULL DEFAULT 0,
    fail_count INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY(account_id, hour_ts, source_id, kind)
);

CREATE TABLE report_deliveries (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    profile_id TEXT NOT NULL DEFAULT 'main',
    period_kind TEXT NOT NULL,
    period_start INTEGER NOT NULL,
    channel TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending',
    attempt INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE(profile_id, period_kind, period_start, channel)
);

CREATE TABLE recovery_state (
    scope TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    attempt INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    last_ok INTEGER NOT NULL DEFAULT 0,
    consecutive_ok INTEGER NOT NULL DEFAULT 0,
    revision INTEGER NOT NULL DEFAULT 1,
    detail TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(scope, resource_id)
);

` + v25AssetBackfill}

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
