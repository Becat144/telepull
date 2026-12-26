package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// TaskExportFilter 描述任务导出的筛选条件。
type TaskExportFilter struct {
	Scope    string
	SourceID int64
	Query    string
	Limit    int
}

// TaskExportItem 是导出所需的轻量任务模型，避免暴露私密字段。
type TaskExportItem struct {
	ID              int64  `db:"id"`
	SourceRawPeerID int64  `db:"source_raw_peer_id"`
	SourceUsername  string `db:"source_username"`
	PeerKey         string `db:"peer_key"`
	MsgID           int64  `db:"msg_id"`
	FileName        string `db:"file_name"`
	FileSize        int64  `db:"file_size"`
	Status          string `db:"status"`
	CreatedAt       int64  `db:"created_at"`
}

// ListTasksForExport 返回导出所需的任务，不包含私密 JSON 字段。
func (s *Store) ListTasksForExport(ctx context.Context, filter TaskExportFilter) ([]TaskExportItem, error) {
	if filter.Limit <= 0 {
		filter.Limit = 5000
	}
	where := " WHERE 1=1"
	args := []any{}
	switch filter.Scope {
	case "active":
		where += " AND status IN ('downloading','moving','pending','paused','failed')"
	case "history":
		where += " AND status IN ('completed','cancelled')"
	default:
		where += " AND status IN ('downloading','moving','pending','paused','failed','completed','cancelled')"
	}
	if filter.SourceID > 0 {
		where += " AND source_id=?"
		args = append(args, filter.SourceID)
	}
	if filter.Query != "" {
		where += " AND (instr(lower(file_name),lower(?))>0 OR instr(lower(caption),lower(?))>0 OR instr(lower(peer_key),lower(?))>0)"
		args = append(args, filter.Query, filter.Query, filter.Query)
	}
	args = append(args, filter.Limit)
	return list[TaskExportItem](s.queries, `SELECT id,
 coalesce((SELECT raw_peer_id FROM sources WHERE id=download_tasks.source_id),0) AS source_raw_peer_id,
 coalesce((SELECT username FROM sources WHERE id=download_tasks.source_id),'') AS source_username,
 peer_key,msg_id,file_name,file_size,status,created_at FROM download_tasks`+where+` ORDER BY id LIMIT ?`, args...)
}

// AppSetting 读取普通设置；不存在时返回空串。
func (s *Store) AppSetting(key string) (string, error) {
	row, err := s.Setting(key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return row.Value, err
}

// AppSettingJSON 读取 JSON 设置；不存在时返回零值。
func (s *Store) AppSettingJSON(key string, v any) error {
	raw, err := s.AppSetting(key)
	if err != nil || raw == "" {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}

// StatsSummary 是统计聚合行。
type StatsSummary struct {
	SourceID              int64 `db:"source_id" json:"source_id"`
	BucketTS              int64 `db:"bucket_ts" json:"bucket_ts"`
	IngestedFiles         int64 `db:"ingested_files" json:"ingested_files"`
	IngestedBytes         int64 `db:"ingested_bytes" json:"ingested_bytes"`
	TransferDownloadBytes int64 `db:"transfer_download_bytes" json:"transfer_download_bytes"`
	TransferUploadBytes   int64 `db:"transfer_upload_bytes" json:"transfer_upload_bytes"`
	SuccessCount          int64 `db:"success_count" json:"success_count"`
	FailCount             int64 `db:"fail_count" json:"fail_count"`
}

// ListHourlyStats 按小时聚合统计事件。
func (s *Store) ListHourlyStats(ctx context.Context, from, to, sourceID int64) ([]StatsSummary, error) {
	where := " WHERE hour_ts>=? AND hour_ts<?"
	args := []any{from, to}
	if sourceID > 0 {
		where += " AND source_id=?"
		args = append(args, sourceID)
	}
	return list[StatsSummary](s.queries, `SELECT source_id,hour_ts AS bucket_ts,
 coalesce(sum(ingested_files),0) AS ingested_files,coalesce(sum(ingested_bytes),0) AS ingested_bytes,
 coalesce(sum(downloaded_bytes),0) AS transfer_download_bytes,coalesce(sum(uploaded_bytes),0) AS transfer_upload_bytes,
 coalesce(sum(success_count),0) AS success_count,coalesce(sum(fail_count),0) AS fail_count
 FROM stats_hourly`+where+" GROUP BY source_id,hour_ts ORDER BY hour_ts", args...)
}

// ListTransferStats 直接聚合传输事件，用于小时表缺数据时的兜底。
func (s *Store) ListTransferStats(ctx context.Context, from, to, sourceID int64) ([]StatsSummary, error) {
	where := " WHERE at>=? AND at<? AND kind IN ('download','upload')"
	args := []any{from, to}
	if sourceID > 0 {
		where += " AND source_id=?"
		args = append(args, sourceID)
	}
	return list[StatsSummary](s.queries, `SELECT source_id,0 AS bucket_ts,
 0 AS ingested_files,0 AS ingested_bytes,
 coalesce(sum(CASE WHEN kind='download' THEN bytes ELSE 0 END),0) AS transfer_download_bytes,
 coalesce(sum(CASE WHEN kind='upload' THEN bytes ELSE 0 END),0) AS transfer_upload_bytes,
 0 AS success_count,0 AS fail_count
 FROM transfer_events`+where+" GROUP BY source_id", args...)
}

// ListCompletedHistoryStats 从任务与历史索引补齐老数据的入库量。
func (s *Store) ListCompletedHistoryStats(ctx context.Context, from, to, sourceID int64) ([]StatsSummary, error) {
	where := " WHERE status='completed' AND ((completed_at IS NOT NULL AND completed_at>=? AND completed_at<?) OR (msg_date>=? AND msg_date<?))"
	args := []any{from, to, from, to}
	if sourceID > 0 {
		where += " AND source_id=?"
		args = append(args, sourceID)
	}
	return list[StatsSummary](s.queries, `SELECT source_id,
 coalesce(completed_at,msg_date,created_at) - (coalesce(completed_at,msg_date,created_at) % 3600) AS bucket_ts,
 count(*) AS ingested_files,coalesce(sum(coalesce(verified_size,file_size,0)),0) AS ingested_bytes,
 0 AS transfer_download_bytes,0 AS transfer_upload_bytes,
 count(*) AS success_count,0 AS fail_count
 FROM download_tasks`+where+` GROUP BY source_id,bucket_ts ORDER BY bucket_ts`, args...)
}

// ReportPeriod 返回按 UTC 自然日或周一至周日的上一完整周期。
func ReportPeriod(now time.Time, weekly bool, location *time.Location) (time.Time, time.Time) {
	if location == nil {
		location = time.UTC
	}
	local := now.In(location)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, location)
	end := today
	start := today.AddDate(0, 0, -1)
	if weekly {
		offset := int(today.Weekday()+6) % 7
		end = today.AddDate(0, 0, -offset)
		start = end.AddDate(0, 0, -7)
	}
	return start, end
}

// SaveReportDelivery 记录一次报告投递，频道不重复则只写一条。
func (tx *Tx) SaveReportDelivery(profileID, periodKind string, periodStart int64, channel string, sent bool, attempt int64, lastError string) error {
	state := "failed"
	if sent {
		state = "sent"
	}
	var exists bool
	if err := tx.db.Get(&exists, `SELECT EXISTS(SELECT 1 FROM report_deliveries WHERE profile_id=? AND period_kind=? AND period_start=? AND channel=?)`,
		profileID, periodKind, periodStart, channel); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := tx.db.Exec(`INSERT INTO report_deliveries(profile_id,period_kind,period_start,channel,state,attempt,last_error,created_at)
 VALUES(?,?,?,?,?,?,?,unixepoch())`, profileID, periodKind, periodStart, channel, state, attempt, lastError)
	return err
}

// ImportTaskRequest 是预览载荷中的单条导入项。
type ImportTaskRequest struct {
	Link     string `json:"link"`
	PeerKey  string `json:"peer_key"`
	MsgID    int64  `json:"msg_id"`
	Priority int64  `json:"priority"`
	Category string `json:"category"`
	SourceID int64  `json:"source_id"`
}

// NormalizeImportLink 去掉展示用空格并标准化 URL。
func NormalizeImportLink(raw string) string {
	return strings.TrimSpace(strings.Trim(raw, "\"'"))
}

// ListActiveTasksByPeerMsg 查询同一账号、对话与消息的活跃任务。
func (s *Store) ListActiveTasksByPeerMsg(account int64, peerKey string, msgID int64) ([]Task, error) {
	return list[Task](s.queries, `SELECT * FROM download_tasks
 WHERE account_id=? AND peer_key=? AND msg_id=?
   AND status IN ('pending','downloading','paused','moving')`, account, peerKey, msgID)
}
