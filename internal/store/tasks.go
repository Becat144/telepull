package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

var (
	ErrDuplicate = errors.New("消息或文件已下载或正在队列中")
	ErrStale     = errors.New("任务状态、代次或批次已变化")
)

type EnqueueRequest struct {
	Task                 Task
	RetryID              int64
	ForceRedownload      bool
	AllowCrossChannelDup bool
	// 仅在调用方重新核验产物完整性后设置。
	ReuseVerified bool
	VerifiedFence Fence
}

func (s *Store) EnqueueOrRetryTx(ctx context.Context, req EnqueueRequest) (int64, error) {
	var id int64
	err := s.Write(ctx, func(tx *Tx) error {
		var err error
		id, err = tx.EnqueueOrRetryTx(req)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// EnqueueOrRetryTx 允许与合集缓冲、水位和扫描游标一起提交。
// 重试一律以数据库记录为准，不能由调用方改写账号、消息或文件指纹。
func (tx *Tx) EnqueueOrRetryTx(req EnqueueRequest) (int64, error) {
	a := req.Task
	if req.RetryID != 0 {
		var err error
		a, err = tx.Task(req.RetryID)
		if err != nil {
			return 0, err
		}
		if a.Status != "failed" {
			return 0, ErrStale
		}
	} else {
		a.ID = 0
	}
	src, err := tx.Source(a.SourceID)
	if err != nil {
		return 0, err
	}
	if src.Deleted {
		return 0, errors.New("请先重新添加该订阅源")
	}
	if a.AccountID != src.AccountID || a.PeerKey != src.PeerKey {
		return 0, errors.New("消息与来源的账号或对话不一致")
	}
	var dup bool
	err = tx.db.Get(&dup, `SELECT
 (NOT ? AND EXISTS(SELECT 1 FROM downloaded_index WHERE account_id=? AND peer_key=? AND msg_id=?))
 OR EXISTS(SELECT 1 FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=? AND `+active+`)`,
		req.ForceRedownload, a.AccountID, a.PeerKey, a.MsgID, a.AccountID, a.PeerKey, a.MsgID)
	if err != nil {
		return 0, err
	}
	if dup {
		return 0, ErrDuplicate
	}
	if !req.AllowCrossChannelDup && a.TGFileUniqueID != "" {
		// 强制重下仅跳过自身的永久记录，其余同指纹记录仍然参与判定。
		err = tx.db.Get(&dup, `SELECT EXISTS(SELECT 1 FROM downloaded_index WHERE account_id=? AND tg_file_unique_id=?
 AND NOT (? AND peer_key=? AND msg_id=?))
 OR EXISTS(SELECT 1 FROM download_tasks WHERE account_id=? AND tg_file_unique_id=? AND `+active+`)`,
			a.AccountID, a.TGFileUniqueID, req.ForceRedownload, a.PeerKey, a.MsgID, a.AccountID, a.TGFileUniqueID)
		if err != nil {
			return 0, err
		}
		if dup {
			return 0, ErrDuplicate
		}
	}
	if !req.ForceRedownload && req.RetryID == 0 && a.TGFileUniqueID != "" {
		if err := tx.checkOtherProfiles(a.TGFileUniqueID); err != nil {
			return 0, err
		}
	}
	if req.RetryID == 0 {
		if a.MatchedTagsJSON == "" {
			a.MatchedTagsJSON = "[]"
		}
		if a.NFOGenresJSON == "" {
			a.NFOGenresJSON = "[]"
		}
		if a.ExtraTagsJSON == "" {
			a.ExtraTagsJSON = "[]"
		}
		if a.ManualRank == 0 {
			if err := tx.db.Get(&a.ManualRank, "SELECT COALESCE(max(manual_rank),0)+1024 FROM download_tasks"); err != nil {
				return 0, err
			}
		}
		err = tx.saveID(&a.ID, `INSERT INTO download_tasks(account_id,source_id,scan_job_id,peer_key,msg_id,grouped_id,
 part_index,part_total,tg_file_unique_id,file_name,file_size,duration_sec,width,height,mime_type,
 caption,msg_date,tdl_msg_json,season_year,episode_num,priority,redownload_strategy,replaces_task_id,
 matched_rule_name,matched_tags_json,resolved_target_dir,resolved_media_mode,resolved_category,
 resolved_template,nfo_genres_json,extra_tags_json,status,manual_rank,intake_id,codec_hint,pool_id)
 VALUES(:account_id,:source_id,:scan_job_id,:peer_key,:msg_id,:grouped_id,:part_index,:part_total,
 :tg_file_unique_id,:file_name,:file_size,:duration_sec,:width,:height,:mime_type,:caption,:msg_date,
 :tdl_msg_json,:season_year,:episode_num,:priority,:redownload_strategy,:replaces_task_id,
 :matched_rule_name,:matched_tags_json,:resolved_target_dir,:resolved_media_mode,:resolved_category,
 :resolved_template,:nfo_genres_json,:extra_tags_json,'pending',:manual_rank,:intake_id,:codec_hint,:pool_id) RETURNING id`, a)
	} else {
		update := `status='pending',batch_id=NULL,download_verified_at=NULL,verified_size=0,verified_sha256='',
 downloaded_bytes=0,publish_state='',intended_final_path='',staging_path='',final_path='',nfo_generated=0,poster_generated=0`
		if req.ReuseVerified && a.DownloadVerifiedAt != nil {
			if req.VerifiedFence != a.Fence() {
				return 0, ErrStale
			}
			update = "status='moving',attempt_id=attempt_id+1"
		}
		err = tx.exec("UPDATE download_tasks SET "+update+",retry_count=retry_count+1,error_code='',error_msg='',pause_reason='none' WHERE id=?", a.ID)
	}
	return a.ID, err
}

// Fence 固定事件产生时的任务、代次和批次，未组批时 BatchID 为 0。
type Fence struct{ ID, AttemptID, BatchID int64 }

func (a Task) Fence() Fence {
	f := Fence{ID: a.ID, AttemptID: a.AttemptID}
	if a.BatchID != nil {
		f.BatchID = *a.BatchID
	}
	return f
}

func (tx *Tx) StartTask(id, batchID int64) (Fence, error) {
	var attempt int64
	err := tx.db.Get(&attempt, `UPDATE download_tasks SET status='downloading',batch_id=?,attempt_id=attempt_id+1,downloaded_bytes=0
 WHERE id=? AND status='pending' AND EXISTS(SELECT 1 FROM download_batches WHERE id=? AND status='running') RETURNING attempt_id`, batchID, id, batchID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrStale
	}
	return Fence{id, attempt, batchID}, err
}

func (tx *Tx) update(f Fence, set, condition string, args ...any) error {
	args = append(args, f.ID, f.AttemptID, f.BatchID)
	err := changed(tx.db.Exec("UPDATE download_tasks SET "+set+" WHERE ("+condition+") AND id=? AND attempt_id=? AND batch_id IS NULLIF(?,0)", args...))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	return err
}

func (tx *Tx) Progress(f Fence, n int64) error {
	return tx.update(f, "downloaded_bytes=max(downloaded_bytes,?)", "status='downloading'", n)
}

func (tx *Tx) Requeue(f Fence) error {
	return tx.update(f, "status='pending',batch_id=NULL,downloaded_bytes=0,retry_count=retry_count+1", "status='downloading'")
}

func (tx *Tx) StallRequeue(f Fence, maxStallRetries int64) (bool, error) {
	a, err := tx.Task(f.ID)
	if err != nil {
		return false, err
	}
	if a.Fence() != f || a.Status != "downloading" {
		return false, ErrStale
	}
	if a.StallRetryCount >= maxStallRetries {
		return false, nil
	}
	return true, tx.update(f, "status='pending',batch_id=NULL,downloaded_bytes=0,stall_retry_count=stall_retry_count+1,priority=max(priority,1)", "status='downloading'")
}

func (tx *Tx) Pause(f Fence, reason string) error {
	switch reason {
	case "user", "disk_low", "storage_unavailable", "account_mismatch", "auth_expired", "codec_review", "network_error":
		return tx.update(f, "status='paused',pause_reason=?", "status IN ('pending','downloading','moving')", reason)
	default:
		return errors.New("无效暂停原因")
	}
}

const resumeFields = `status=CASE WHEN download_verified_at IS NULL THEN 'pending' ELSE 'moving' END,
 pause_reason='none',batch_id=CASE WHEN download_verified_at IS NULL THEN NULL ELSE batch_id END,
 attempt_id=attempt_id+(download_verified_at IS NOT NULL)`

func (tx *Tx) ResumeTask(f Fence, reason string) error {
	return tx.update(f, resumeFields, "status='paused' AND pause_reason=?", reason)
}

// Resume 按系统原因批量恢复，手动暂停项只能单独恢复。
func (tx *Tx) Resume(reason string) error {
	if reason == "user" {
		return errors.New("请明确指定手动暂停的任务")
	}
	return tx.exec("UPDATE download_tasks SET "+resumeFields+" WHERE status='paused' AND pause_reason=?", reason)
}

func (tx *Tx) Cancel(f Fence) error {
	return tx.update(f, "status='cancelled',pause_reason='none'", "status IN ('pending','paused','downloading')")
}

func (tx *Tx) Fail(f Fence, code, msg string) error {
	return tx.update(f, "status='failed',error_code=?,error_msg=?", "status IN ('downloading','moving')", code, redact.RedactString(msg))
}

// ResetForRedownload 丢弃已暂停或下载中的旧状态，递增代次并重排到队首重新下载。
func (tx *Tx) ResetForRedownload(f Fence) error {
	return tx.update(f, `status='pending',pause_reason='none',batch_id=NULL,attempt_id=attempt_id+1,
 downloaded_bytes=0,retry_count=0,error_code='',error_msg='',
 download_verified_at=NULL,verified_size=0,verified_sha256='',
 publish_state='',intended_final_path='',staging_path='',final_path='',
 nfo_generated=0,poster_generated=0,priority=max(priority,1)`,
		"status IN ('downloading','paused')")
}

// RequeueRedownload 将失败或已取消的任务重置为全新下载并清零重试次数，仍受活跃任务去重保护。
func (tx *Tx) RequeueRedownload(id int64) (int64, error) {
	a, err := tx.Task(id)
	if err != nil {
		return 0, err
	}
	if a.Status != "failed" && a.Status != "cancelled" {
		return 0, ErrStale
	}
	src, err := tx.Source(a.SourceID)
	if err != nil {
		return 0, err
	}
	if src.Deleted {
		return 0, errors.New("请先重新添加该订阅源")
	}
	if a.AccountID != src.AccountID || a.PeerKey != src.PeerKey {
		return 0, errors.New("消息与来源的账号或对话不一致")
	}
	var dup bool
	err = tx.db.Get(&dup, `SELECT EXISTS(SELECT 1 FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=? AND `+active+`)`,
		a.AccountID, a.PeerKey, a.MsgID)
	if err != nil {
		return 0, err
	}
	if dup {
		return 0, ErrDuplicate
	}
	if a.TGFileUniqueID != "" {
		err = tx.db.Get(&dup, `SELECT EXISTS(SELECT 1 FROM downloaded_index WHERE account_id=? AND tg_file_unique_id=?
 AND NOT (peer_key=? AND msg_id=?))
 OR EXISTS(SELECT 1 FROM download_tasks WHERE account_id=? AND tg_file_unique_id=? AND `+active+`)`,
			a.AccountID, a.TGFileUniqueID, a.PeerKey, a.MsgID, a.AccountID, a.TGFileUniqueID)
		if err != nil {
			return 0, err
		}
		if dup {
			return 0, ErrDuplicate
		}
	}
	err = changed(tx.db.Exec(`UPDATE download_tasks SET
 status='pending',pause_reason='none',batch_id=NULL,attempt_id=attempt_id+1,
 downloaded_bytes=0,retry_count=0,error_code='',error_msg='',
 download_verified_at=NULL,verified_size=0,verified_sha256='',
 publish_state='',intended_final_path='',staging_path='',final_path='',
 nfo_generated=0,poster_generated=0,priority=max(priority,1)
 WHERE id=? AND status IN ('failed','cancelled')`, a.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrStale
	}
	return a.ID, err
}

func (tx *Tx) Verify(f Fence, size int64, sha string) error {
	if _, err := hex.DecodeString(sha); err != nil || len(sha) != 64 || size <= 0 {
		return errors.New("文件校验值无效")
	}
	return tx.update(f, `status='moving',download_verified_at=unixepoch(),verified_size=?,verified_sha256=?,
 downloaded_bytes=?,publish_state='verified'`, "status='downloading' AND file_size=?", size, sha, size, size)
}

// AssignEpisode 可在同一事务内先领号、渲染路径再 SetIntent，冲突重试复用原号。
func (tx *Tx) AssignEpisode(f Fence, year int64) (int64, error) {
	a, err := tx.Task(f.ID)
	if err != nil {
		return 0, err
	}
	if a.Fence() != f || a.Status != "moving" {
		return 0, ErrStale
	}
	if a.EpisodeNum != 0 {
		return a.EpisodeNum, nil
	}
	n, err := tx.NextEpisode(a.SourceID, year)
	if err != nil {
		return 0, err
	}
	return n, tx.update(f, "season_year=?,episode_num=?", "status='moving'", year, n)
}

func (tx *Tx) SetIntent(f Fence, target, stage string, year int64) error {
	if year != 0 {
		if _, err := tx.AssignEpisode(f, year); err != nil {
			return err
		}
	}
	return tx.update(f, "intended_final_path=?,staging_path=?,publish_state='intent_persisted'",
		"status='moving' AND publish_state IN ('verified','intent_persisted')", target, stage)
}

func (tx *Tx) Published(f Fence, path string) error {
	if path == "" {
		return errors.New("归档路径为空")
	}
	return tx.update(f, "final_path=?,publish_state='published'", "status='moving' AND publish_state='intent_persisted' AND intended_final_path=?", path, path)
}

func (tx *Tx) SetAssets(f Fence, nfo, poster bool) error {
	return tx.SetAssetsWithWarning(f, nfo, poster, "")
}

func (tx *Tx) SetAssetsWithWarning(f Fence, nfo, poster bool, warning string) error {
	return tx.update(f, `nfo_generated=?,poster_generated=?,asset_warning=?,publish_state=CASE WHEN status='completed' THEN 'committed' ELSE 'assets_done' END`,
		"status='completed' OR (status='moving' AND publish_state IN ('published','assets_done'))", nfo, poster, redact.RedactString(warning))
}

func (tx *Tx) SetTasksMediaRefreshState(ids []int64, state, errMsg string, refreshedAt *int64) error {
	cleanErr := redact.RedactString(errMsg)
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if refreshedAt != nil {
			if err := tx.exec("UPDATE download_tasks SET media_refresh_state=?,media_refresh_error=?,media_refreshed_at=? WHERE id=?", state, cleanErr, *refreshedAt, id); err != nil {
				return err
			}
		} else {
			if err := tx.exec("UPDATE download_tasks SET media_refresh_state=?,media_refresh_error=? WHERE id=?", state, cleanErr, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) EnqueueMediaRefreshJob(ctx context.Context, taskID int64, itemJSON string, targetURL string, dueAt int64) (int64, error) {
	var jobID int64
	err := s.Write(ctx, func(tx *Tx) error {
		var existing MediaRefreshJob
		err := tx.db.Get(&existing, "SELECT * FROM media_refresh_jobs WHERE status='pending' AND attempts=0 AND target_url=? ORDER BY id DESC LIMIT 1", targetURL)
		if err == nil && existing.NextRetryAt >= dueAt-60 {
			var ids []int64
			_ = json.Unmarshal([]byte(existing.TaskIDsJSON), &ids)
			if !slices.Contains(ids, taskID) {
				ids = append(ids, taskID)
			}
			var items []json.RawMessage
			_ = json.Unmarshal([]byte(existing.ItemsJSON), &items)
			if strings.TrimSpace(itemJSON) != "" {
				items = append(items, json.RawMessage(itemJSON))
			}
			idsBytes, _ := json.Marshal(ids)
			itemsBytes, _ := json.Marshal(items)
			nextDue := min(existing.NextRetryAt, dueAt)
			if err := tx.exec("UPDATE media_refresh_jobs SET task_ids_json=?,items_json=?,next_retry_at=?,updated_at=unixepoch() WHERE id=?", string(idsBytes), string(itemsBytes), nextDue, existing.ID); err != nil {
				return err
			}
			jobID = existing.ID
		} else {
			idsBytes, _ := json.Marshal([]int64{taskID})
			itemsJSON := "[]"
			if strings.TrimSpace(itemJSON) != "" {
				itemsJSON = "[" + itemJSON + "]"
			}
			if err := tx.db.Get(&jobID, "INSERT INTO media_refresh_jobs(task_ids_json,items_json,target_url,status,attempts,next_retry_at) VALUES(?,?,?,'pending',0,?) RETURNING id", string(idsBytes), itemsJSON, targetURL, dueAt); err != nil {
				return err
			}
		}
		return tx.SetTasksMediaRefreshState([]int64{taskID}, "pending", "", nil)
	})
	return jobID, err
}

func (s *Store) DueMediaRefreshJobs(now int64, limit int) ([]MediaRefreshJob, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []MediaRefreshJob
	return rows, s.reader.Select(&rows, "SELECT * FROM media_refresh_jobs WHERE status='pending' AND next_retry_at<=? ORDER BY next_retry_at ASC, id ASC LIMIT ?", now, limit)
}

func (s *Store) CompleteMediaRefreshJob(ctx context.Context, jobID int64, taskIDs []int64, now int64) error {
	return s.Write(ctx, func(tx *Tx) error {
		if err := tx.exec("UPDATE media_refresh_jobs SET status='sent',last_error='',updated_at=unixepoch() WHERE id=?", jobID); err != nil {
			return err
		}
		return tx.SetTasksMediaRefreshState(taskIDs, "sent", "", &now)
	})
}

func (s *Store) FailMediaRefreshJob(ctx context.Context, jobID int64, taskIDs []int64, attempts int, nextRetryAt int64, errMsg string, permanent bool) error {
	cleanErr := redact.RedactString(errMsg)
	return s.Write(ctx, func(tx *Tx) error {
		jobStatus := "pending"
		taskState := "pending"
		if permanent {
			jobStatus = "failed"
			taskState = "failed"
		}
		if err := tx.exec("UPDATE media_refresh_jobs SET status=?,attempts=?,next_retry_at=?,last_error=?,updated_at=unixepoch() WHERE id=?", jobStatus, attempts, nextRetryAt, cleanErr, jobID); err != nil {
			return err
		}
		return tx.SetTasksMediaRefreshState(taskIDs, taskState, cleanErr, nil)
	})
}

func (tx *Tx) Complete(f Fence) error {
	if err := tx.update(f, "status='completed',completed_at=unixepoch(),publish_state='committed'",
		"status='moving' AND publish_state IN ('published','assets_done') AND download_verified_at IS NOT NULL"); err != nil {
		return err
	}
	a, err := tx.Task(f.ID)
	if err != nil {
		return err
	}
	if a.RedownloadStrategy == "overwrite" && a.ReplacesTaskID != nil {
		if err := tx.exec("UPDATE download_tasks SET superseded_by_task_id=? WHERE id=? AND status='completed' AND superseded_by_task_id IS NULL", a.ID, *a.ReplacesTaskID); err != nil {
			return err
		}
	}
	if a.FinalPath != "" {
		if err := tx.exec("UPDATE download_tasks SET superseded_by_task_id=? WHERE id!=? AND status='completed' AND final_path=? AND superseded_by_task_id IS NULL", a.ID, a.ID, a.FinalPath); err != nil {
			return err
		}
	}
	return tx.SaveDownloaded(&Downloaded{AccountID: a.AccountID, PeerKey: a.PeerKey, MsgID: a.MsgID, TGFileUniqueID: a.TGFileUniqueID,
		FileSize: a.VerifiedSize, FileSHA256: a.VerifiedSHA256, FinalPath: a.FinalPath})
}

func (s *Store) ActiveOwnerForPath(finalPath string, excludeTaskID int64) (int64, error) {
	trimmed := strings.TrimSpace(finalPath)
	if trimmed == "" {
		return 0, nil
	}
	clean := filepath.Clean(trimmed)
	var ownerID int64
	err := s.reader.Get(&ownerID, `SELECT id FROM download_tasks
 WHERE status='completed'
   AND superseded_by_task_id IS NULL
   AND id!=?
   AND (final_path=? OR final_path=?)
 ORDER BY id DESC LIMIT 1`, excludeTaskID, finalPath, clean)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return ownerID, err
}

func (tx *Tx) DeleteTask(id int64) error {
	return changed(tx.db.Exec("DELETE FROM download_tasks WHERE id=? AND status IN ('cancelled','failed','completed')", id))
}

func (tx *Tx) DeleteDownloadedByMsg(accountID int64, peerKey string, msgID int64) error {
	return tx.exec("DELETE FROM downloaded_index WHERE account_id=? AND peer_key=? AND msg_id=?", accountID, peerKey, msgID)
}

func (s *Store) CompletedTasks() ([]Task, error) {
	var rows []Task
	return rows, s.reader.Select(&rows, "SELECT * FROM download_tasks WHERE status='completed' AND superseded_by_task_id IS NULL ORDER BY id")
}

func (s *Store) CompletedTasksBySource(sourceID int64) ([]Task, error) {
	var rows []Task
	if sourceID <= 0 {
		return s.CompletedTasks()
	}
	return rows, s.reader.Select(&rows, "SELECT * FROM download_tasks WHERE status='completed' AND superseded_by_task_id IS NULL AND source_id=? ORDER BY id", sourceID)
}

// ArchivedRoutingUpdate 描述离线整理后需要同步写入任务记录的路由与规则元数据。
type ArchivedRoutingUpdate struct {
	ResolvedTargetDir string
	ResolvedMediaMode string
	ResolvedCategory  string
	ResolvedTemplate  string
	MatchedRuleName   string
	NFOGenresJSON     string
	MatchedTagsJSON   string
	ExtraTagsJSON     string
}

// UpdateArchivedPath 在离线重命名整理后同步更新任务记录与去重索引中的归档路径。
func (tx *Tx) UpdateArchivedPath(id int64, oldPath, newPath string) error {
	return tx.UpdateArchivedRouting(id, oldPath, newPath, nil)
}

// UpdateArchivedRouting 在离线重命名或原位刷新后同步更新归档路径、去重索引及命中的路由规则元数据。
func (tx *Tx) UpdateArchivedRouting(id int64, oldPath, newPath string, meta *ArchivedRoutingUpdate) error {
	if newPath == "" {
		return errors.New("归档路径为空")
	}
	a, err := tx.Task(id)
	if err != nil {
		return err
	}
	if a.Status != "completed" || a.FinalPath != oldPath {
		return ErrStale
	}
	if meta != nil {
		if err := changed(tx.db.Exec(
			`UPDATE download_tasks SET
				final_path=?,intended_final_path=?,
				resolved_target_dir=?,resolved_media_mode=?,resolved_category=?,resolved_template=?,
				matched_rule_name=?,nfo_genres_json=?,matched_tags_json=?,extra_tags_json=?
			 WHERE id=? AND status='completed' AND final_path=?`,
			newPath, newPath,
			meta.ResolvedTargetDir, meta.ResolvedMediaMode, meta.ResolvedCategory, meta.ResolvedTemplate,
			meta.MatchedRuleName, meta.NFOGenresJSON, meta.MatchedTagsJSON, meta.ExtraTagsJSON,
			id, oldPath,
		)); err != nil {
			return err
		}
	} else if newPath != oldPath {
		if err := changed(tx.db.Exec("UPDATE download_tasks SET final_path=?,intended_final_path=? WHERE id=? AND status='completed' AND final_path=?", newPath, newPath, id, oldPath)); err != nil {
			return err
		}
	}
	if newPath != oldPath {
		return tx.exec("UPDATE downloaded_index SET final_path=? WHERE account_id=? AND peer_key=? AND msg_id=?", newPath, a.AccountID, a.PeerKey, a.MsgID)
	}
	return nil
}
