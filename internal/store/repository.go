package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

// 读池和写事务共用查询方法，事务中能读取本次写入的未提交数据。
type queries struct {
	q interface {
		Get(any, string, ...any) error
		Select(any, string, ...any) error
	}
}

func get[T any](r queries, query string, args ...any) (T, error) {
	var v T
	err := r.q.Get(&v, query, args...)
	return v, err
}

func list[T any](r queries, query string, args ...any) ([]T, error) {
	var rows []T
	err := r.q.Select(&rows, query, args...)
	return rows, err
}

func (r queries) Setting(key string) (Setting, error) {
	return get[Setting](r, "SELECT * FROM app_settings WHERE key=?", key)
}

func (r queries) Dialog(key string) (Dialog, error) {
	return get[Dialog](r, "SELECT * FROM tg_dialogs_cache WHERE peer_key=?", key)
}

func (r queries) Source(key int64) (Source, error) {
	return get[Source](r, "SELECT * FROM sources WHERE id=?", key)
}

func (r queries) MediaGroup(key int64) (MediaGroup, error) {
	return get[MediaGroup](r, "SELECT * FROM pending_media_groups WHERE id=?", key)
}

func (r queries) ScanJob(key int64) (ScanJob, error) {
	return get[ScanJob](r, "SELECT * FROM scan_jobs WHERE id=?", key)
}

func (r queries) Batch(key int64) (Batch, error) {
	return get[Batch](r, "SELECT * FROM download_batches WHERE id=?", key)
}

func (r queries) Task(key int64) (Task, error) {
	return get[Task](r, "SELECT * FROM download_tasks WHERE id=?", key)
}

func (r queries) Downloaded(key int64) (Downloaded, error) {
	return get[Downloaded](r, "SELECT * FROM downloaded_index WHERE id=?", key)
}

func (r queries) AuditLog(key int64) (AuditLog, error) {
	return get[AuditLog](r, "SELECT * FROM audit_logs WHERE id=?", key)
}

func (r queries) Settings() ([]Setting, error) {
	return list[Setting](r, "SELECT * FROM app_settings ORDER BY key")
}

func (r queries) Dialogs() ([]Dialog, error) {
	return list[Dialog](r, "SELECT * FROM tg_dialogs_cache ORDER BY peer_key")
}

func (r queries) Sources() ([]Source, error) {
	return list[Source](r, "SELECT * FROM sources WHERE deleted=0 AND is_system=0 ORDER BY id")
}

func (r queries) AllSources() ([]Source, error) {
	return list[Source](r, "SELECT * FROM sources WHERE deleted=0 ORDER BY id")
}

func (r queries) Groups(sourceID int64) ([]MediaGroup, error) {
	return list[MediaGroup](r, "SELECT * FROM pending_media_groups WHERE source_id=? ORDER BY id", sourceID)
}

func (r queries) Counter(sourceID, year int64) (Counter, error) {
	return get[Counter](r, "SELECT * FROM source_season_counters WHERE source_id=? AND season_year=?", sourceID, year)
}

func (r queries) ScanJobs(sourceID int64) ([]ScanJob, error) {
	return list[ScanJob](r, "SELECT * FROM scan_jobs WHERE source_id=? ORDER BY id", sourceID)
}

func (r queries) Batches(status string) ([]Batch, error) {
	return list[Batch](r, "SELECT * FROM download_batches WHERE status=? ORDER BY id", status)
}

func (r queries) Tasks(status string, limit int) ([]Task, error) {
	return list[Task](r, "SELECT * FROM download_tasks WHERE status=? ORDER BY priority DESC,created_at,id LIMIT ?", status, limit)
}

func (r queries) FindDownloaded(account int64, peer string, msg int64) (Downloaded, error) {
	return get[Downloaded](r, "SELECT * FROM downloaded_index WHERE account_id=? AND peer_key=? AND msg_id=?", account, peer, msg)
}

func (r queries) AuditLogs(limit int) ([]AuditLog, error) {
	return list[AuditLog](r, "SELECT * FROM audit_logs ORDER BY id DESC LIMIT ?", limit)
}

func (tx *Tx) exec(query string, args ...any) error {
	_, err := tx.db.Exec(query, args...)
	return err
}

func (tx *Tx) saveID(id *int64, query string, value any) error {
	stmt, err := tx.db.PrepareNamed(query)
	if err != nil {
		return err
	}
	defer stmt.Close()
	if _, ok := tx.originalIDs[id]; !ok {
		tx.originalIDs[id] = *id
	}
	return stmt.Get(id, value)
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

func (tx *Tx) SaveSetting(v Setting) error {
	_, err := tx.db.NamedExec(`INSERT INTO app_settings (key,value,encrypted)
 VALUES (:key,:value,:encrypted)
 ON CONFLICT(key) DO UPDATE SET
    value=excluded.value,encrypted=excluded.encrypted,
    updated_at=unixepoch()`, v)
	return err
}

func (tx *Tx) DeleteSetting(key string) error {
	return tx.exec("DELETE FROM app_settings WHERE key=?", key)
}

func (tx *Tx) PruneRevocations(before int64) error {
	return tx.exec("DELETE FROM app_settings WHERE key GLOB 'revoked:*' AND updated_at<?", before)
}

func (tx *Tx) SaveDialog(v Dialog) error {
	_, err := tx.db.NamedExec(`INSERT INTO tg_dialogs_cache (peer_key,peer_type,raw_peer_id,tdl_chat_arg,title,username)
 VALUES (:peer_key,:peer_type,:raw_peer_id,:tdl_chat_arg,:title,:username)
 ON CONFLICT(peer_key) DO UPDATE SET
    peer_type=excluded.peer_type,raw_peer_id=excluded.raw_peer_id,
    tdl_chat_arg=excluded.tdl_chat_arg,title=excluded.title,
    username=excluded.username,updated_at=unixepoch()`, v)
	return err
}

func (tx *Tx) DeleteDialog(key string) error {
	return tx.exec("DELETE FROM tg_dialogs_cache WHERE peer_key=?", key)
}

func (tx *Tx) SaveSource(v *Source) error {
	if strings.TrimSpace(v.ScopeJSON) == "" {
		v.ScopeJSON = "{}"
	}
	if strings.TrimSpace(v.AdPolicyJSON) == "" {
		v.AdPolicyJSON = "{}"
	}
	return tx.saveID(&v.ID, `INSERT INTO sources (id,account_id,peer_key,peer_type,raw_peer_id,tdl_chat_arg,
    title,username,enabled,auto_watch,poll_interval_sec,watermark_initialized,
    last_seen_msg_id,last_polled_at,target_dir,media_mode,naming_template,filter_rules_json,
    routing_rules_json,context_tag_json,is_system,scope_json,ad_policy_json)
 VALUES (NULLIF(:id,0),:account_id,:peer_key,:peer_type,:raw_peer_id,:tdl_chat_arg,
    :title,:username,:enabled,:auto_watch,:poll_interval_sec,:watermark_initialized,
    :last_seen_msg_id,:last_polled_at,:target_dir,:media_mode,:naming_template,:filter_rules_json,
    :routing_rules_json,:context_tag_json,:is_system,:scope_json,:ad_policy_json)
 ON CONFLICT(account_id,peer_key) DO UPDATE SET
    peer_type=excluded.peer_type,raw_peer_id=excluded.raw_peer_id,
    tdl_chat_arg=excluded.tdl_chat_arg,title=excluded.title,
    username=excluded.username,enabled=excluded.enabled,
    auto_watch=excluded.auto_watch,poll_interval_sec=excluded.poll_interval_sec,
    target_dir=excluded.target_dir,media_mode=excluded.media_mode,
    naming_template=excluded.naming_template,filter_rules_json=excluded.filter_rules_json,
    routing_rules_json=excluded.routing_rules_json,
    scope_json=excluded.scope_json,ad_policy_json=excluded.ad_policy_json,
    is_system=excluded.is_system,
    deleted=0,
    updated_at=unixepoch() RETURNING id`, v)
}

func (tx *Tx) UpdateContextTag(sourceID int64, rawJSON string) error {
	return changed(tx.db.Exec("UPDATE sources SET context_tag_json=?,updated_at=unixepoch() WHERE id=?", rawJSON, sourceID))
}

func (tx *Tx) EnsureQuickSource(v Source) (Source, error) {
	cur, err := tx.SourceByPeer(v.AccountID, v.PeerKey)
	if err == nil && !cur.Deleted {
		return cur, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Source{}, err
	}
	v.IsSystem = true
	v.Enabled = false
	v.AutoWatch = false
	if v.PollIntervalSec <= 0 {
		v.PollIntervalSec = 300
	}
	if v.FilterRulesJSON == "" {
		v.FilterRulesJSON = "{}"
	}
	if err := tx.SaveSource(&v); err != nil {
		return Source{}, err
	}
	return tx.Source(v.ID)
}

func (tx *Tx) DeleteSource(key int64) error { return tx.exec("DELETE FROM sources WHERE id=?", key) }

func (tx *Tx) SaveGroup(v *MediaGroup) error {
	return tx.saveID(&v.ID, `INSERT INTO pending_media_groups (id,source_id,peer_key,grouped_id,origin,messages_json)
 VALUES (NULLIF(:id,0),:source_id,:peer_key,:grouped_id,:origin,:messages_json)
 ON CONFLICT(peer_key,grouped_id,origin) DO UPDATE SET
    messages_json=excluded.messages_json,last_seen_at=unixepoch() WHERE source_id=excluded.source_id RETURNING id`, v)
}

func (tx *Tx) DeleteGroup(key int64) error {
	return tx.exec("DELETE FROM pending_media_groups WHERE id=?", key)
}

func (tx *Tx) SaveScanJob(v *ScanJob) error {
	v.ErrorMsg = redact.RedactString(v.ErrorMsg)
	return tx.saveID(&v.ID, `INSERT INTO scan_jobs (id,source_id,mode,params_json,upper_bound_msg_id,cursor_msg_id,
    status,scanned_count,matched_count,skipped_count,error_msg)
 VALUES (NULLIF(:id,0),:source_id,:mode,:params_json,:upper_bound_msg_id,:cursor_msg_id,
    :status,:scanned_count,:matched_count,:skipped_count,:error_msg)
 ON CONFLICT(id) DO UPDATE SET
    source_id=excluded.source_id,mode=excluded.mode,
    params_json=excluded.params_json,upper_bound_msg_id=excluded.upper_bound_msg_id,
    cursor_msg_id=excluded.cursor_msg_id,status=excluded.status,
    scanned_count=excluded.scanned_count,matched_count=excluded.matched_count,
    skipped_count=excluded.skipped_count,error_msg=excluded.error_msg,
    updated_at=unixepoch() RETURNING id`, v)
}

func (tx *Tx) DeleteScanJob(key int64) error { return tx.exec("DELETE FROM scan_jobs WHERE id=?", key) }

func (tx *Tx) SaveBatch(v *Batch) error {
	return tx.saveID(&v.ID, `INSERT INTO download_batches (id,namespace,batch_dir,manifest_files_json,task_ids_json,status,
    interrupted_reason,can_continue)
 VALUES (NULLIF(:id,0),:namespace,:batch_dir,:manifest_files_json,:task_ids_json,:status,
    :interrupted_reason,:can_continue)
 ON CONFLICT(id) DO UPDATE SET
    namespace=excluded.namespace,batch_dir=excluded.batch_dir,
    manifest_files_json=excluded.manifest_files_json,task_ids_json=excluded.task_ids_json,
    status=excluded.status,interrupted_reason=excluded.interrupted_reason,
    can_continue=excluded.can_continue,updated_at=unixepoch() RETURNING id`, v)
}

func (tx *Tx) DeleteBatch(key int64) error {
	return tx.exec("DELETE FROM download_batches WHERE id=?", key)
}

func (tx *Tx) SaveDownloaded(v *Downloaded) error {
	return tx.saveID(&v.ID, `INSERT INTO downloaded_index (id,account_id,peer_key,msg_id,tg_file_unique_id,file_size,
    file_sha256,final_path)
 VALUES (NULLIF(:id,0),:account_id,:peer_key,:msg_id,:tg_file_unique_id,:file_size,
    :file_sha256,:final_path)
 ON CONFLICT(account_id,peer_key,msg_id) DO UPDATE SET
    tg_file_unique_id=excluded.tg_file_unique_id,file_size=excluded.file_size,
    file_sha256=excluded.file_sha256,final_path=excluded.final_path,
    created_at=unixepoch() RETURNING id`, v)
}

func (tx *Tx) DeleteDownloaded(key int64) error {
	return tx.exec("DELETE FROM downloaded_index WHERE id=?", key)
}

// AdvanceWatermark 支持空频道首次初始化，旧轮询结果不得回退水位。
func (tx *Tx) AdvanceWatermark(sourceID, msgID int64) error {
	return changed(tx.db.Exec(`UPDATE sources SET watermark_initialized=1,last_seen_msg_id=max(last_seen_msg_id,?),
 last_polled_at=unixepoch(),updated_at=unixepoch() WHERE id=?`, msgID, sourceID))
}

func (tx *Tx) NextEpisode(sourceID, year int64) (int64, error) {
	return get[int64](tx.queries, `INSERT INTO source_season_counters(source_id,season_year,next_episode)
 VALUES(?,?,2) ON CONFLICT(source_id,season_year) DO UPDATE SET next_episode=next_episode+1
 RETURNING next_episode-1`, sourceID, year)
}

func (tx *Tx) DeleteCounter(sourceID, year int64) error {
	return tx.exec(`DELETE FROM source_season_counters WHERE source_id=? AND season_year=?
 AND NOT EXISTS(SELECT 1 FROM download_tasks WHERE source_id=? AND season_year=? AND episode_num>0)`, sourceID, year, sourceID, year)
}

func (tx *Tx) Audit(a AuditLog) error {
	a.ID = 0
	return tx.SaveAudit(&a)
}

func (tx *Tx) SaveAudit(a *AuditLog) error {
	detail := map[string]any{}
	if a.DetailJSON != "" {
		dec := json.NewDecoder(strings.NewReader(a.DetailJSON))
		dec.UseNumber()
		if !json.Valid([]byte(a.DetailJSON)) || dec.Decode(&detail) != nil {
			return errors.New("审计详情必须为 JSON 对象")
		}
	}
	b, err := json.Marshal(redact.RedactMap(detail))
	if err != nil {
		return err
	}
	safe := *a
	safe.Level = redact.RedactString(a.Level)
	safe.Category = redact.RedactString(a.Category)
	safe.Message = redact.RedactString(a.Message)
	safe.DetailJSON = string(b)
	return tx.saveID(&a.ID, `INSERT INTO audit_logs(id,level,category,source_id,task_id,message,detail_json)
 VALUES(NULLIF(:id,0),:level,:category,:source_id,:task_id,:message,:detail_json)
 ON CONFLICT(id) DO UPDATE SET level=excluded.level,category=excluded.category,
 source_id=excluded.source_id,task_id=excluded.task_id,message=excluded.message,detail_json=excluded.detail_json
 RETURNING id`, safe)
}

func (tx *Tx) DeleteAudit(id int64) error {
	return tx.exec("DELETE FROM audit_logs WHERE id=?", id)
}

func (tx *Tx) DeleteAuditBefore(unix int64) error {
	return tx.exec("DELETE FROM audit_logs WHERE created_at<?", unix)
}
