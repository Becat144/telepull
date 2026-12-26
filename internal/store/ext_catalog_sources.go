package store

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"
)

// Wave 2B-1：频道目录、跳过事件、广告模板、发送人统计与收藏夹指令回执的共用存储层。

// CatalogTTL 是资源目录候选的默认缓存时长（#14）。
const CatalogTTL = 30 * 24 * time.Hour

// UpsertCatalogItem 按账号、对话、消息唯一写入视频候选，返回候选 ID。
func (tx *Tx) UpsertCatalogItem(v *CatalogItem) error {
	if v.ExpiresAt == 0 {
		v.ExpiresAt = time.Now().Add(CatalogTTL).Unix()
	}
	return tx.saveID(&v.ID, `INSERT INTO catalog_items(id,account_id,source_id,peer_key,msg_id,grouped_id,msg_date,
 sender_kind,sender_id,topic_id,caption_excerpt,tags_text,file_name,size,duration,width,height,rotation,codec_hint,raw_json,revision,expires_at)
 VALUES(NULLIF(:id,0),:account_id,:source_id,:peer_key,:msg_id,:grouped_id,:msg_date,
 :sender_kind,:sender_id,:topic_id,:caption_excerpt,:tags_text,:file_name,:size,:duration,:width,:height,:rotation,:codec_hint,:raw_json,:revision,:expires_at)
 ON CONFLICT(account_id,peer_key,msg_id) DO UPDATE SET
 source_id=excluded.source_id,grouped_id=excluded.grouped_id,msg_date=excluded.msg_date,
 sender_kind=excluded.sender_kind,sender_id=excluded.sender_id,topic_id=excluded.topic_id,
 caption_excerpt=excluded.caption_excerpt,tags_text=excluded.tags_text,file_name=excluded.file_name,
 size=excluded.size,duration=excluded.duration,width=excluded.width,height=excluded.height,
 rotation=excluded.rotation,codec_hint=excluded.codec_hint,raw_json=excluded.raw_json,
 revision=excluded.revision,expires_at=excluded.expires_at RETURNING id`, v)
}

// SaveCatalogDecision 按判定来源另存规则判定摘要。
func (tx *Tx) SaveCatalogDecision(v CatalogDecision) error {
	_, err := tx.db.NamedExec(`INSERT INTO catalog_decisions(item_id,decision_source_id,rule_rev,decision_json)
 VALUES(:item_id,:decision_source_id,:rule_rev,:decision_json)
 ON CONFLICT(item_id,decision_source_id) DO UPDATE SET
 rule_rev=excluded.rule_rev,decision_json=excluded.decision_json`, v)
	return err
}

// CatalogRow 是目录列表视图：候选附带入库状态、活动任务与已归档封面引用。
type CatalogRow struct {
	CatalogItem
	Downloaded  bool   `db:"downloaded" json:"downloaded"`
	TaskID      int64  `db:"task_id" json:"task_id,omitempty"`
	AssetID     int64  `db:"asset_id" json:"asset_id,omitempty"`
	CoverTaskID int64  `db:"cover_task_id" json:"cover_task_id,omitempty"`
	SourceTitle string `db:"source_title" json:"source_title"`
}

// CatalogFilter 描述目录浏览与联合搜索的筛选条件（#14、#15）。
type CatalogFilter struct {
	AccountID        int64
	SourceIDs        []int64
	Status           string
	MinSize          int64
	MaxSize          int64
	MinDuration      float64
	MaxDuration      float64
	FromDate         int64
	ToDate           int64
	Terms            []string
	Tag              string
	UndownloadedOnly bool
	CursorDate       int64
	CursorID         int64
	UpperBoundID     int64
	Limit            int
}

const catalogVisible = ` EXISTS(SELECT 1 FROM sources WHERE id=c.source_id AND deleted=0 AND enabled=1)`

const catalogDownloaded = ` EXISTS(SELECT 1 FROM downloaded_index d WHERE d.account_id=c.account_id AND d.peer_key=c.peer_key AND d.msg_id=c.msg_id)`

func (f CatalogFilter) where() (string, []any) {
	where := ` WHERE c.account_id=? AND (c.expires_at=0 OR c.expires_at>unixepoch()) AND` + catalogVisible
	args := []any{f.AccountID}
	if len(f.SourceIDs) > 0 {
		holders := make([]string, len(f.SourceIDs))
		for i, id := range f.SourceIDs {
			holders[i] = "?"
			args = append(args, id)
		}
		where += ` AND c.source_id IN (` + strings.Join(holders, ",") + `)`
	}
	switch f.Status {
	case "downloaded":
		where += ` AND` + catalogDownloaded
	case "undownloaded":
		where += ` AND NOT` + catalogDownloaded
	}
	if f.UndownloadedOnly {
		where += ` AND NOT` + catalogDownloaded
	}
	if f.MinSize > 0 {
		where += ` AND c.size>=?`
		args = append(args, f.MinSize)
	}
	if f.MaxSize > 0 {
		where += ` AND c.size<=?`
		args = append(args, f.MaxSize)
	}
	if f.MinDuration > 0 {
		where += ` AND c.duration>=?`
		args = append(args, f.MinDuration)
	}
	if f.MaxDuration > 0 {
		where += ` AND c.duration<=?`
		args = append(args, f.MaxDuration)
	}
	if f.FromDate > 0 {
		where += ` AND c.msg_date>=?`
		args = append(args, f.FromDate)
	}
	if f.ToDate > 0 {
		where += ` AND c.msg_date<=?`
		args = append(args, f.ToDate)
	}
	for _, term := range f.Terms {
		term = strings.ToLower(strings.TrimSpace(term))
		if term == "" {
			continue
		}
		where += ` AND (instr(lower(c.caption_excerpt),?)>0 OR instr(lower(c.file_name),?)>0 OR instr(lower(c.tags_text),?)>0)`
		args = append(args, term, term, term)
	}
	if f.Tag != "" {
		where += ` AND instr(lower(c.tags_text),?)>0`
		args = append(args, "#"+strings.ToLower(strings.TrimPrefix(f.Tag, "#"))+" ")
	}
	if f.UpperBoundID > 0 {
		where += ` AND c.id<=?`
		args = append(args, f.UpperBoundID)
	}
	return where, args
}

// CatalogPage 按消息日期降序、ID 降序游标分页，返回页数据、总数与上界。
func (r queries) CatalogPage(f CatalogFilter) ([]CatalogRow, int, int64, error) {
	where, args := f.where()
	total, err := get[int](r, `SELECT count(*) FROM catalog_items c`+where, args...)
	if err != nil {
		return nil, 0, 0, err
	}
	upper := f.UpperBoundID
	if upper == 0 {
		if err := r.q.Get(&upper, `SELECT COALESCE(max(id),0) FROM catalog_items c`+where, args...); err != nil {
			return nil, 0, 0, err
		}
		where += ` AND c.id<=?`
		args = append(args, upper)
	}
	if f.CursorID > 0 {
		where += ` AND (c.msg_date<? OR (c.msg_date=? AND c.id<?))`
		args = append(args, f.CursorDate, f.CursorDate, f.CursorID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 40
	}
	items, err := list[CatalogRow](r, `SELECT c.*,`+catalogDownloaded+` AS downloaded,
 COALESCE((SELECT t.id FROM download_tasks t WHERE t.account_id=c.account_id AND t.peer_key=c.peer_key AND t.msg_id=c.msg_id
   AND t.status IN ('pending','downloading','paused','moving') ORDER BY t.id DESC LIMIT 1),0) AS task_id,
 COALESCE((SELECT a.id FROM assets a WHERE a.account_id=c.account_id AND a.peer_key=c.peer_key AND a.msg_id=c.msg_id
   AND a.state!='trashed' ORDER BY a.id DESC LIMIT 1),0) AS asset_id,
 COALESCE((SELECT t.id FROM download_tasks t WHERE t.account_id=c.account_id AND t.peer_key=c.peer_key AND t.msg_id=c.msg_id
   AND t.status='completed' AND t.final_path!='' ORDER BY t.id DESC LIMIT 1),0) AS cover_task_id,
 COALESCE((SELECT title FROM sources WHERE id=c.source_id),'') AS source_title
 FROM catalog_items c`+where+` ORDER BY c.msg_date DESC, c.id DESC LIMIT ?`, append(args, limit)...)
	return items, total, upper, err
}

// CatalogCoverage 返回已索引来源数与可见来源总数。
func (r queries) CatalogCoverage(accountID int64) (int, int, error) {
	indexed, err := get[int](r, `SELECT count(DISTINCT c.source_id) FROM catalog_items c
 WHERE c.account_id=? AND (c.expires_at=0 OR c.expires_at>unixepoch()) AND`+catalogVisible, accountID)
	if err != nil {
		return 0, 0, err
	}
	total, err := get[int](r, `SELECT count(*) FROM sources WHERE account_id=? AND deleted=0 AND is_system=0 AND enabled=1`, accountID)
	return indexed, total, err
}

// CatalogItemsByIDs 读取当前账号的候选，供选择计划按候选 ID 构建。
func (r queries) CatalogItemsByIDs(accountID int64, ids []int64) ([]CatalogItem, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	holders := make([]string, len(ids))
	args := []any{accountID}
	for i, id := range ids {
		holders[i] = "?"
		args = append(args, id)
	}
	return list[CatalogItem](r, `SELECT * FROM catalog_items WHERE account_id=? AND id IN (`+strings.Join(holders, ",")+`) ORDER BY msg_date DESC, id DESC`, args...)
}

// DeleteCatalogCache 清空账号目录候选与判定，不触及下载索引；同时清理过期项。
func (tx *Tx) DeleteCatalogCache(accountID int64) (int64, error) {
	if _, err := tx.db.Exec(`DELETE FROM catalog_decisions WHERE item_id IN
 (SELECT id FROM catalog_items WHERE account_id=? OR (expires_at>0 AND expires_at<=unixepoch()))`, accountID); err != nil {
		return 0, err
	}
	res, err := tx.db.Exec(`DELETE FROM catalog_items WHERE account_id=? OR (expires_at>0 AND expires_at<=unixepoch())`, accountID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PruneExpiredCatalog 仅清理过期候选，保持缓存有界。
func (tx *Tx) PruneExpiredCatalog() error {
	if _, err := tx.db.Exec(`DELETE FROM catalog_decisions WHERE item_id IN
 (SELECT id FROM catalog_items WHERE expires_at>0 AND expires_at<=unixepoch())`); err != nil {
		return err
	}
	_, err := tx.db.Exec(`DELETE FROM catalog_items WHERE expires_at>0 AND expires_at<=unixepoch()`)
	return err
}

// CatalogSender 是发送人统计行（#12）。
type CatalogSender struct {
	SenderKey    string `db:"sender_key" json:"sender_key"`
	SenderKind   string `db:"sender_kind" json:"sender_kind"`
	SenderID     int64  `db:"sender_id" json:"sender_id"`
	DisplayName  string `db:"display_name" json:"display_name"`
	MessageCount int64  `db:"message_count" json:"message_count"`
	IsAdmin      bool   `db:"is_admin" json:"is_admin"`
}

// CatalogSenders 从已索引候选聚合发送人；管理员身份引擎暂不可靠，统一返回 false。
func (r queries) CatalogSenders(accountID, sourceID int64) ([]CatalogSender, error) {
	return list[CatalogSender](r, `SELECT sender_kind||':'||sender_id AS sender_key, sender_kind, sender_id,
 MAX(CASE WHEN json_valid(raw_json) THEN COALESCE(json_extract(raw_json,'$.from_name'),json_extract(raw_json,'$.raw.from_name'),'') ELSE '' END) AS display_name,
 count(*) AS message_count, 0 AS is_admin
 FROM catalog_items WHERE account_id=? AND source_id=? AND sender_id<>0 AND (expires_at=0 OR expires_at>unixepoch())
 GROUP BY sender_kind, sender_id ORDER BY message_count DESC LIMIT 200`, accountID, sourceID)
}

// UpsertSkipEvent 按判定来源、对话、消息、原因、规则版本合并命中次数（#28）。
func (tx *Tx) UpsertSkipEvent(v SkipEvent) error {
	if v.DetailsJSON == "" {
		v.DetailsJSON = "{}"
	}
	_, err := tx.db.NamedExec(`INSERT INTO skip_events(account_id,source_id,peer_key,msg_id,file_name,caption_excerpt,
 size,duration_sec,width,height,reason,rule_rev,details_json)
 VALUES(:account_id,:source_id,:peer_key,:msg_id,:file_name,:caption_excerpt,
 :size,:duration_sec,:width,:height,:reason,:rule_rev,:details_json)
 ON CONFLICT(account_id,source_id,peer_key,msg_id,reason,rule_rev) DO UPDATE SET
 count=skip_events.count+1,last_at=unixepoch(),
 file_name=excluded.file_name,caption_excerpt=excluded.caption_excerpt,
 size=excluded.size,duration_sec=excluded.duration_sec,width=excluded.width,height=excluded.height,
 details_json=excluded.details_json`, v)
	return err
}

// SkipEventsPage 分页读取跳过事件，支持来源、原因与关键词筛选。
func (r queries) SkipEventsPage(accountID, sourceID int64, reason, search string, limit, offset int) ([]SkipEvent, int, error) {
	where := ` WHERE account_id=? AND last_at>=unixepoch()-30*86400`
	args := []any{accountID}
	if sourceID > 0 {
		where += ` AND source_id=?`
		args = append(args, sourceID)
	}
	if reason != "" {
		where += ` AND reason=?`
		args = append(args, reason)
	}
	if search != "" {
		where += ` AND (instr(lower(file_name),lower(?))>0 OR instr(lower(caption_excerpt),lower(?))>0 OR CAST(msg_id AS TEXT)=?)`
		args = append(args, search, search, search)
	}
	total, err := get[int](r, `SELECT count(*) FROM skip_events`+where, args...)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 20
	}
	items, err := list[SkipEvent](r, `SELECT * FROM skip_events`+where+` ORDER BY last_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	return items, total, err
}

// SkipEventByID 读取单条跳过事件。
func (r queries) SkipEventByID(id int64) (SkipEvent, error) {
	return get[SkipEvent](r, `SELECT * FROM skip_events WHERE id=?`, id)
}

// DeleteSkipEventByID 在补下成功或人工忽略后移除记录。
func (tx *Tx) DeleteSkipEventByID(id int64) error {
	return changed(tx.db.Exec(`DELETE FROM skip_events WHERE id=?`, id))
}

// DeleteSkipEvents 清空账号（可选按来源、原因）的跳过记录。
func (tx *Tx) DeleteSkipEvents(accountID, sourceID int64, reason string) (int64, error) {
	where := ` WHERE account_id=?`
	args := []any{accountID}
	if sourceID > 0 {
		where += ` AND source_id=?`
		args = append(args, sourceID)
	}
	if reason != "" {
		where += ` AND reason=?`
		args = append(args, reason)
	}
	res, err := tx.db.Exec(`DELETE FROM skip_events`+where, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// BumpAdTemplate 累加当日规范化文案模板频次（#30）。
func (tx *Tx) BumpAdTemplate(accountID, sourceID int64, day, normHash, excerpt string) error {
	_, err := tx.db.Exec(`INSERT INTO ad_templates(account_id,source_id,day,norm_hash,sample_excerpt,hits)
 VALUES(?,?,?,?,?,1)
 ON CONFLICT(account_id,source_id,day,norm_hash) DO UPDATE SET hits=ad_templates.hits+1`,
		accountID, sourceID, day, normHash, excerpt)
	return err
}

// AdTemplateHits7d 统计含当日在内的七日同模板累计次数。
func (r queries) AdTemplateHits7d(accountID, sourceID int64, day, normHash string) (int64, error) {
	return get[int64](r, `SELECT COALESCE(sum(hits),0) FROM ad_templates
 WHERE account_id=? AND source_id=? AND norm_hash=? AND day>=date(?,'-6 days') AND day<=?`,
		accountID, sourceID, normHash, day, day)
}

// RetentionExcluded 判断消息是否被主动回收排除，避免补扫重新下载（#38 联动）。
func (r queries) RetentionExcluded(accountID int64, peerKey string, msgID int64) (bool, error) {
	return get[bool](r, `SELECT EXISTS(SELECT 1 FROM retention_exclusions WHERE account_id=? AND peer_key=? AND msg_id=?)`, accountID, peerKey, msgID)
}

// SourceHealthForView 读取订阅健康快照，供订阅视图附带（#20 数据共用）。
func (r queries) SourceHealthForView(sourceID int64) (SourceHealth, error) {
	return get[SourceHealth](r, `SELECT * FROM source_health WHERE source_id=?`, sourceID)
}

// SetSourceAdPolicy 仅更新订阅广告策略列。
func (tx *Tx) SetSourceAdPolicy(id int64, raw string) error {
	if strings.TrimSpace(raw) == "" {
		raw = "{}"
	}
	return changed(tx.db.Exec(`UPDATE sources SET ad_policy_json=?,updated_at=unixepoch() WHERE id=? AND deleted=0`, raw, id))
}

// RecordCommandReceiptOnce 原子写入指令回执；已存在时返回 false，保证重放不重复执行。
func (tx *Tx) RecordCommandReceiptOnce(v CommandReceipt) (bool, error) {
	if v.ResultJSON == "" {
		v.ResultJSON = "{}"
	}
	res, err := tx.db.Exec(`INSERT INTO command_receipts(channel,external_id,account_id,action,result_json)
 VALUES(?,?,?,?,?) ON CONFLICT(channel,external_id) DO NOTHING`,
		v.Channel, v.ExternalID, v.AccountID, v.Action, v.ResultJSON)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UpdateCommandReceiptResult 写回指令执行结果。
func (tx *Tx) UpdateCommandReceiptResult(channel, externalID, resultJSON string) error {
	return changed(tx.db.Exec(`UPDATE command_receipts SET result_json=? WHERE channel=? AND external_id=?`, resultJSON, channel, externalID))
}

// ActiveTaskIDForMessage 返回消息当前活动任务 ID，无则 0。
func (r queries) ActiveTaskIDForMessage(accountID int64, peerKey string, msgID int64) (int64, error) {
	var id sql.NullInt64
	err := r.q.Get(&id, `SELECT id FROM download_tasks WHERE account_id=? AND peer_key=? AND msg_id=?
 AND status IN ('pending','downloading','paused','moving') ORDER BY id DESC LIMIT 1`, accountID, peerKey, msgID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil || !id.Valid {
		return 0, err
	}
	return id.Int64, nil
}

// MessageDownloaded 判断消息是否已有永久下载记录。
func (r queries) MessageDownloaded(accountID int64, peerKey string, msgID int64) (bool, error) {
	return get[bool](r, `SELECT EXISTS(SELECT 1 FROM downloaded_index WHERE account_id=? AND peer_key=? AND msg_id=?)`, accountID, peerKey, msgID)
}

// RetentionExclusionsFor 返回对话全部主动回收排除的消息 ID。
func (r queries) RetentionExclusionsFor(accountID int64, peerKey string) ([]int64, error) {
	return list[int64](r, `SELECT msg_id FROM retention_exclusions WHERE account_id=? AND peer_key=?`, accountID, peerKey)
}

// PlanItemByKey 读取单个计划条目。
func (r queries) PlanItemByKey(planID, key string) (PlanItem, error) {
	return get[PlanItem](r, `SELECT * FROM plan_items WHERE plan_id=? AND item_key=?`, planID, key)
}

// SelectedPlanItems 按条目键升序返回全部已选条目。
func (r queries) SelectedPlanItems(planID string) ([]PlanItem, error) {
	return list[PlanItem](r, `SELECT * FROM plan_items WHERE plan_id=? AND selected=1 ORDER BY item_key`, planID)
}

// ListCommandReceipts 按渠道读取最近指令回执。
func (r queries) ListCommandReceipts(channel string, limit int) ([]CommandReceipt, error) {
	if limit <= 0 {
		limit = 50
	}
	return list[CommandReceipt](r, `SELECT * FROM command_receipts WHERE channel=? ORDER BY id DESC LIMIT ?`, channel, limit)
}

// PlanItemsPage 游标分页读取计划条目，filter 支持 all/matched/skipped/selected。
func (r queries) PlanItemsPage(planID, filter, afterKey string, limit int) ([]PlanItem, int, error) {
	where := ` WHERE plan_id=?`
	args := []any{planID}
	switch filter {
	case "matched", "skipped":
		where += ` AND decision=?`
		args = append(args, filter)
	case "selected":
		where += ` AND selected=1`
	}
	total, err := get[int](r, `SELECT count(*) FROM plan_items`+where, args...)
	if err != nil {
		return nil, 0, err
	}
	if afterKey != "" {
		where += ` AND item_key>?`
		args = append(args, afterKey)
	}
	if limit <= 0 {
		limit = 50
	}
	items, err := list[PlanItem](r, `SELECT * FROM plan_items`+where+` ORDER BY item_key LIMIT ?`, append(args, limit)...)
	return items, total, err
}

// PlanCounts 返回计划总条目、匹配数与已选数。
func (r queries) PlanCounts(planID string) (int64, int64, int64, error) {
	row := struct {
		Total    int64 `db:"total"`
		Matched  int64 `db:"matched"`
		Selected int64 `db:"selected"`
	}{}
	if err := r.q.Get(&row, `SELECT count(*) AS total,
 COALESCE(sum(CASE WHEN decision='matched' THEN 1 ELSE 0 END),0) AS matched,
 COALESCE(sum(CASE WHEN selected=1 THEN 1 ELSE 0 END),0) AS selected
 FROM plan_items WHERE plan_id=?`, planID); err != nil {
		return 0, 0, 0, err
	}
	return row.Total, row.Matched, row.Selected, nil
}

// SetPlanItemsSelected 按键集合设置选择状态。
func (tx *Tx) SetPlanItemsSelected(planID string, keys []string, selected bool) error {
	if len(keys) == 0 {
		return nil
	}
	holders := make([]string, len(keys))
	args := []any{selected, planID}
	for i, key := range keys {
		holders[i] = "?"
		args = append(args, key)
	}
	return tx.exec(`UPDATE plan_items SET selected=? WHERE plan_id=? AND item_key IN (`+strings.Join(holders, ",")+`)`, args...)
}

// SelectPlanMatched 选择或取消全部匹配项。
func (tx *Tx) SelectPlanMatched(planID string, selected bool) error {
	return tx.exec(`UPDATE plan_items SET selected=? WHERE plan_id=? AND decision='matched'`, selected, planID)
}

// InvertPlanSelection 反选全部条目。
func (tx *Tx) InvertPlanSelection(planID string) error {
	return tx.exec(`UPDATE plan_items SET selected=1-selected WHERE plan_id=?`, planID)
}

// BumpPlanRevision 推进计划版本。
func (tx *Tx) BumpPlanRevision(id string) error {
	return changed(tx.db.Exec(`UPDATE plans SET revision=revision+1 WHERE id=?`, id))
}

// SetPlanPayload 更新计划构建状态摘要。
func (tx *Tx) SetPlanPayload(id, raw string) error {
	return changed(tx.db.Exec(`UPDATE plans SET payload_json=? WHERE id=?`, raw, id))
}

// savedCommandHooks 按 Store 实例登记收藏夹指令执行器，轮询器重建后仍然有效。
var savedCommandHooks sync.Map

// SetSavedCommandHook 由 Server 注册当前账号的指令执行回调。
func SetSavedCommandHook(s *Store, fn func(cmd string, msgID int64)) {
	if fn == nil {
		savedCommandHooks.Delete(s)
		return
	}
	savedCommandHooks.Store(s, fn)
}

// SavedCommandHook 读取当前 Store 的指令执行回调，未注册时返回 nil。
func SavedCommandHook(s *Store) func(string, int64) {
	if v, ok := savedCommandHooks.Load(s); ok {
		if fn, ok := v.(func(string, int64)); ok {
			return fn
		}
	}
	return nil
}
