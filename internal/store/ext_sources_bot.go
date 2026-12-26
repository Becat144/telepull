// Package store 提供 Wave 2B-2（评论视频、编辑追踪、批量订阅、失效检测、规则模板与 Bot 指令）的数据访问方法。
package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

// ---------- #13 评论区视频下载 ----------

// ReplyWatches 返回订阅源的评论追踪列表。
func (r queries) ReplyWatches(sourceID int64) ([]ReplyWatch, error) {
	items, err := list[ReplyWatch](r, `SELECT * FROM reply_watches WHERE source_id=? ORDER BY post_id`, sourceID)
	if items == nil {
		items = []ReplyWatch{}
	}
	return items, err
}

// SaveReplyWatch 按 (source_id, post_id) 合并评论追踪进度。
func (tx *Tx) SaveReplyWatch(v ReplyWatch) error {
	if strings.TrimSpace(v.State) == "" {
		v.State = "active"
	}
	_, err := tx.db.Exec(`INSERT INTO reply_watches(source_id,post_id,discussion_peer,root_id,cursor,next_at,state)
 VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(source_id,post_id) DO UPDATE SET
    discussion_peer=excluded.discussion_peer,
    root_id=max(reply_watches.root_id,excluded.root_id),
    cursor=max(reply_watches.cursor,excluded.cursor),
    next_at=excluded.next_at,state=excluded.state,updated_at=unixepoch()`,
		v.SourceID, v.PostID, v.DiscussionPeer, v.RootID, v.Cursor, v.NextAt, v.State)
	return err
}

// SaveTaskOrigin 记录评论视频任务的来源帖与评论消息。
func (tx *Tx) SaveTaskOrigin(v TaskOrigin) error {
	_, err := tx.db.Exec(`INSERT INTO task_origins(task_id,parent_source_id,post_id,discussion_peer,comment_msg_id)
 VALUES(?,?,?,?,?)
 ON CONFLICT(task_id) DO UPDATE SET
    parent_source_id=excluded.parent_source_id,post_id=excluded.post_id,
    discussion_peer=excluded.discussion_peer,comment_msg_id=excluded.comment_msg_id`,
		v.TaskID, v.ParentSourceID, v.PostID, v.DiscussionPeer, v.CommentMsgID)
	return err
}

// ---------- #16 消息编辑追踪 ----------

// LatestMessageRevision 返回消息最近一次已记录的修订，未记录时返回 sql.ErrNoRows。
func (r queries) LatestMessageRevision(accountID int64, peerKey string, msgID int64) (MessageRevision, error) {
	return get[MessageRevision](r, `SELECT * FROM message_revisions WHERE account_id=? AND peer_key=? AND msg_id=? ORDER BY id DESC LIMIT 1`, accountID, peerKey, msgID)
}

// MessageRevisionByID 读取单条修订记录。
func (r queries) MessageRevisionByID(id int64) (MessageRevision, error) {
	return get[MessageRevision](r, `SELECT * FROM message_revisions WHERE id=?`, id)
}

// MessageRevisionsPage 按来源与状态分页读取修订记录。
func (r queries) MessageRevisionsPage(accountID, sourceID int64, status string, limit, offset int) ([]MessageRevision, int, error) {
	where := ` WHERE account_id=?`
	args := []any{accountID}
	if sourceID > 0 {
		where += ` AND source_id=?`
		args = append(args, sourceID)
	}
	if status != "" {
		where += ` AND status=?`
		args = append(args, status)
	}
	total, err := get[int](r, `SELECT count(*) FROM message_revisions`+where, args...)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 50
	}
	items, err := list[MessageRevision](r, `SELECT * FROM message_revisions`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if items == nil {
		items = []MessageRevision{}
	}
	return items, total, err
}

// SaveMessageRevision 按 (account_id, peer_key, msg_id, revision) 幂等写入修订记录并回填 ID。
func (tx *Tx) SaveMessageRevision(v *MessageRevision) error {
	v.DecisionJSON = jsonObject(v.DecisionJSON)
	if strings.TrimSpace(v.Status) == "" {
		v.Status = "pending"
	}
	return tx.saveID(&v.ID, `INSERT INTO message_revisions(account_id,source_id,peer_key,msg_id,revision,edit_date,document_id,file_size,caption_norm,decision_json,status)
 VALUES(:account_id,:source_id,:peer_key,:msg_id,:revision,:edit_date,:document_id,:file_size,:caption_norm,:decision_json,:status)
 ON CONFLICT(account_id,peer_key,msg_id,revision) DO UPDATE SET
    edit_date=excluded.edit_date,document_id=excluded.document_id,file_size=excluded.file_size,
    caption_norm=excluded.caption_norm,decision_json=excluded.decision_json RETURNING id`, v)
}

// SetMessageRevisionStatus 更新修订处理状态。
func (tx *Tx) SetMessageRevisionStatus(id int64, status string) error {
	return changed(tx.db.Exec(`UPDATE message_revisions SET status=? WHERE id=?`, status, id))
}

// TaskByIDSource 按来源与消息 ID 读取最近一条任务。
func (r queries) TaskByIDSource(sourceID, msgID int64) (Task, error) {
	return get[Task](r, `SELECT * FROM download_tasks WHERE source_id=? AND msg_id=? ORDER BY id DESC LIMIT 1`, sourceID, msgID)
}

// LatestTaskByPeerMsg 按对话与消息 ID 读取最近一条任务，用于与导出修订比对。
func (r queries) LatestTaskByPeerMsg(accountID int64, peerKey string, msgID int64) (Task, error) {
	return get[Task](r, `SELECT * FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=? ORDER BY id DESC LIMIT 1`, accountID, peerKey, msgID)
}

// CompletedTaskByPeerMsg 读取消息最近一条已完成且未被替代的任务。
func (r queries) CompletedTaskByPeerMsg(accountID int64, peerKey string, msgID int64) (Task, error) {
	return get[Task](r, `SELECT * FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=?
 AND status='completed' AND superseded_by_task_id IS NULL ORDER BY id DESC LIMIT 1`, accountID, peerKey, msgID)
}

// UpdatePendingTaskRevision 用新修订更新等待中任务的文案与路由快照，仅命中 pending 状态。
func (tx *Tx) UpdatePendingTaskRevision(id int64, caption, targetDir, category, ruleName string, fileSize int64) error {
	return changed(tx.db.Exec(`UPDATE download_tasks SET
 caption=CASE WHEN ?<>'' THEN ? ELSE caption END,
 resolved_target_dir=CASE WHEN ?<>'' THEN ? ELSE resolved_target_dir END,
 resolved_category=CASE WHEN ?<>'' THEN ? ELSE resolved_category END,
 matched_rule_name=CASE WHEN ?<>'' THEN ? ELSE matched_rule_name END,
 file_size=CASE WHEN ?>0 THEN ? ELSE file_size END
 WHERE id=? AND status='pending'`,
		caption, caption, targetDir, targetDir, category, category, ruleName, ruleName, fileSize, fileSize, id))
}

// ---------- #19/#20 订阅健康与水位 ----------

// MaxSourceWatermark 返回账号已初始化订阅的最高监听水位，用于收藏夹指令基线。
func (r queries) MaxSourceWatermark(accountID int64) (int64, error) {
	return get[int64](r, `SELECT COALESCE(max(last_seen_msg_id),0) FROM sources WHERE account_id=? AND deleted=0`, accountID)
}

// ListSourceHealth 返回账号全部订阅的健康视图，未检测过的源补默认 healthy。
func (r queries) ListSourceHealth(accountID int64) ([]SourceHealth, error) {
	items, err := list[SourceHealth](r, `SELECT h.* FROM source_health h JOIN sources s ON s.id=h.source_id
 WHERE s.account_id=? AND s.deleted=0 ORDER BY h.source_id`, accountID)
	if err != nil {
		return nil, err
	}
	seen := make(map[int64]bool, len(items))
	for _, item := range items {
		seen[item.SourceID] = true
	}
	sources, err := list[Source](r, `SELECT * FROM sources WHERE account_id=? AND deleted=0 ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	for _, source := range sources {
		if !seen[source.ID] {
			items = append(items, SourceHealth{SourceID: source.ID, State: "healthy"})
		}
	}
	if items == nil {
		items = []SourceHealth{}
	}
	return items, nil
}

// RecordSourceHealth 写入一次健康检查结果；increment 为真才累计连续失败次数。
// 返回落库后的最新视图；last_ok 仅在健康时刷新。
func (tx *Tx) RecordSourceHealth(sourceID int64, state, reason string, increment bool, nextCheck int64) (SourceHealth, error) {
	current, err := tx.SourceHealthForView(sourceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SourceHealth{}, err
	}
	consecutive := current.Consecutive
	if state == "healthy" {
		consecutive = 0
	} else if increment {
		consecutive++
	}
	reason = redact.RedactString(reason)
	if state == "healthy" {
		err = tx.exec(`INSERT INTO source_health(source_id,state,last_ok,reason,consecutive,next_check)
 VALUES(?,'healthy',unixepoch(),'',0,?)
 ON CONFLICT(source_id) DO UPDATE SET state='healthy',last_ok=unixepoch(),reason='',consecutive=0,next_check=excluded.next_check,updated_at=unixepoch()`, sourceID, nextCheck)
	} else {
		err = tx.exec(`INSERT INTO source_health(source_id,state,reason,consecutive,next_check)
 VALUES(?,?,?,?,?)
 ON CONFLICT(source_id) DO UPDATE SET state=excluded.state,reason=excluded.reason,
    consecutive=excluded.consecutive,next_check=excluded.next_check,updated_at=unixepoch()`,
			sourceID, state, reason, consecutive, nextCheck)
	}
	if err != nil {
		return SourceHealth{}, err
	}
	return tx.SourceHealthForView(sourceID)
}

// SetSourceAutoWatch 单独开关订阅自动监听，供连续失败自动停用。
func (tx *Tx) SetSourceAutoWatch(id int64, enabled bool) error {
	return changed(tx.db.Exec(`UPDATE sources SET auto_watch=?,updated_at=unixepoch() WHERE id=? AND deleted=0`, enabled, id))
}

// ---------- #29 自定义规则模板 ----------

// RuleTemplates 返回全部规则模板。
func (r queries) RuleTemplates() ([]RuleTemplate, error) {
	items, err := list[RuleTemplate](r, `SELECT * FROM rule_templates ORDER BY id`)
	if items == nil {
		items = []RuleTemplate{}
	}
	return items, err
}

// RuleTemplateByID 读取单个规则模板。
func (r queries) RuleTemplateByID(id int64) (RuleTemplate, error) {
	return get[RuleTemplate](r, `SELECT * FROM rule_templates WHERE id=?`, id)
}

// InsertRuleTemplate 新建规则模板并回填 ID。
func (tx *Tx) InsertRuleTemplate(v *RuleTemplate) error {
	v.BodyJSON = jsonObject(v.BodyJSON)
	return tx.saveID(&v.ID, `INSERT INTO rule_templates(name,version,body_json) VALUES(:name,1,:body_json) RETURNING id`, v)
}

// UpdateRuleTemplate 更新模板名称与内容并递增版本号。
func (tx *Tx) UpdateRuleTemplate(id int64, name, bodyJSON string) (RuleTemplate, error) {
	if err := changed(tx.db.Exec(`UPDATE rule_templates SET name=?,version=version+1,body_json=?,updated_at=unixepoch() WHERE id=?`,
		name, jsonObject(bodyJSON), id)); err != nil {
		return RuleTemplate{}, err
	}
	return tx.RuleTemplateByID(id)
}

// DeleteRuleTemplate 删除规则模板。
func (tx *Tx) DeleteRuleTemplate(id int64) error {
	return changed(tx.db.Exec(`DELETE FROM rule_templates WHERE id=?`, id))
}

// LatestSourceRuleHistory 返回订阅最近一次套用模板前的规则快照。
func (r queries) LatestSourceRuleHistory(sourceID int64) (SourceRuleHistory, error) {
	return get[SourceRuleHistory](r, `SELECT * FROM source_rule_history WHERE source_id=? ORDER BY id DESC LIMIT 1`, sourceID)
}

// InsertSourceRuleHistory 保存套用模板前的规则快照。
func (tx *Tx) InsertSourceRuleHistory(v SourceRuleHistory) error {
	if strings.TrimSpace(v.PrevFilterJSON) == "" {
		v.PrevFilterJSON = "{}"
	}
	if strings.TrimSpace(v.PrevRoutingJSON) == "" {
		v.PrevRoutingJSON = "{}"
	}
	_, err := tx.db.Exec(`INSERT INTO source_rule_history(source_id,template_id,prev_filter_json,prev_routing_json) VALUES(?,?,?,?)`,
		v.SourceID, v.TemplateID, v.PrevFilterJSON, v.PrevRoutingJSON)
	return err
}

// DeleteSourceRuleHistory 删除一条已回滚的规则快照。
func (tx *Tx) DeleteSourceRuleHistory(id int64) error {
	return changed(tx.db.Exec(`DELETE FROM source_rule_history WHERE id=?`, id))
}

// SetSourceRules 仅更新订阅的过滤与路由规则 JSON。
func (tx *Tx) SetSourceRules(id int64, filterJSON, routingJSON string) error {
	if strings.TrimSpace(filterJSON) == "" {
		filterJSON = "{}"
	}
	if strings.TrimSpace(routingJSON) == "" {
		routingJSON = "{}"
	}
	return changed(tx.db.Exec(`UPDATE sources SET filter_rules_json=?,routing_rules_json=?,updated_at=unixepoch() WHERE id=? AND deleted=0`,
		filterJSON, routingJSON, id))
}

// ---------- #17/#18 指令统计 ----------

// TaskCountsByAccount 统计账号任务状态分布；since>0 时只统计该时刻之后创建或完成的任务。
// download_tasks 没有 updated_at 列，活跃时间以 created_at 与 completed_at 判定。
func (r queries) TaskCountsByAccount(accountID, since int64) (map[string]int64, error) {
	type countRow struct {
		Status string `db:"status"`
		N      int64  `db:"n"`
	}
	where := ` WHERE account_id=?`
	args := []any{accountID}
	if since > 0 {
		where += ` AND (created_at>=? OR COALESCE(completed_at,0)>=?)`
		args = append(args, since, since)
	}
	rows, err := list[countRow](r, `SELECT status,count(*) AS n FROM download_tasks`+where+` GROUP BY status`, args...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.Status] = row.N
	}
	return out, nil
}

// UpdateRuleTemplate 是模板更新的 Store 级短事务包装。
func (s *Store) UpdateRuleTemplate(ctx context.Context, id int64, name, bodyJSON string) (RuleTemplate, error) {
	var row RuleTemplate
	err := s.Write(ctx, func(tx *Tx) error {
		var err error
		row, err = tx.UpdateRuleTemplate(id, name, bodyJSON)
		return err
	})
	return row, err
}
