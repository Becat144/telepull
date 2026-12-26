package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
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
	return r.TaskPageGrouped(scope, status, sourceID, search, "", "", limit, offset)
}

// TaskPageGrouped 在列表筛选之上支持任务分组过滤；待下载段与领取查询共用同一排序。
func (r queries) TaskPageGrouped(scope, status string, sourceID int64, search, groupBy, groupKey string, limit, offset int) ([]Task, int, error) {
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
	if groupBy != "" {
		expr, err := taskGroupExpr(groupBy)
		if err != nil {
			return nil, 0, err
		}
		where += " AND " + expr + "=?"
		args = append(args, groupKey)
	}
	total, err := get[int](r, "SELECT count(*) FROM download_tasks"+where, args...)
	if err != nil {
		return nil, 0, err
	}
	order := " ORDER BY priority DESC,id DESC"
	if status == "pending" {
		order = " ORDER BY " + r.pendingOrderSQL()
	} else if scope == "active" && status == "" {
		order = ` ORDER BY CASE status WHEN 'downloading' THEN 0 WHEN 'moving' THEN 1 WHEN 'pending' THEN 2 WHEN 'paused' THEN 3 ELSE 4 END ASC, priority DESC` + r.pendingOnlyOrderTerms() + `, created_at ASC, id ASC`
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

// QueueOrderConfig 是智能排序配置；revision 供拖拽排序做乐观并发校验。
type QueueOrderConfig struct {
	Mode            string `json:"mode"`
	Revision        int64  `json:"revision"`
	StarvationGuard bool   `json:"starvation_guard"`
}

const queueOrderKey = "queue_order"

var ErrQueueConflict = errors.New("队列版本或任务状态已变化，请刷新后重试")

func validQueueOrderMode(mode string) bool {
	switch mode {
	case "fifo", "small_first", "large_first", "msg_newest", "msg_oldest", "manual":
		return true
	}
	return false
}

func (r queries) QueueOrder() (QueueOrderConfig, error) {
	row, err := r.Setting(queueOrderKey)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueOrderConfig{Mode: "fifo", Revision: 1, StarvationGuard: true}, nil
	}
	if err != nil {
		return QueueOrderConfig{}, err
	}
	var stored QueueOrderConfig
	if json.Unmarshal([]byte(row.Value), &stored) != nil || !validQueueOrderMode(stored.Mode) {
		return QueueOrderConfig{Mode: "fifo", Revision: 1, StarvationGuard: true}, nil
	}
	if stored.Revision < 1 {
		stored.Revision = 1
	}
	return stored, nil
}

func (tx *Tx) SaveQueueOrder(mode string, guard bool) (QueueOrderConfig, error) {
	if !validQueueOrderMode(mode) {
		return QueueOrderConfig{}, errors.New("排序模式无效")
	}
	cfg, err := tx.QueueOrder()
	if err != nil {
		return cfg, err
	}
	cfg.Mode, cfg.StarvationGuard, cfg.Revision = mode, guard, cfg.Revision+1
	data, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	return cfg, tx.SaveSetting(Setting{Key: queueOrderKey, Value: string(data)})
}

type orderTerm struct{ expr, dir string }

// pendingOrderTerms 是白名单排序片段，缺失大小或日期的任务一律排在末尾。
func pendingOrderTerms(mode string) []orderTerm {
	switch mode {
	case "small_first":
		return []orderTerm{{"(file_size<=0)", "ASC"}, {"file_size", "ASC"}}
	case "large_first":
		return []orderTerm{{"(file_size<=0)", "ASC"}, {"file_size", "DESC"}}
	case "msg_newest":
		return []orderTerm{{"(msg_date<=0)", "ASC"}, {"msg_date", "DESC"}}
	case "msg_oldest":
		return []orderTerm{{"(msg_date<=0)", "ASC"}, {"msg_date", "ASC"}}
	case "manual":
		return []orderTerm{{"manual_rank", "ASC"}}
	default:
		return []orderTerm{{"created_at", "ASC"}}
	}
}

func renderOrderTerms(terms []orderTerm, pendingOnly bool) string {
	var b strings.Builder
	for _, t := range terms {
		expr := t.expr
		if pendingOnly {
			expr = "CASE WHEN status='pending' THEN " + expr + " END"
		}
		b.WriteString(", " + expr + " " + t.dir)
	}
	return b.String()
}

// pendingOrderSQL 是待领取查询与列表待下载段共用的统一排序。
func (r queries) pendingOrderSQL() string {
	cfg, err := r.QueueOrder()
	if err != nil {
		cfg.Mode = "fifo"
	}
	return "priority DESC" + renderOrderTerms(pendingOrderTerms(cfg.Mode), false) + ", created_at ASC, id ASC"
}

func (r queries) pendingOnlyOrderTerms() string {
	cfg, err := r.QueueOrder()
	if err != nil {
		cfg.Mode = "fifo"
	}
	return renderOrderTerms(pendingOrderTerms(cfg.Mode), true)
}

// PendingTasks 按当前智能排序返回待领取任务；limit<0 表示不限制。
func (r queries) PendingTasks(limit int) ([]Task, error) {
	return list[Task](r, "SELECT * FROM download_tasks WHERE status='pending' ORDER BY "+r.pendingOrderSQL()+" LIMIT ?", limit)
}

// OldestPendingTask 供防饿死策略挑选等待最久的可执行任务。
func (r queries) OldestPendingTask() (Task, error) {
	return get[Task](r, "SELECT * FROM download_tasks WHERE status='pending' ORDER BY created_at ASC, id ASC LIMIT 1")
}

// ReorderTask 在同一置顶层内移动待下载任务，取相邻中点；无间隙时重排该层。
func (tx *Tx) ReorderTask(taskID, beforeID, afterID, revision int64) (int64, int64, error) {
	cfg, err := tx.QueueOrder()
	if err != nil {
		return 0, 0, err
	}
	if revision > 0 && revision != cfg.Revision {
		return 0, 0, ErrQueueConflict
	}
	a, err := tx.Task(taskID)
	if err != nil {
		return 0, 0, err
	}
	if a.Status != "pending" {
		return 0, 0, ErrQueueConflict
	}
	load := func(id int64) (Task, bool, error) {
		if id == 0 {
			return Task{}, false, nil
		}
		if id == taskID {
			return Task{}, false, ErrQueueConflict
		}
		n, err := tx.Task(id)
		if err != nil {
			return Task{}, false, err
		}
		if n.Status != "pending" || n.Priority != a.Priority {
			return Task{}, false, ErrQueueConflict
		}
		return n, true, nil
	}
	before, hasBefore, err := load(beforeID)
	if err != nil {
		return 0, 0, err
	}
	after, hasAfter, err := load(afterID)
	if err != nil {
		return 0, 0, err
	}
	tier, err := list[Task](tx.queries, "SELECT * FROM download_tasks WHERE status='pending' AND priority=? ORDER BY manual_rank ASC, created_at ASC, id ASC", a.Priority)
	if err != nil {
		return 0, 0, err
	}
	pos := map[int64]int{}
	for i, t := range tier {
		pos[t.ID] = i
	}
	// 单侧邻居先按当前真实执行顺序校验方向；筛选页隐藏中间项时由服务端补齐真实相邻项。
	ranked := append([]Task(nil), tier...)
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].ManualRank != ranked[j].ManualRank {
			return ranked[i].ManualRank < ranked[j].ManualRank
		}
		if ranked[i].CreatedAt != ranked[j].CreatedAt {
			return ranked[i].CreatedAt < ranked[j].CreatedAt
		}
		return ranked[i].ID < ranked[j].ID
	})
	rpos := map[int64]int{}
	for i, t := range ranked {
		rpos[t.ID] = i
	}
	if hasBefore && rpos[taskID] < rpos[before.ID] {
		if i := rpos[before.ID] + 1; i < len(ranked) && ranked[i].ID != taskID {
			after, hasAfter = ranked[i], true
		}
	}
	if hasAfter && rpos[taskID] > rpos[after.ID] {
		if i := rpos[after.ID] - 1; i >= 0 && ranked[i].ID != taskID {
			before, hasBefore = ranked[i], true
		}
	}
	// 目标已是首位/末位时幂等返回当前序号，只递增版本。
	if hasAfter && !hasBefore && rpos[taskID] == 0 {
		rev, err := bumpQueueRevision(tx, cfg)
		return a.ManualRank, rev, err
	}
	if hasBefore && !hasAfter && rpos[taskID] == len(ranked)-1 {
		rev, err := bumpQueueRevision(tx, cfg)
		return a.ManualRank, rev, err
	}
	var rank int64
	switch {
	case hasBefore && hasAfter:
		if before.ManualRank > after.ManualRank || before.ManualRank == after.ManualRank && pos[before.ID] >= pos[after.ID] {
			return 0, 0, ErrQueueConflict
		}
		lo, hi := before.ManualRank, after.ManualRank
		if hi-lo <= 1 {
			if err := tx.respaceManualTier(a.Priority); err != nil {
				return 0, 0, err
			}
			before, err = tx.Task(before.ID)
			if err != nil {
				return 0, 0, err
			}
			after, err = tx.Task(after.ID)
			if err != nil {
				return 0, 0, err
			}
			lo, hi = before.ManualRank, after.ManualRank
		}
		rank = lo + (hi-lo)/2
	case hasBefore:
		rank = before.ManualRank + 1024
	case hasAfter:
		rank = after.ManualRank / 2
	default:
		rank = tier[len(tier)-1].ManualRank + 1024
	}
	if err := tx.exec("UPDATE download_tasks SET manual_rank=? WHERE id=? AND status='pending'", rank, taskID); err != nil {
		return 0, 0, err
	}
	cfg.Revision++
	data, err := json.Marshal(cfg)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.SaveSetting(Setting{Key: queueOrderKey, Value: string(data)}); err != nil {
		return 0, 0, err
	}
	return rank, cfg.Revision, nil
}

func (tx *Tx) respaceManualTier(priority int64) error {
	ids, err := list[int64](tx.queries, "SELECT id FROM download_tasks WHERE status='pending' AND priority=? ORDER BY manual_rank ASC, created_at ASC, id ASC", priority)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if err := tx.exec("UPDATE download_tasks SET manual_rank=? WHERE id=?", int64(i+1)*1024, id); err != nil {
			return err
		}
	}
	return nil
}

func bumpQueueRevision(tx *Tx, cfg QueueOrderConfig) (int64, error) {
	cfg.Revision++
	data, err := json.Marshal(cfg)
	if err != nil {
		return 0, err
	}
	return cfg.Revision, tx.SaveSetting(Setting{Key: queueOrderKey, Value: string(data)})
}

func taskGroupExpr(by string) (string, error) {
	switch by {
	case "source":
		return "CAST(source_id AS TEXT)", nil
	case "intake":
		return "CASE WHEN intake_id<>'' THEN intake_id WHEN scan_job_id IS NOT NULL THEN 'scan:'||scan_job_id ELSE 'early' END", nil
	case "date":
		return "strftime('%Y-%m-%d',created_at,'unixepoch','localtime')", nil
	case "category":
		return "CASE WHEN resolved_category<>'' THEN resolved_category ELSE 'uncategorized' END", nil
	}
	return "", errors.New("不支持的分组维度")
}

type TaskGroupSummary struct {
	GroupKey         string `db:"group_key" json:"group_key"`
	Label            string `db:"-" json:"label"`
	TotalCount       int64  `db:"total_count" json:"total_count"`
	PendingCount     int64  `db:"pending_count" json:"pending_count"`
	DownloadingCount int64  `db:"downloading_count" json:"downloading_count"`
	FailedCount      int64  `db:"failed_count" json:"failed_count"`
	CompletedCount   int64  `db:"completed_count" json:"completed_count"`
	TotalBytes       int64  `db:"total_bytes" json:"total_bytes"`
	DownloadedBytes  int64  `db:"downloaded_bytes" json:"downloaded_bytes"`
}

func taskScopeWhere(scope string) string {
	switch scope {
	case "history":
		return " WHERE status IN ('completed','cancelled')"
	case "all":
		return " WHERE 1=1"
	default:
		return " WHERE status IN ('downloading','moving','pending','paused','failed')"
	}
}

// TaskGroupSummaries 返回全组统计，不受列表分页影响。
func (r queries) TaskGroupSummaries(by, scope string) ([]TaskGroupSummary, error) {
	expr, err := taskGroupExpr(by)
	if err != nil {
		return nil, err
	}
	items, err := list[TaskGroupSummary](r, `SELECT `+expr+` AS group_key, count(*) AS total_count,
		sum(status='pending') AS pending_count, sum(status='downloading') AS downloading_count,
		sum(status='failed') AS failed_count, sum(status='completed') AS completed_count,
		coalesce(sum(file_size),0) AS total_bytes, coalesce(sum(downloaded_bytes),0) AS downloaded_bytes
		FROM download_tasks`+taskScopeWhere(scope)+` GROUP BY group_key ORDER BY total_count DESC, group_key ASC`)
	if err != nil {
		return nil, err
	}
	titles := map[string]string{}
	if by == "source" {
		sources, err := r.AllSources()
		if err != nil {
			return nil, err
		}
		for _, s := range sources {
			titles[s.PeerKey] = s.Title
			titles[strconv.FormatInt(s.ID, 10)] = s.Title
		}
	}
	for i := range items {
		items[i].Label = items[i].GroupKey
		switch by {
		case "source":
			if t := titles[items[i].GroupKey]; t != "" {
				items[i].Label = t
			}
		case "intake":
			if items[i].GroupKey == "early" {
				items[i].Label = "早期任务"
			} else if strings.HasPrefix(items[i].GroupKey, "scan:") {
				items[i].Label = "扫描 #" + strings.TrimPrefix(items[i].GroupKey, "scan:")
			}
		case "category":
			if items[i].GroupKey == "uncategorized" {
				items[i].Label = "未分类"
			}
		}
	}
	if items == nil {
		items = []TaskGroupSummary{}
	}
	return items, nil
}

// TaskGroupIDs 冻结当前符合分组与范围筛选的任务 ID，后续新增任务不受整组操作影响。
func (r queries) TaskGroupIDs(by, key, scope string) ([]int64, error) {
	expr, err := taskGroupExpr(by)
	if err != nil {
		return nil, err
	}
	return list[int64](r, "SELECT id FROM download_tasks"+taskScopeWhere(scope)+" AND "+expr+"=? ORDER BY id ASC", key)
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

// TaskIDsByStatuses 按状态集合冻结任务 ID，供完成后动作快照使用。
func (r queries) TaskIDsByStatuses(statuses []string) ([]int64, error) {
	if len(statuses) == 0 {
		return []int64{}, nil
	}
	marks := make([]string, len(statuses))
	args := make([]any, len(statuses))
	for i, st := range statuses {
		marks[i] = "?"
		args[i] = st
	}
	return list[int64](r, "SELECT id FROM download_tasks WHERE status IN ("+strings.Join(marks, ",")+") ORDER BY id ASC", args...)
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
