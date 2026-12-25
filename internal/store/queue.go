package store

import (
	"database/sql"
	"errors"
)

func (r queries) SourceByPeer(account int64, peer string) (Source, error) {
	return get[Source](r, "SELECT * FROM sources WHERE account_id=? AND peer_key=?", account, peer)
}

func (r queries) Archiving(sourceID int64) (bool, error) {
	return get[bool](r, `SELECT EXISTS(SELECT 1 FROM download_tasks WHERE source_id=? AND
	(status IN ('downloading','moving') OR (status='paused' AND download_verified_at IS NOT NULL)))`, sourceID)
}

// RemoveSource 保留历史记录、分集计数和永久索引，重新订阅时恢复同一来源。
func (tx *Tx) RemoveSource(id int64) error {
	busy, err := get[bool](tx.queries, `SELECT EXISTS(SELECT 1 FROM download_tasks WHERE source_id=? AND `+active+`)
 OR EXISTS(SELECT 1 FROM scan_jobs WHERE source_id=? AND status IN ('running','paused','backpressure'))`, id, id)
	if err != nil {
		return err
	}
	if busy {
		return errors.New("请先取消或完成该来源的扫描和下载任务")
	}
	if err = changed(tx.db.Exec(`UPDATE sources SET deleted=1,enabled=0,auto_watch=0,watermark_initialized=0,
 last_polled_at=NULL,last_seen_msg_id=0,updated_at=unixepoch() WHERE id=? AND deleted=0`, id)); err != nil {
		return err
	}
	return tx.exec("DELETE FROM pending_media_groups WHERE source_id=?", id)
}

func (r queries) AllScans() ([]ScanJob, error) {
	return list[ScanJob](r, "SELECT * FROM scan_jobs ORDER BY id DESC")
}

func (r queries) TaskPage(status string, sourceID int64, limit, offset int) ([]Task, int, error) {
	return r.TaskPageFiltered("", status, sourceID, "", limit, offset)
}

const DriveBindingPrefix = "drive_binding:"

func (r queries) TaskPageFiltered(scope, status string, sourceID int64, search string, limit, offset int) ([]Task, int, error) {
	where := " WHERE 1=1"
	var args []any
	if status != "" {
		where += " AND status=?"
		args = append(args, status)
	} else if scope == "active" {
		where += " AND status IN ('downloading','moving','pending','paused','failed')"
	} else if scope == "history" {
		where += " AND status IN ('completed','cancelled')"
	}
	if sourceID > 0 {
		where += " AND source_id=?"
		args = append(args, sourceID)
	}
	if search != "" {
		where += ` AND (instr(lower(file_name),lower(?))>0 OR instr(lower(caption),lower(?))>0 OR instr(lower(final_path),lower(?))>0 OR instr(lower(matched_rule_name),lower(?))>0 OR instr(lower(matched_tags_json),lower(?))>0 OR instr(lower(peer_key),lower(?))>0 OR CAST(msg_id AS TEXT)=?)`
		args = append(args, search, search, search, search, search, search, search)
	}
	total, err := get[int](r, "SELECT count(*) FROM download_tasks"+where, args...)
	if err != nil {
		return nil, 0, err
	}
	order := " ORDER BY priority DESC,id DESC"
	if scope == "active" && status == "" {
		order = ` ORDER BY CASE status WHEN 'downloading' THEN 0 WHEN 'moving' THEN 1 WHEN 'pending' THEN 2 WHEN 'paused' THEN 3 ELSE 4 END ASC, priority DESC, id DESC`
	} else if scope == "history" {
		order = " ORDER BY coalesce(completed_at,created_at) DESC, id DESC"
	}
	const columns = `SELECT download_tasks.*,
		coalesce((SELECT target_dir FROM sources WHERE id=download_tasks.source_id),'') AS source_target_dir,
		(SELECT value FROM app_settings WHERE key='` + DriveBindingPrefix + `'||download_tasks.id) AS bound_drive_id
		FROM download_tasks`
	items, err := list[Task](r, columns+where+order+" LIMIT ? OFFSET ?", append(args, limit, offset)...)
	return items, total, err
}

func (r queries) ActiveSiblings(taskID int64) ([]Task, error) {
	a, err := r.Task(taskID)
	if err != nil || a.BatchID == nil || *a.BatchID <= 0 {
		return nil, err
	}
	return list[Task](r, "SELECT * FROM download_tasks WHERE batch_id=? AND id<>? AND status='downloading' ORDER BY id", *a.BatchID, taskID)
}

func (r queries) TaskIDsByStatus(status string, sourceID int64) ([]int64, error) {
	where := " WHERE status=?"
	args := []any{status}
	if sourceID > 0 {
		where += " AND source_id=?"
		args = append(args, sourceID)
	}
	return list[int64](r, "SELECT id FROM download_tasks"+where+" ORDER BY id ASC", args...)
}

func (tx *Tx) SetPriority(id int64, priority *int64) error {
	return changed(tx.db.Exec(`UPDATE download_tasks SET priority=coalesce(?,(SELECT coalesce(max(priority),0)+1 FROM download_tasks WHERE status='pending'))
 WHERE id=? AND status='pending'`, priority, id))
}

// ClearCompleted 只清理任务记录，不触及永久索引、文件或进行中的任务。
func (tx *Tx) ClearCompleted(ids []int64) (int64, error) {
	if len(ids) == 0 {
		res, err := tx.db.Exec("DELETE FROM download_tasks WHERE status='completed'")
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	var n int64
	for _, id := range ids {
		err := changed(tx.db.Exec("DELETE FROM download_tasks WHERE id=? AND status='completed'", id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// IndexItem 在去重索引记录上附带最近一次已完成任务的命中规则与标签元数据。
type IndexItem struct {
	Downloaded
	MatchedRuleName  string `db:"matched_rule_name" json:"matched_rule_name,omitempty"`
	ResolvedCategory string `db:"resolved_category" json:"resolved_category,omitempty"`
	MatchedTagsJSON  string `db:"matched_tags_json" json:"matched_tags_json,omitempty"`
}

func (r queries) IndexPage(search string, limit, offset int) ([]IndexItem, int, error) {
	const where = ` WHERE instr(lower(final_path),lower(?1))>0 OR instr(lower(peer_key),lower(?1))>0 OR CAST(msg_id AS TEXT)=?1 OR file_sha256=?1`
	total, err := get[int](r, "SELECT count(*) FROM downloaded_index"+where, search)
	if err != nil {
		return nil, 0, err
	}
	items, err := list[IndexItem](r, `SELECT d.*,
		COALESCE((SELECT t.matched_rule_name FROM download_tasks t WHERE t.account_id=d.account_id AND t.peer_key=d.peer_key AND t.msg_id=d.msg_id AND t.status='completed' AND t.final_path=d.final_path ORDER BY t.id DESC LIMIT 1), '') AS matched_rule_name,
		COALESCE((SELECT t.resolved_category FROM download_tasks t WHERE t.account_id=d.account_id AND t.peer_key=d.peer_key AND t.msg_id=d.msg_id AND t.status='completed' AND t.final_path=d.final_path ORDER BY t.id DESC LIMIT 1), '') AS resolved_category,
		COALESCE((SELECT t.matched_tags_json FROM download_tasks t WHERE t.account_id=d.account_id AND t.peer_key=d.peer_key AND t.msg_id=d.msg_id AND t.status='completed' AND t.final_path=d.final_path ORDER BY t.id DESC LIMIT 1), '') AS matched_tags_json
	FROM downloaded_index d`+where+` ORDER BY d.id DESC LIMIT ?2 OFFSET ?3`, search, limit, offset)
	return items, total, err
}

func (r queries) IndexAfter(id int64, limit int) ([]Downloaded, error) {
	return list[Downloaded](r, "SELECT * FROM downloaded_index WHERE id>? ORDER BY id LIMIT ?", id, limit)
}

func (r queries) ArchivedTask(d Downloaded) (Task, error) {
	return get[Task](r, `SELECT * FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=? AND status='completed' AND final_path=? ORDER BY id DESC LIMIT 1`, d.AccountID, d.PeerKey, d.MsgID, d.FinalPath)
}
