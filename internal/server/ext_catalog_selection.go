package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// validateSourceScope 校验话题与发送人范围字段（#11、#12）。
func validateSourceScope(sc ruleengine.SourceScope) error {
	switch sc.UnknownTopicPolicy {
	case "", "allow", "skip":
	default:
		return errors.New("未知话题策略无效，仅支持 allow 或 skip")
	}
	if len(sc.TopicIDs) > 200 {
		return errors.New("话题数量不能超过 200 个")
	}
	seen := make(map[int64]bool, len(sc.TopicIDs))
	for _, id := range sc.TopicIDs {
		if id < 1 {
			return errors.New("话题 ID 必须为正数")
		}
		if seen[id] {
			return errors.New("话题 ID 不能重复")
		}
		seen[id] = true
	}
	for _, list := range [][]string{sc.AllowSenders, sc.DenySenders} {
		if len(list) > 500 {
			return errors.New("发送人名单不能超过 500 项")
		}
		for _, key := range list {
			key = strings.ToLower(strings.TrimSpace(key))
			kind, idStr, ok := strings.Cut(key, ":")
			if !ok || (kind != "user" && kind != "channel" && kind != "chat") {
				return errors.New("发送人键格式应为 user:123、channel:123 或 chat:123")
			}
			if id, err := strconv.ParseInt(idStr, 10, 64); err != nil || id < 1 {
				return errors.New("发送人键中的 ID 无效")
			}
		}
	}
	return nil
}

// normalizeAdPolicy 规范化广告策略（#30），默认关闭。
func normalizeAdPolicy(p ruleengine.AdPolicy) (ruleengine.AdPolicy, error) {
	p.Mode = strings.ToLower(strings.TrimSpace(p.Mode))
	switch p.Mode {
	case "", "disabled":
		p.Mode = "disabled"
	case "observe", "review", "skip":
	default:
		return p, errors.New("广告策略模式无效，仅支持 disabled、observe、review 或 skip")
	}
	if p.Threshold < 0 || p.Threshold > 20 {
		return p, errors.New("广告判定阈值应在 0 至 20 之间")
	}
	if p.Threshold == 0 {
		p.Threshold = 3
	}
	for _, list := range []*[]string{&p.PromoKeywords, &p.TrustedDomains, &p.TrustedSenders} {
		if len(*list) > 200 {
			return p, errors.New("广告策略名单不能超过 200 项")
		}
		out := make([]string, 0, len(*list))
		for _, item := range *list {
			item = strings.ToLower(strings.TrimSpace(item))
			if item != "" {
				out = append(out, item)
			}
		}
		*list = out
	}
	return p, nil
}

// parseTopicLink 解析话题消息链接（#11）：t.me/c/<id>/<topic>/<msg> 或 t.me/<user>/<topic>/<msg>。
func (s *Server) parseTopicLink(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Link string `json:"link"`
	}
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	peerHint, topicID, msgID, err := parseTopicMessageLink(in.Link)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"peer_hint": peerHint, "topic_id": topicID, "msg_id": msgID}, nil)
}

// parseTopicMessageLink 解析话题消息链接：
// t.me/c/<内部ID>/<话题>/<消息> 返回 peer_hint=channel:<内部ID>；
// t.me/<用户名>/<话题>/<消息> 返回 peer_hint=用户名；两段式链接话题为 0。
func parseTopicMessageLink(raw string) (string, int64, int64, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return "", 0, 0, errors.New("请粘贴话题消息链接")
	}
	if !strings.Contains(target, "://") && (strings.HasPrefix(strings.ToLower(target), "t.me/") || strings.HasPrefix(strings.ToLower(target), "telegram.me/")) {
		target = "https://" + target
	}
	u, err := url.Parse(target)
	if err != nil {
		return "", 0, 0, errors.New("URL 格式错误")
	}
	host := strings.ToLower(u.Hostname())
	if host != "t.me" && host != "www.t.me" && host != "telegram.me" && host != "www.telegram.me" {
		return "", 0, 0, errors.New("仅支持 t.me 或 telegram.me 话题链接")
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) >= 2 && strings.EqualFold(segs[0], "s") {
		segs = segs[1:]
	}
	// 私有群链接：c/<内部ID>/<消息> 或 c/<内部ID>/<话题>/<消息>。
	if len(segs) >= 1 && strings.EqualFold(segs[0], "c") {
		if len(segs) != 3 && len(segs) != 4 {
			return "", 0, 0, errors.New("话题链接格式应为 t.me/c/<频道ID>/<话题ID>/<消息ID>")
		}
		chID, err := strconv.ParseInt(segs[1], 10, 64)
		if err != nil || chID < 1 {
			return "", 0, 0, errors.New("私有频道数字 ID 无效")
		}
		topicID := int64(0)
		if len(segs) == 4 {
			topicID, err = strconv.ParseInt(segs[2], 10, 64)
			if err != nil || topicID < 1 {
				return "", 0, 0, errors.New("话题数字 ID 无效")
			}
		}
		msgID, err := strconv.ParseInt(segs[len(segs)-1], 10, 64)
		if err != nil || msgID < 1 {
			return "", 0, 0, errors.New("消息数字 ID 无效")
		}
		return engine.FormatPeerKey("channel", chID), topicID, msgID, nil
	}
	// 公开链接：<用户名>/<消息> 或 <用户名>/<话题>/<消息>。
	if len(segs) != 2 && len(segs) != 3 {
		return "", 0, 0, errors.New("话题链接格式应为 t.me/<用户名>/<话题ID>/<消息ID>")
	}
	username := strings.TrimPrefix(segs[0], "@")
	if reservedTGPath[strings.ToLower(username)] || strings.HasPrefix(username, "+") || !validUsername.MatchString(username) {
		return "", 0, 0, errors.New("公开频道用户名格式无效")
	}
	topicID := int64(0)
	if len(segs) == 3 {
		var err error
		topicID, err = strconv.ParseInt(segs[1], 10, 64)
		if err != nil || topicID < 1 {
			return "", 0, 0, errors.New("话题数字 ID 无效")
		}
	}
	msgID, err := strconv.ParseInt(segs[len(segs)-1], 10, 64)
	if err != nil || msgID < 1 {
		return "", 0, 0, errors.New("消息数字 ID 无效")
	}
	return username, topicID, msgID, nil
}

// listSourceSenders 返回已索引候选聚合的发送人名单（#12）。
// 当前引擎无法可靠提供管理员名单，admins_supported 恒为 false，AdminsOnly 不会被自动放宽。
func (s *Server) listSourceSenders(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	src, err := s.db.Source(id)
	if err != nil || src.Deleted {
		fail(w, 404, errors.New("订阅源不存在"))
		return
	}
	items, err := s.db.CatalogSenders(s.wave2bAccountID(), id)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.CatalogSender{}
	}
	respond(w, M{"items": items, "admins_supported": false}, nil)
}

// wave2bAccountID 优先读取当前在线会话账号；离线时回退已绑定的 Telegram 账号 ID。
func (s *Server) wave2bAccountID() int64 {
	if id := s.extAccountID(); id != 0 {
		return id
	}
	if row, err := s.db.Setting("bound_telegram_user_id"); err == nil {
		if id, err := strconv.ParseInt(strings.TrimSpace(row.Value), 10, 64); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

// ensureMessageRawJSON 在引擎未提供原始 JSON（如 mock 模式）时按 ParseRawMessage 契约补齐快照。
func ensureMessageRawJSON(raw ruleengine.RawMessage, rawJSON string) string {
	if strings.TrimSpace(rawJSON) != "" {
		return rawJSON
	}
	var attrs []any
	if raw.Video {
		attrs = append(attrs, M{
			"_":        "documentAttributeVideo",
			"duration": raw.DurationSec,
			"w":        raw.Width,
			"h":        raw.Height,
			"rotation": raw.Rotation,
			"codec":    raw.CodecHint,
		})
	}
	if raw.Animated {
		attrs = append(attrs, M{"_": "documentAttributeAnimated"})
	}
	if raw.FileName != "" {
		attrs = append(attrs, M{"_": "documentAttributeFilename", "file_name": raw.FileName})
	}
	obj := M{
		"id":        raw.MsgID,
		"date":      raw.Date,
		"text":      raw.Caption,
		"file":      raw.FileName,
		"from_name": raw.SenderName,
		"media": M{
			"document": M{
				"id":         raw.DocumentID,
				"dc_id":      raw.DCID,
				"size":       raw.Size,
				"mime_type":  raw.MIMEType,
				"attributes": attrs,
			},
		},
	}
	if raw.GroupedID > 0 {
		obj["grouped_id"] = raw.GroupedID
	}
	if raw.EditDate > 0 {
		obj["edit_date"] = raw.EditDate
	}
	if raw.SenderID > 0 {
		switch raw.SenderKind {
		case "user":
			obj["from_id"] = M{"user_id": raw.SenderID}
		case "channel":
			obj["from_id"] = M{"channel_id": raw.SenderID}
		case "chat":
			obj["from_id"] = M{"chat_id": raw.SenderID}
		}
	}
	if raw.IsForwarded {
		obj["fwd_from"] = M{"from_name": "forwarded"}
	}
	if raw.TopicID > 0 || raw.ReplyToMsgID > 0 || raw.ReplyToTopID > 0 || raw.IsForumTopic {
		topID := raw.ReplyToTopID
		msgID := raw.ReplyToMsgID
		forum := raw.IsForumTopic
		if raw.TopicID > 0 {
			forum = true
			if topID == 0 {
				topID = raw.TopicID
			}
		}
		obj["reply_to"] = M{
			"reply_to_msg_id": msgID,
			"reply_to_top_id": topID,
			"forum_topic":     forum,
		}
	}
	body, _ := json.Marshal(obj)
	return string(body)
}

func (s *Server) getSourceAdPolicy(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	src, err := s.db.Source(id)
	if err != nil || src.Deleted {
		fail(w, 404, errors.New("订阅源不存在"))
		return
	}
	policy := ruleengine.DefaultAdPolicy()
	if strings.TrimSpace(src.AdPolicyJSON) != "" && src.AdPolicyJSON != "{}" {
		_ = json.Unmarshal([]byte(src.AdPolicyJSON), &policy)
	}
	respond(w, policy, nil)
}

func (s *Server) putSourceAdPolicy(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var in ruleengine.AdPolicy
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	policy, err := normalizeAdPolicy(in)
	if err != nil {
		fail(w, 400, err)
		return
	}
	body, err := json.Marshal(policy)
	if err != nil {
		fail(w, 400, err)
		return
	}
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		src, e := tx.Source(id)
		if e != nil || src.Deleted {
			return errors.New("订阅源不存在")
		}
		return tx.SetSourceAdPolicy(id, string(body))
	})
	if err != nil {
		if strings.Contains(err.Error(), "不存在") {
			fail(w, 404, err)
			return
		}
		fail(w, 400, err)
		return
	}
	s.poller.ReloadSources()
	respond(w, policy, nil)
}

// previewAdPolicy 试跑广告判定（#30）：只读评估，不写模板频次，也不污染跳过列表。
func (s *Server) previewAdPolicy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SourceID   int64                `json:"source_id"`
		Policy     *ruleengine.AdPolicy `json:"policy"`
		SampleSize int                  `json:"sample_size"`
	}
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	if in.SourceID < 1 {
		fail(w, 400, errors.New("来源编号无效"))
		return
	}
	src, err := s.db.Source(in.SourceID)
	if err != nil || src.Deleted {
		fail(w, 404, errors.New("订阅源不存在"))
		return
	}
	policy := ruleengine.DefaultAdPolicy()
	if strings.TrimSpace(src.AdPolicyJSON) != "" && src.AdPolicyJSON != "{}" {
		_ = json.Unmarshal([]byte(src.AdPolicyJSON), &policy)
	}
	if in.Policy != nil {
		policy, err = normalizeAdPolicy(*in.Policy)
		if err != nil {
			fail(w, 400, err)
			return
		}
	}
	sample := in.SampleSize
	if sample <= 0 {
		sample = 100
	}
	if sample > 500 {
		sample = 500
	}
	msgs, err := s.recentSourceMessages(r, src, sample)
	if err != nil {
		fail(w, 400, err)
		return
	}
	type previewItem struct {
		MsgID   int64    `json:"msg_id"`
		Title   string   `json:"title"`
		Score   int      `json:"score"`
		Reasons []string `json:"reasons"`
		Skip    string   `json:"skip_reason,omitempty"`
	}
	items := make([]previewItem, 0)
	flagged := 0
	for _, msg := range msgs {
		if !msg.Video && !strings.HasPrefix(strings.ToLower(msg.MIMEType), "video/") {
			continue
		}
		hash := ruleengine.AdTemplateHash(msg.Caption)
		day := time.Unix(msg.Date, 0).UTC().Format("2006-01-02")
		hits, _ := s.db.AdTemplateHits7d(src.AccountID, src.ID, day, hash)
		score, reasons, skip := ruleengine.EvaluateAd(msg.RawMessage, policy, int(hits+1))
		if score > 0 || skip != "" {
			flagged++
			items = append(items, previewItem{MsgID: msg.MsgID, Title: msg.DisplayTitle(), Score: score, Reasons: reasons, Skip: string(skip)})
		}
	}
	respond(w, M{"scanned": len(msgs), "flagged": flagged, "items": items}, nil)
}

// catalogSyncWindow 导出最近消息窗口，不推进订阅水位（#14）。
func (s *Server) catalogSyncWindow(ctx context.Context, ss *engine.Sessions, src store.Source, recent int64) ([]engine.Message, error) {
	latest, err := poller.Latest(ctx, ss, engine.Interactive, src)
	if err != nil || latest <= 0 {
		return nil, err
	}
	var out []engine.Message
	left := recent
	for hi := latest; hi > 0 && left > 0; hi -= 2000 {
		lo := max(1, hi-1999)
		msgs, err := poller.Window(ctx, ss, engine.Interactive, src, lo, hi)
		if err != nil {
			return nil, err
		}
		out = append(out, msgs...)
		left -= int64(len(msgs))
	}
	s.lastRPCAt.Store(time.Now().Unix())
	return out, nil
}

// indexCatalogMessages 将窗口内的视频候选写入目录表，返回入库条数。
func (s *Server) indexCatalogMessages(ctx context.Context, src store.Source, msgs []engine.Message) (int64, error) {
	s.mu.RLock()
	globalRouting := s.effectiveGlobalRouting()
	baseRule := s.settings.Rule
	s.mu.RUnlock()
	rule, err := baseRule.WithOverrides([]byte(src.FilterRulesJSON))
	if err != nil {
		return 0, err
	}
	srcRoute, err := ruleengine.ParseSourceRouting(src.RoutingRulesJSON)
	if err != nil {
		srcRoute = ruleengine.DefaultRoutingConfig()
	}
	eff := ruleengine.EffectiveRouting(srcRoute, globalRouting)
	scope := ruleengine.SourceScope{}
	if strings.TrimSpace(src.ScopeJSON) != "" {
		_ = json.Unmarshal([]byte(src.ScopeJSON), &scope)
	}
	ruleSum := sha256.Sum256([]byte(src.FilterRulesJSON + "|" + src.RoutingRulesJSON + "|" + src.ScopeJSON))
	ruleRev := hex.EncodeToString(ruleSum[:8])
	var indexed int64
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		indexed = 0
		for _, msg := range msgs {
			results := ruleengine.EvaluateGroup([]ruleengine.RawMessage{msg.RawMessage}, rule)
			if len(results) == 0 {
				continue
			}
			v := results[0]
			if v.SkipReason == ruleengine.SkipNotVideo {
				continue
			}
			decision := ruleengine.EvaluateRouting(v.RawMessage, nil, eff)
			skipReason := v.SkipReason
			if skipReason == "" && !scope.Empty() {
				skipReason = scope.EvaluateScope(v.RawMessage, false)
			}
			if skipReason == "" {
				skipReason = decision.SkipReason
			}
			item := store.CatalogItem{
				AccountID:      src.AccountID,
				SourceID:       src.ID,
				PeerKey:        src.PeerKey,
				MsgID:          v.MsgID,
				GroupedID:      v.GroupedID,
				MsgDate:        v.Date,
				SenderKind:     v.SenderKind,
				SenderID:       v.SenderID,
				TopicID:        v.TopicID,
				CaptionExcerpt: poller.ExcerptRunes(v.Caption, 300),
				TagsText:       catalogTagsText(v.Hashtags()),
				FileName:       v.FileName,
				Size:           v.Size,
				Duration:       v.DurationSec,
				Width:          int64(v.Width),
				Height:         int64(v.Height),
				Rotation:       int64(v.Rotation),
				CodecHint:      v.CodecHint,
				RawJSON:        ensureMessageRawJSON(v.RawMessage, msg.JSON),
				Revision:       poller.MessageRevision(v.RawMessage),
				ExpiresAt:      time.Now().Add(store.CatalogTTL).Unix(),
			}
			if err := tx.UpsertCatalogItem(&item); err != nil {
				return err
			}
			decBody, _ := json.Marshal(M{
				"skip_reason": string(skipReason),
				"matched":     skipReason == "",
				"rule_name":   decision.Primary.RuleName,
				"category":    decision.Primary.CategorySubdir,
				"tags":        decision.EffectiveTags,
			})
			if err := tx.SaveCatalogDecision(store.CatalogDecision{ItemID: item.ID, DecisionSourceID: src.ID, RuleRev: ruleRev, DecisionJSON: string(decBody)}); err != nil {
				return err
			}
			indexed++
		}
		return tx.PruneExpiredCatalog()
	})
	return indexed, err
}

func catalogTagsText(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	var b strings.Builder
	for _, tag := range tags {
		b.WriteString("#")
		b.WriteString(strings.ToLower(tag))
		b.WriteString(" ")
	}
	return b.String()
}

// syncCatalog 建立目录索引作业（#14）：后台导出最近窗口，不推进自动订阅水位。
func (s *Server) syncCatalog(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SourceIDs []int64 `json:"source_ids"`
		Recent    int64   `json:"recent"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			fail(w, 400, err)
			return
		}
	}
	s.mu.RLock()
	ss := s.sessions
	s.mu.RUnlock()
	if ss == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	account := ss.UserID()
	recent := in.Recent
	if recent <= 0 {
		recent = 200
	}
	if recent > 2000 {
		recent = 2000
	}
	sources, err := s.db.Sources()
	if err != nil {
		fail(w, 400, err)
		return
	}
	var targets []store.Source
	for _, src := range sources {
		if src.AccountID != account || !src.Enabled {
			continue
		}
		if len(in.SourceIDs) > 0 && !slices.Contains(in.SourceIDs, src.ID) {
			continue
		}
		targets = append(targets, src)
	}
	if len(in.SourceIDs) > 0 && len(targets) != len(in.SourceIDs) {
		fail(w, 400, errors.New("包含不存在或已停用的订阅源"))
		return
	}
	job := store.Job{AccountID: account, Kind: "catalog_sync", DedupeKey: "catalog_sync", State: "running"}
	payload, _ := json.Marshal(M{"source_ids": in.SourceIDs, "recent": recent})
	job.PayloadJSON = string(payload)
	if err := s.db.CreateJob(r.Context(), &job); err != nil {
		if errors.Is(err, store.ErrJobConflict) {
			fail(w, 409, errors.New("目录同步作业已在进行中"))
			return
		}
		fail(w, 400, err)
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx := s.ctx
		synced, indexed := 0, int64(0)
		for i, src := range targets {
			if ctx.Err() != nil {
				return
			}
			if cur, err := s.db.GetJob(job.ID); err != nil || cur.State == "cancelled" {
				return
			}
			msgs, err := s.catalogSyncWindow(ctx, ss, src, recent)
			if err != nil {
				_ = s.db.FailJob(ctx, job.ID, "export_failed", err.Error())
				return
			}
			n, err := s.indexCatalogMessages(ctx, src, msgs)
			if err != nil {
				_ = s.db.FailJob(ctx, job.ID, "index_failed", err.Error())
				return
			}
			synced++
			indexed += n
			_ = s.db.UpdateJobProgress(ctx, job.ID, int64((i+1)*100/max(1, len(targets))), strconv.FormatInt(src.ID, 10))
		}
		_ = s.db.CompleteJob(ctx, job.ID, M{"synced_sources": synced, "indexed_items": indexed})
	}()
	respond(w, M{"job_id": job.ID, "synced_sources": 0, "indexed_items": 0}, nil)
}

// catalogFilterFromQuery 解析目录浏览与搜索共用的筛选参数。
func catalogFilterFromQuery(r *http.Request, account int64) (store.CatalogFilter, error) {
	q := r.URL.Query()
	f := store.CatalogFilter{AccountID: account, Limit: 40}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			return f, errors.New("分页大小应在 1 至 200 之间")
		}
		f.Limit = n
	}
	if raw := q.Get("source_id"); raw != "" && raw != "0" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			return f, errors.New("来源编号无效")
		}
		f.SourceIDs = []int64{id}
	}
	if raw := strings.TrimSpace(q.Get("source_ids")); raw != "" {
		f.SourceIDs = nil
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id < 1 {
				return f, errors.New("来源编号列表无效")
			}
			if !slices.Contains(f.SourceIDs, id) {
				f.SourceIDs = append(f.SourceIDs, id)
			}
		}
	}
	status := q.Get("status")
	switch status {
	case "", "all", "downloaded", "undownloaded":
	default:
		return f, errors.New("入库状态筛选无效")
	}
	f.Status = status
	f.UndownloadedOnly = q.Get("undownloaded_only") == "true" || q.Get("undownloaded_only") == "1"
	var err error
	if f.MinSize, err = parseQueryInt(q.Get("min_size")); err != nil {
		return f, errors.New("最小体积无效")
	}
	if f.MaxSize, err = parseQueryInt(q.Get("max_size")); err != nil {
		return f, errors.New("最大体积无效")
	}
	if f.FromDate, err = parseQueryInt(q.Get("from_date")); err != nil {
		return f, errors.New("起始日期无效")
	}
	if f.ToDate, err = parseQueryInt(q.Get("to_date")); err != nil {
		return f, errors.New("结束日期无效")
	}
	if f.MinDuration, err = parseQueryFloat(q.Get("min_duration")); err != nil {
		return f, errors.New("最小时长无效")
	}
	if f.MaxDuration, err = parseQueryFloat(q.Get("max_duration")); err != nil {
		return f, errors.New("最大时长无效")
	}
	f.Tag = strings.TrimSpace(q.Get("tag"))
	if cursor := q.Get("cursor"); cursor != "" {
		dateStr, idStr, ok := strings.Cut(cursor, ":")
		if !ok {
			return f, errors.New("游标无效")
		}
		date, err1 := strconv.ParseInt(dateStr, 10, 64)
		id, err2 := strconv.ParseInt(idStr, 10, 64)
		if err1 != nil || err2 != nil || id < 1 {
			return f, errors.New("游标无效")
		}
		f.CursorDate, f.CursorID = date, id
	}
	return f, nil
}

func parseQueryInt(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, errors.New("数值无效")
	}
	return v, nil
}

func parseQueryFloat(raw string) (float64, error) {
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return 0, errors.New("数值无效")
	}
	return v, nil
}

// parseCatalogQuery 将搜索词拆分为引号短语、#标签与普通词；全部参数化 instr 匹配。
func parseCatalogQuery(raw string) (terms []string, tag string) {
	raw = strings.TrimSpace(raw)
	var rest strings.Builder
	i := 0
	runes := []rune(raw)
	for i < len(runes) {
		c := runes[i]
		if c == '"' || c == '\u201c' {
			end := i + 1
			for end < len(runes) && runes[end] != '"' && runes[end] != '\u201d' {
				end++
			}
			phrase := strings.TrimSpace(string(runes[i+1 : min(end, len(runes))]))
			if phrase != "" {
				terms = append(terms, phrase)
			}
			i = end + 1
			continue
		}
		rest.WriteRune(c)
		i++
	}
	for _, field := range strings.Fields(rest.String()) {
		if strings.HasPrefix(field, "#") && len([]rune(field)) > 1 {
			if tag == "" {
				tag = field
			} else {
				terms = append(terms, field)
			}
			continue
		}
		terms = append(terms, field)
	}
	return terms, tag
}

func catalogNextCursor(items []store.CatalogRow) string {
	if len(items) == 0 {
		return ""
	}
	last := items[len(items)-1]
	return fmt.Sprintf("%d:%d", last.MsgDate, last.ID)
}

func (s *Server) listCatalogItems(w http.ResponseWriter, r *http.Request) {
	account := s.wave2bAccountID()
	f, err := catalogFilterFromQuery(r, account)
	if err != nil {
		fail(w, 400, err)
		return
	}
	items, total, _, err := s.db.CatalogPage(f)
	if err != nil {
		fail(w, 400, err)
		return
	}
	indexed, _, err := s.db.CatalogCoverage(account)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.CatalogRow{}
	}
	respond(w, M{"items": items, "next_cursor": catalogNextCursor(items), "total": total, "indexed_sources": indexed}, nil)
}

func (s *Server) searchCatalog(w http.ResponseWriter, r *http.Request) {
	account := s.wave2bAccountID()
	f, err := catalogFilterFromQuery(r, account)
	if err != nil {
		fail(w, 400, err)
		return
	}
	terms, tag := parseCatalogQuery(r.URL.Query().Get("q"))
	f.Terms = terms
	if tag != "" {
		f.Tag = tag
	}
	items, total, _, err := s.db.CatalogPage(f)
	if err != nil {
		fail(w, 400, err)
		return
	}
	indexed, totalSources, err := s.db.CatalogCoverage(account)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.CatalogRow{}
	}
	// 当前 SQLite 构建的 trigram 分词不支持两字中文，统一使用参数化 instr 查询。
	respond(w, M{"items": items, "next_cursor": catalogNextCursor(items), "total": total,
		"coverage": M{"indexed_sources": indexed, "total_sources": totalSources, "fts_enabled": false}}, nil)
}

func (s *Server) clearCatalogCache(w http.ResponseWriter, r *http.Request) {
	var deleted int64
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		deleted, e = tx.DeleteCatalogCache(s.wave2bAccountID())
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.clearCatalogThumbCache()
	respond(w, M{"deleted": deleted}, nil)
}

func (s *Server) listSkips(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var sourceID int64
	if raw := q.Get("source_id"); raw != "" && raw != "0" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			fail(w, 400, errors.New("来源编号无效"))
			return
		}
		sourceID = id
	}
	limit, offset := pagination(r)
	items, total, err := s.db.SkipEventsPage(s.wave2bAccountID(), sourceID, strings.TrimSpace(q.Get("reason")), strings.TrimSpace(q.Get("q")), limit, offset)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.SkipEvent{}
	}
	respond(w, M{"items": items, "total": total}, nil)
}

func (s *Server) clearSkips(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var sourceID int64
	if raw := q.Get("source_id"); raw != "" && raw != "0" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			fail(w, 400, errors.New("来源编号无效"))
			return
		}
		sourceID = id
	}
	var deleted int64
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		deleted, e = tx.DeleteSkipEvents(s.wave2bAccountID(), sourceID, strings.TrimSpace(q.Get("reason")))
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.clearCatalogThumbCache()
	respond(w, M{"deleted": deleted}, nil)
}

// relaxableSkipReasons 是补下时允许一次性放宽的过滤原因；权限、去重与媒体身份不可放宽。
var relaxableSkipReasons = map[ruleengine.SkipReason]bool{
	ruleengine.SkipTooSmall:          true,
	ruleengine.SkipTooLarge:          true,
	ruleengine.SkipTooShort:          true,
	ruleengine.SkipTooLong:           true,
	ruleengine.SkipLowResolution:     true,
	ruleengine.SkipExcludedKeyword:   true,
	ruleengine.SkipExcludedRegex:     true,
	ruleengine.SkipMissingKeyword:    true,
	ruleengine.SkipOrientation:       true,
	ruleengine.SkipUnknownDimensions: true,
	ruleengine.SkipCodec:             true,
	ruleengine.SkipUnknownCodec:      true,
	ruleengine.SkipExtension:         true,
	ruleengine.SkipMissingExtension:  true,
	ruleengine.SkipTopicMismatch:     true,
	ruleengine.SkipSenderFiltered:    true,
	ruleengine.SkipAdFiltered:        true,
	ruleengine.SkipAdReview:          true,
	ruleengine.SkipExcludedTag:       true,
	ruleengine.SkipTagNotMatched:     true,
	ruleengine.SkipRuleSkipped:       true,
}

// retrySkip 重新评估并补下被跳过的视频（#28）：从真实对话重新导出原消息，按原判定来源重载规则。
func (s *Server) retrySkip(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var in struct {
		RelaxReasons []string `json:"relax_reasons"`
		RelaxFilters bool     `json:"relax_filters"`
		Force        bool     `json:"force"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			fail(w, 400, err)
			return
		}
	}
	ev, err := s.db.SkipEventByID(id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && ev.AccountID != s.wave2bAccountID() {
		fail(w, 404, errors.New("跳过记录不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.mu.RLock()
	ss := s.sessions
	globalRouting := s.effectiveGlobalRouting()
	baseRule := s.settings.Rule
	allowedRoots := slices.Clone(s.cfg.AllowedRoots)
	s.mu.RUnlock()
	if ss == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	src, err := s.db.Source(ev.SourceID)
	if err != nil || src.Deleted {
		fail(w, 404, errors.New("原订阅源不存在，请先重新添加"))
		return
	}
	relax := make(map[ruleengine.SkipReason]bool)
	for _, raw := range in.RelaxReasons {
		reason := ruleengine.SkipReason(strings.TrimSpace(raw))
		if !relaxableSkipReasons[reason] {
			fail(w, 400, fmt.Errorf("原因 %s 不允许放宽", raw))
			return
		}
		relax[reason] = true
	}
	if in.RelaxFilters {
		for reason := range relaxableSkipReasons {
			relax[reason] = true
		}
	}
	if in.Force {
		relax[ruleengine.SkipReason(ev.Reason)] = true
	}
	msgs, err := poller.Window(r.Context(), ss, engine.Interactive, src, ev.MsgID, ev.MsgID)
	if err != nil {
		fail(w, 409, fmt.Errorf("无法重新导出原消息：%w", err))
		return
	}
	var msg *engine.Message
	for i := range msgs {
		if msgs[i].MsgID == ev.MsgID {
			msg = &msgs[i]
			break
		}
	}
	if msg == nil {
		fail(w, 410, errors.New("原消息已不存在或无法访问"))
		return
	}
	rule, err := baseRule.WithOverrides([]byte(src.FilterRulesJSON))
	if err != nil {
		fail(w, 400, err)
		return
	}
	results := ruleengine.EvaluateGroup([]ruleengine.RawMessage{msg.RawMessage}, rule)
	if len(results) == 0 {
		fail(w, 400, errors.New("消息解析失败"))
		return
	}
	v := results[0]
	if v.SkipReason == ruleengine.SkipNotVideo {
		fail(w, 409, errors.New("该消息不是视频，无法补下"))
		return
	}
	if v.SkipReason != "" && !relax[v.SkipReason] {
		fail(w, 409, fmt.Errorf("仍被规则 %s 拦截，可勾选放宽后重试", v.SkipReason))
		return
	}
	scope := ruleengine.SourceScope{}
	if strings.TrimSpace(src.ScopeJSON) != "" {
		_ = json.Unmarshal([]byte(src.ScopeJSON), &scope)
	}
	if !scope.Empty() {
		if reason := scope.EvaluateScope(v.RawMessage, false); reason != "" && !relax[reason] {
			fail(w, 409, fmt.Errorf("仍被订阅范围 %s 拦截", reason))
			return
		}
	}
	srcRoute, err := ruleengine.ParseSourceRouting(src.RoutingRulesJSON)
	if err != nil {
		srcRoute = ruleengine.DefaultRoutingConfig()
	}
	eff := ruleengine.EffectiveRouting(srcRoute, globalRouting)
	dec := ruleengine.EvaluateRouting(v.RawMessage, nil, eff)
	if dec.SkipReason != "" && !relax[dec.SkipReason] {
		fail(w, 409, fmt.Errorf("仍被路由规则 %s 拦截", dec.SkipReason))
		return
	}
	task := poller.TaskFromDecision(src, v, msg.JSON, dec, allowedRoots)
	var taskID int64
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		id, e := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: task, ForceRedownload: in.Force})
		if e != nil {
			return e
		}
		taskID = id
		return tx.DeleteSkipEventByID(ev.ID)
	})
	if errors.Is(err, store.ErrDuplicate) {
		fail(w, 409, err)
		return
	}
	if err != nil {
		fail(w, 409, err)
		return
	}
	if counts, e := s.db.TaskCounts(); e == nil {
		s.hub.broadcast("task_status", M{"counts": counts})
	}
	respond(w, M{"ok": true, "task_id": taskID}, nil)
}

// selectionPlanPayload 是计划构建参数与状态摘要。
type selectionPlanPayload struct {
	SourceID   int64   `json:"source_id"`
	Mode       string  `json:"mode"`
	FromID     int64   `json:"from_id,omitempty"`
	ToID       int64   `json:"to_id,omitempty"`
	FromDate   int64   `json:"from_date,omitempty"`
	ToDate     int64   `json:"to_date,omitempty"`
	Recent     int64   `json:"recent,omitempty"`
	CatalogIDs []int64 `json:"catalog_item_ids,omitempty"`
	State      string  `json:"state"`
	Scanned    int64   `json:"scanned"`
	TotalItems int64   `json:"total_items"`
	Matched    int64   `json:"matched_items"`
	FromBound  int64   `json:"from_bound,omitempty"`
	UpperBound int64   `json:"upper_bound,omitempty"`
}

// selectionItemPayload 是单个计划条目的完整判定快照。
type selectionItemPayload struct {
	MsgID       int64                      `json:"msg_id"`
	GroupedID   int64                      `json:"grouped_id"`
	PartIndex   int                        `json:"part_index"`
	PartTotal   int                        `json:"part_total"`
	Title       string                     `json:"title"`
	FileName    string                     `json:"file_name"`
	Size        int64                      `json:"size"`
	DurationSec float64                    `json:"duration_sec"`
	Width       int                        `json:"width"`
	Height      int                        `json:"height"`
	MsgDate     int64                      `json:"msg_date"`
	PeerKey     string                     `json:"peer_key"`
	SourceID    int64                      `json:"source_id"`
	CatalogID   int64                      `json:"catalog_item_id,omitempty"`
	SkipReason  string                     `json:"skip_reason,omitempty"`
	AdScore     int                        `json:"ad_score,omitempty"`
	AdReasons   []string                   `json:"ad_reasons,omitempty"`
	Downloaded  bool                       `json:"downloaded"`
	TaskID      int64                      `json:"task_id,omitempty"`
	TargetDir   string                     `json:"target_dir,omitempty"`
	Category    string                     `json:"category,omitempty"`
	MediaMode   string                     `json:"media_mode,omitempty"`
	RuleName    string                     `json:"rule_name,omitempty"`
	Tags        []string                   `json:"tags,omitempty"`
	RawJSON     string                     `json:"raw_json,omitempty"`
}

type selectionPlanItemView struct {
	ID          string   `json:"id"`
	Version     string   `json:"version"`
	Decision    string   `json:"decision"`
	Selected    bool     `json:"selected"`
	Result      string   `json:"result,omitempty"`
	TaskID      int64    `json:"task_id,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	MsgID       int64    `json:"msg_id"`
	GroupedID   int64    `json:"grouped_id"`
	PartIndex   int      `json:"part_index"`
	PartTotal   int      `json:"part_total"`
	Title       string   `json:"title"`
	FileName    string   `json:"file_name"`
	Size        int64    `json:"size"`
	DurationSec float64  `json:"duration_sec"`
	Width       int      `json:"width"`
	Height      int      `json:"height"`
	MsgDate     int64    `json:"msg_date"`
	SourceID    int64    `json:"source_id"`
	SourceTitle string   `json:"source_title,omitempty"`
	CatalogID   int64    `json:"catalog_item_id,omitempty"`
	SkipReason  string   `json:"skip_reason,omitempty"`
	AdScore     int      `json:"ad_score,omitempty"`
	AdReasons   []string `json:"ad_reasons,omitempty"`
	Downloaded  bool     `json:"downloaded"`
	ActiveTask  int64    `json:"active_task_id,omitempty"`
	TargetDir   string   `json:"target_dir,omitempty"`
	Category    string   `json:"category,omitempty"`
	RuleName    string   `json:"rule_name,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

func selectionItemView(item store.PlanItem, titles map[int64]string) selectionPlanItemView {
	var p selectionItemPayload
	_ = json.Unmarshal([]byte(item.PayloadJSON), &p)
	return selectionPlanItemView{
		ID: item.ItemKey, Version: item.Version, Decision: item.Decision, Selected: item.Selected,
		Result: item.Result, TaskID: item.TaskID, Reason: item.Reason,
		MsgID: p.MsgID, GroupedID: p.GroupedID, PartIndex: p.PartIndex, PartTotal: p.PartTotal,
		Title: p.Title, FileName: p.FileName, Size: p.Size, DurationSec: p.DurationSec,
		Width: p.Width, Height: p.Height, MsgDate: p.MsgDate, SourceID: p.SourceID,
		SourceTitle: titles[p.SourceID], CatalogID: p.CatalogID, SkipReason: p.SkipReason,
		AdScore: p.AdScore, AdReasons: p.AdReasons, Downloaded: p.Downloaded, ActiveTask: p.TaskID,
		TargetDir: p.TargetDir, Category: p.Category, RuleName: p.RuleName, Tags: p.Tags,
	}
}

func (s *Server) sourceTitles() map[int64]string {
	out := make(map[int64]string)
	if sources, err := s.db.AllSources(); err == nil {
		for _, src := range sources {
			out[src.ID] = src.Title
		}
	}
	return out
}

func (s *Server) loadSelectionPlan(w http.ResponseWriter, r *http.Request) (store.Plan, selectionPlanPayload, bool) {
	plan, err := s.db.GetPlan(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) || err == nil && (plan.AccountID != s.wave2bAccountID() || plan.Kind != "selection") {
		fail(w, 404, errors.New("选择计划不存在"))
		return plan, selectionPlanPayload{}, false
	}
	if err != nil {
		fail(w, 400, err)
		return plan, selectionPlanPayload{}, false
	}
	var payload selectionPlanPayload
	_ = json.Unmarshal([]byte(plan.PayloadJSON), &payload)
	return plan, payload, true
}

// createSelectionPlan 冻结消息上界并构建完整候选明细（#07），不做采样截断。
func (s *Server) createSelectionPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SourceID       int64   `json:"source_id"`
		Mode           string  `json:"mode"`
		FromID         int64   `json:"from_id"`
		ToID           int64   `json:"to_id"`
		FromDate       int64   `json:"from_date"`
		ToDate         int64   `json:"to_date"`
		Recent         int64   `json:"recent"`
		CatalogItemIDs []int64 `json:"catalog_item_ids"`
	}
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	account := s.extAccountID()
	if account == 0 {
		fail(w, 409, engine.ErrOffline)
		return
	}
	payload := selectionPlanPayload{SourceID: in.SourceID, Mode: in.Mode, FromID: in.FromID, ToID: in.ToID,
		FromDate: in.FromDate, ToDate: in.ToDate, Recent: in.Recent, CatalogIDs: in.CatalogItemIDs, State: "building"}
	switch in.Mode {
	case "catalog":
		if len(in.CatalogItemIDs) == 0 {
			fail(w, 400, errors.New("目录模式必须提供 catalog_item_ids"))
			return
		}
		if len(in.CatalogItemIDs) > 5000 {
			fail(w, 400, errors.New("单次目录选择不能超过 5000 项"))
			return
		}
	case "recent_n", "msg_id_range", "date_range", "all":
		if in.SourceID < 1 {
			fail(w, 400, errors.New("来源编号无效"))
			return
		}
		src, err := s.db.Source(in.SourceID)
		if err != nil || src.Deleted || src.AccountID != account {
			fail(w, 404, errors.New("订阅源不存在"))
			return
		}
	default:
		fail(w, 400, errors.New("选择模式无效"))
		return
	}
	body, _ := json.Marshal(payload)
	plan := store.Plan{AccountID: account, Kind: "selection", PayloadJSON: string(body)}
	if err := s.db.CreatePlan(r.Context(), &plan, nil); err != nil {
		fail(w, 400, err)
		return
	}
	job := store.Job{AccountID: account, Kind: "selection_plan", State: "running"}
	jobPayload, _ := json.Marshal(M{"plan_id": plan.ID})
	job.PayloadJSON = string(jobPayload)
	if err := s.db.CreateJob(r.Context(), &job); err != nil {
		fail(w, 400, err)
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.buildSelectionPlan(plan.ID, job.ID, payload)
	}()
	respond(w, M{"job_id": job.ID, "plan_id": plan.ID, "revision": plan.Revision, "state": "building", "total_items": 0, "matched_items": 0}, nil)
}

const selectionPlanMaxItems = 20000

// buildSelectionPlan 后台遍历全部窗口或目录候选，写入计划条目。
func (s *Server) buildSelectionPlan(planID, jobID string, payload selectionPlanPayload) {
	ctx := s.ctx
	failBuild := func(code string, err error) {
		_ = s.db.FailJob(ctx, jobID, code, err.Error())
		payload.State = "failed"
		if body, e := json.Marshal(payload); e == nil {
			_ = s.db.Write(ctx, func(tx *store.Tx) error { return tx.SetPlanPayload(planID, string(body)) })
		}
	}
	var items []store.PlanItem
	var scanned int64
	appendItem := func(p selectionItemPayload) {
		decision := "matched"
		if p.SkipReason != "" {
			decision = "skipped"
		}
		version := ""
		if raw, err := ruleengine.ParseRawMessage([]byte(p.RawJSON)); err == nil {
			version = poller.MessageRevision(raw)
		}
		body, _ := json.Marshal(p)
		items = append(items, store.PlanItem{
			ItemKey:     fmt.Sprintf("%020d:%020d", p.MsgID, p.PartIndex),
			Version:     version,
			Decision:    decision,
			PayloadJSON: string(body),
		})
	}
	if payload.Mode == "catalog" {
		candidates, err := s.db.CatalogItemsByIDs(s.wave2bAccountID(), payload.CatalogIDs)
		if err != nil {
			failBuild("catalog_read", err)
			return
		}
		if len(candidates) != len(payload.CatalogIDs) {
			failBuild("catalog_missing", errors.New("部分目录候选不存在或已过期"))
			return
		}
		for _, cand := range candidates {
			if ctx.Err() != nil {
				return
			}
			raw, err := ruleengine.ParseRawMessage([]byte(cand.RawJSON))
			if err != nil {
				continue
			}
			src, err := s.db.Source(cand.SourceID)
			if err != nil || src.Deleted {
				continue
			}
			p, err := s.evaluateSelectionCandidate(src, raw, cand.RawJSON)
			if err != nil {
				continue
			}
			p.CatalogID = cand.ID
			scanned++
			appendItem(p)
		}
	} else {
		s.mu.RLock()
		sc := s.scanner
		s.mu.RUnlock()
		if sc == nil {
			failBuild("offline", engine.ErrOffline)
			return
		}
		src, err := s.db.Source(payload.SourceID)
		if err != nil {
			failBuild("source", err)
			return
		}
		excludedIDs, err := s.db.RetentionExclusionsFor(src.AccountID, src.PeerKey)
		if err != nil {
			failBuild("exclusions", err)
			return
		}
		excluded := make(map[int64]bool, len(excludedIDs))
		for _, id := range excludedIDs {
			excluded[id] = true
		}
		truncated := false
		preview, err := sc.DetailScan(ctx, scanner.Request{
			SourceID: payload.SourceID, Mode: payload.Mode,
			FromID: payload.FromID, ToID: payload.ToID,
			FromDate: payload.FromDate, ToDate: payload.ToDate, Recent: payload.Recent,
		}, excluded, func(item poller.CollectItem) bool {
			if len(items) >= selectionPlanMaxItems {
				truncated = true
				return false
			}
			scanned++
			p := s.selectionPayloadFromCollect(src, item)
			appendItem(p)
			return true
		})
		if err != nil {
			failBuild("scan", err)
			return
		}
		payload.FromBound, payload.UpperBound = preview.FromID, preview.UpperBoundMsgID
		if truncated {
			payload.State = "ready"
		}
	}
	matched := int64(0)
	for _, item := range items {
		if item.Decision == "matched" {
			matched++
		}
	}
	payload.State = "ready"
	payload.Scanned = scanned
	payload.TotalItems = int64(len(items))
	payload.Matched = matched
	body, _ := json.Marshal(payload)
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SavePlanItems(planID, items); e != nil {
			return e
		}
		return tx.SetPlanPayload(planID, string(body))
	})
	if err != nil {
		failBuild("persist", err)
		return
	}
	_ = s.db.CompleteJob(ctx, jobID, M{"plan_id": planID, "total_items": payload.TotalItems, "matched_items": matched, "scanned": scanned})
}

// evaluateSelectionCandidate 对目录候选按当前订阅规则重新判定。
func (s *Server) evaluateSelectionCandidate(src store.Source, raw ruleengine.RawMessage, rawJSON string) (selectionItemPayload, error) {
	s.mu.RLock()
	baseRule := s.settings.Rule
	globalRouting := s.effectiveGlobalRouting()
	s.mu.RUnlock()
	rule, err := baseRule.WithOverrides([]byte(src.FilterRulesJSON))
	if err != nil {
		return selectionItemPayload{}, err
	}
	results := ruleengine.EvaluateGroup([]ruleengine.RawMessage{raw}, rule)
	if len(results) == 0 {
		return selectionItemPayload{}, errors.New("消息解析失败")
	}
	v := results[0]
	item := poller.CollectItem{Result: v, RawJSON: rawJSON, SkipReason: v.SkipReason}
	if v.SkipReason == "" {
		scope := ruleengine.SourceScope{}
		if strings.TrimSpace(src.ScopeJSON) != "" {
			_ = json.Unmarshal([]byte(src.ScopeJSON), &scope)
		}
		if !scope.Empty() {
			item.SkipReason = scope.EvaluateScope(v.RawMessage, false)
		}
	}
	if item.SkipReason == "" {
		srcRoute, err := ruleengine.ParseSourceRouting(src.RoutingRulesJSON)
		if err != nil {
			srcRoute = ruleengine.DefaultRoutingConfig()
		}
		eff := ruleengine.EffectiveRouting(srcRoute, globalRouting)
		item.Decision = ruleengine.EvaluateRouting(v.RawMessage, nil, eff)
		item.SkipReason = item.Decision.SkipReason
	}
	return s.selectionPayloadFromCollect(src, item), nil
}

func (s *Server) selectionPayloadFromCollect(src store.Source, item poller.CollectItem) selectionItemPayload {
	v := item.Result
	p := selectionItemPayload{
		MsgID: v.MsgID, GroupedID: v.GroupedID, PartIndex: v.PartIndex, PartTotal: v.PartTotal,
		Title: v.DisplayTitle(), FileName: v.FileName, Size: v.Size, DurationSec: v.DurationSec,
		Width: v.Width, Height: v.Height, MsgDate: v.Date, PeerKey: src.PeerKey, SourceID: src.ID,
		SkipReason: string(item.SkipReason), AdScore: item.AdScore, AdReasons: item.AdReasons,
		RawJSON: ensureMessageRawJSON(v.RawMessage, item.RawJSON),
	}
	if item.SkipReason == "" {
		p.TargetDir = firstStr(item.Decision.Primary.TargetDir, src.TargetDir)
		p.Category = item.Decision.Primary.CategorySubdir
		p.MediaMode = firstStr(item.Decision.Primary.MediaMode, src.MediaMode)
		p.RuleName = item.Decision.Primary.RuleName
		p.Tags = item.Decision.EffectiveTags
	}
	p.Downloaded, _ = s.db.MessageDownloaded(src.AccountID, src.PeerKey, v.MsgID)
	p.TaskID, _ = s.db.ActiveTaskIDForMessage(src.AccountID, src.PeerKey, v.MsgID)
	return p
}

func (s *Server) getSelectionPlan(w http.ResponseWriter, r *http.Request) {
	plan, payload, ok := s.loadSelectionPlan(w, r)
	if !ok {
		return
	}
	total, matched, selected, err := s.db.PlanCounts(plan.ID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"plan_id": plan.ID, "revision": plan.Revision, "state": payload.State,
		"scanned": payload.Scanned, "total_items": total, "matched_items": matched,
		"selected_count": selected, "expires_at": plan.ExpiresAt,
		"from_id": payload.FromBound, "upper_bound_msg_id": payload.UpperBound}, nil)
}

func (s *Server) listSelectionPlanItems(w http.ResponseWriter, r *http.Request) {
	plan, _, ok := s.loadSelectionPlan(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	filter := q.Get("filter")
	switch filter {
	case "", "all", "matched", "skipped", "selected":
	default:
		fail(w, 400, errors.New("条目筛选无效"))
		return
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			fail(w, 400, errors.New("分页大小应在 1 至 200 之间"))
			return
		}
		limit = n
	}
	items, total, err := s.db.PlanItemsPage(plan.ID, filter, q.Get("cursor"), limit)
	if err != nil {
		fail(w, 400, err)
		return
	}
	titles := s.sourceTitles()
	views := make([]selectionPlanItemView, 0, len(items))
	for _, item := range items {
		views = append(views, selectionItemView(item, titles))
	}
	next := ""
	if len(items) == limit {
		next = items[len(items)-1].ItemKey
	}
	respond(w, M{"items": views, "next_cursor": next, "total": total}, nil)
}

// selectSelectionPlan 支持跨页勾选、全选匹配与反选，并推进计划版本。
func (s *Server) selectSelectionPlan(w http.ResponseWriter, r *http.Request) {
	plan, _, ok := s.loadSelectionPlan(w, r)
	if !ok {
		return
	}
	if plan.ExpiresAt <= time.Now().Unix() {
		fail(w, 410, store.ErrPlanExpired)
		return
	}
	var in struct {
		ItemIDs          []string `json:"item_ids"`
		SelectAllMatched bool     `json:"select_all_matched"`
		Invert           bool     `json:"invert"`
		Selected         *bool    `json:"selected"`
	}
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	selected := true
	if in.Selected != nil {
		selected = *in.Selected
	}
	if !in.SelectAllMatched && !in.Invert && len(in.ItemIDs) == 0 {
		fail(w, 400, errors.New("请提供条目、全选匹配或反选操作"))
		return
	}
	var revision, count int64
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		cur, e := tx.GetPlan(plan.ID)
		if e != nil {
			return e
		}
		if cur.ExpiresAt <= time.Now().Unix() {
			return store.ErrPlanExpired
		}
		if in.Invert {
			if e := tx.InvertPlanSelection(plan.ID); e != nil {
				return e
			}
		}
		if in.SelectAllMatched {
			if e := tx.SelectPlanMatched(plan.ID, selected); e != nil {
				return e
			}
		}
		if len(in.ItemIDs) > 0 {
			if e := tx.SetPlanItemsSelected(plan.ID, in.ItemIDs, selected); e != nil {
				return e
			}
		}
		if e := tx.BumpPlanRevision(plan.ID); e != nil {
			return e
		}
		updated, e := tx.GetPlan(plan.ID)
		if e != nil {
			return e
		}
		revision = updated.Revision
		_, _, count, e = tx.PlanCounts(plan.ID)
		return e
	})
	if errors.Is(err, store.ErrPlanExpired) {
		fail(w, 410, err)
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"revision": revision, "selected_count": count}, nil)
}

type selectionCommitInput struct {
	RequestID    string   `json:"request_id"`
	Revision     int64    `json:"revision"`
	ItemIDs      []string `json:"item_ids"`
	RelaxFilters bool     `json:"relax_filters"`
}

type selectionCommitItem struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	TaskID int64  `json:"task_id,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// commitSelectionPlan 幂等提交勾选项（#07）：在线重取校验版本，未勾选项零入队、零跳过记录。
func (s *Server) commitSelectionPlan(w http.ResponseWriter, r *http.Request) {
	plan, _, ok := s.loadSelectionPlan(w, r)
	if !ok {
		return
	}
	var in selectionCommitInput
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	if strings.TrimSpace(in.RequestID) == "" || in.Revision <= 0 {
		fail(w, 400, errors.New("request_id 与 revision 必填"))
		return
	}
	s.mu.RLock()
	ss := s.sessions
	globalRouting := s.effectiveGlobalRouting()
	baseRule := s.settings.Rule
	allowedRoots := slices.Clone(s.cfg.AllowedRoots)
	s.mu.RUnlock()
	account := s.wave2bAccountID()
	// 在线时先重取所选项校验消息版本；离线时按快照提交并标记无法复核。
	type verified struct {
		item    store.PlanItem
		payload selectionItemPayload
		msg     *engine.Message
		stale   bool
		reason  string
	}
	var selected []store.PlanItem
	var err error
	if len(in.ItemIDs) > 0 {
		for _, key := range in.ItemIDs {
			item, e := s.db.PlanItemByKey(plan.ID, key)
			if e != nil {
				fail(w, 400, fmt.Errorf("条目 %s 不存在", key))
				return
			}
			selected = append(selected, item)
		}
	} else {
		selected, err = s.db.SelectedPlanItems(plan.ID)
		if err != nil {
			fail(w, 400, err)
			return
		}
	}
	checks := make([]verified, 0, len(selected))
	for _, item := range selected {
		var p selectionItemPayload
		if json.Unmarshal([]byte(item.PayloadJSON), &p) != nil {
			checks = append(checks, verified{item: item, stale: true, reason: "payload_invalid"})
			continue
		}
		v := verified{item: item, payload: p}
		if strings.TrimSpace(p.RawJSON) == "" {
			v.stale, v.reason = true, "payload_invalid"
		} else if ss != nil {
			src, e := s.db.Source(p.SourceID)
			if e != nil || src.Deleted {
				v.stale, v.reason = true, "source_missing"
			} else if msgs, e := poller.Window(r.Context(), ss, engine.Interactive, src, p.MsgID, p.MsgID); e != nil {
				v.stale, v.reason = true, "message_unreachable"
			} else {
				for i := range msgs {
					if msgs[i].MsgID == p.MsgID {
						v.msg = &msgs[i]
						break
					}
				}
				if v.msg == nil {
					v.stale, v.reason = true, "message_deleted"
				} else if poller.MessageRevision(v.msg.RawMessage) != item.Version {
					v.stale, v.reason = true, "message_edited"
				}
			}
		}
		checks = append(checks, v)
	}
	resp, err := s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: account, Kind: "selection", RequestID: in.RequestID,
		RequestHash: hashRequestOrPanic(M{"plan_id": plan.ID, "in": in}), PlanID: plan.ID, Revision: in.Revision,
	}, func(tx *store.Tx) (any, error) {
		out := M{"added": int64(0), "duplicate": int64(0), "stale": int64(0), "items": []selectionCommitItem{}}
		appendResult := func(key, result string, taskID int64, reason string) {
			out["items"] = append(out["items"].([]selectionCommitItem), selectionCommitItem{ID: key, Result: result, TaskID: taskID, Reason: reason})
			_ = tx.UpdatePlanItemResult(plan.ID, key, result, taskID, reason)
		}
		for _, check := range checks {
			key := check.item.ItemKey
			if check.stale {
				out["stale"] = out["stale"].(int64) + 1
				appendResult(key, "stale", 0, check.reason)
				continue
			}
			src, e := tx.Source(check.payload.SourceID)
			if e != nil || src.Deleted {
				out["stale"] = out["stale"].(int64) + 1
				appendResult(key, "stale", 0, "source_missing")
				continue
			}
			rule, e := baseRule.WithOverrides([]byte(src.FilterRulesJSON))
			if e != nil {
				appendResult(key, "failed", 0, redact.RedactString(e.Error()))
				continue
			}
			rawJSON := check.payload.RawJSON
			raw, e := ruleengine.ParseRawMessage([]byte(rawJSON))
			if check.msg != nil {
				rawJSON = ensureMessageRawJSON(check.msg.RawMessage, check.msg.JSON)
				raw, e = check.msg.RawMessage, nil
			}
			if e != nil {
				appendResult(key, "failed", 0, "payload_invalid")
				continue
			}
			results := ruleengine.EvaluateGroup([]ruleengine.RawMessage{raw}, rule)
			if len(results) == 0 {
				appendResult(key, "failed", 0, "payload_invalid")
				continue
			}
			ruleResult := results[0]
			if ruleResult.SkipReason == ruleengine.SkipNotVideo {
				out["stale"] = out["stale"].(int64) + 1
				appendResult(key, "stale", 0, "not_video")
				continue
			}
			if ruleResult.SkipReason != "" && !in.RelaxFilters {
				out["stale"] = out["stale"].(int64) + 1
				appendResult(key, "stale", 0, string(ruleResult.SkipReason))
				continue
			}
			srcRoute, e := ruleengine.ParseSourceRouting(src.RoutingRulesJSON)
			if e != nil {
				srcRoute = ruleengine.DefaultRoutingConfig()
			}
			eff := ruleengine.EffectiveRouting(srcRoute, globalRouting)
			dec := ruleengine.EvaluateRouting(ruleResult.RawMessage, nil, eff)
			if dec.SkipReason != "" && !in.RelaxFilters {
				out["stale"] = out["stale"].(int64) + 1
				appendResult(key, "stale", 0, string(dec.SkipReason))
				continue
			}
			task := poller.TaskFromDecision(src, ruleResult, rawJSON, dec, allowedRoots)
			task.IntakeID = "plan:" + plan.ID
			id, e := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: task})
			if errors.Is(e, store.ErrDuplicate) {
				out["duplicate"] = out["duplicate"].(int64) + 1
				appendResult(key, "duplicate", 0, "")
				continue
			}
			if e != nil {
				appendResult(key, "failed", 0, redact.RedactString(e.Error()))
				continue
			}
			out["added"] = out["added"].(int64) + 1
			appendResult(key, "added", id, "")
		}
		return out, nil
	})
	switch {
	case errors.Is(err, store.ErrPlanExpired):
		fail(w, 410, err)
		return
	case errors.Is(err, store.ErrPlanConflict), errors.Is(err, store.ErrPlanRevision):
		fail(w, 409, err)
		return
	case err != nil:
		fail(w, 400, err)
		return
	}
	if counts, e := s.db.TaskCounts(); e == nil {
		s.hub.broadcast("task_status", M{"counts": counts})
	}
	respondRaw(w, resp)
}

// wireSavedCommandHook 将收藏夹指令执行器按 Store 登记，轮询器重建后仍有效（#17）。
func (s *Server) wireSavedCommandHook() {
	store.SetSavedCommandHook(s.db, func(cmd string, msgID int64) {
		s.executeSavedCommand(cmd, msgID)
	})
	s.mu.RLock()
	p := s.poller
	s.mu.RUnlock()
	if p != nil {
		p.OnSavedCommand = func(cmd string, msgID int64) { s.executeSavedCommand(cmd, msgID) }
	}
}

// executeSavedCommand 幂等执行已落回执的指令，并把结果写回管理台与通知通道。
func (s *Server) executeSavedCommand(cmd string, msgID int64) {
	action := poller.SavedCommandAction(cmd)
	if action == "" {
		return
	}
	account := s.wave2bAccountID()
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	var result M
	switch action {
	case "pause":
		if err := s.setDownloadPaused(ctx, true, false, 0); err != nil {
			result = M{"ok": false, "error": err.Error()}
		} else {
			result = M{"ok": true, "paused": true}
		}
	case "resume":
		if err := s.setDownloadPaused(ctx, false, false, 0); err != nil {
			result = M{"ok": false, "error": err.Error()}
		} else {
			result = M{"ok": true, "paused": false}
		}
	case "status":
		counts, err := s.db.TaskCounts()
		if err != nil {
			result = M{"ok": false, "error": err.Error()}
		} else {
			result = M{"ok": true, "counts": counts, "download_paused": s.paused.Load(), "speed_bps": s.speed.Load()}
		}
	}
	body, _ := json.Marshal(result)
	externalID := fmt.Sprintf("%s:%d", engine.FormatPeerKey("saved", account), msgID)
	_ = s.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.RecordCommandReceiptOnce(store.CommandReceipt{
			Channel:    "saved",
			ExternalID: externalID,
			AccountID:  account,
			Action:     action,
			ResultJSON: string(body),
		}); err != nil {
			return err
		}
		return tx.UpdateCommandReceiptResult("saved", externalID, string(body))
	})
	s.hub.broadcast("saved_command", M{"cmd": cmd, "msg_id": msgID, "result": result})
	if s.notifier != nil {
		title := "TG 视频下载器 · 收藏夹指令 " + cmd
		detail := string(body)
		if ok, _ := result["ok"].(bool); ok {
			switch action {
			case "pause":
				detail = "已暂停下载领取。"
			case "resume":
				detail = "已恢复下载领取。"
			case "status":
				detail = fmt.Sprintf("队列状态：%s", string(body))
			}
		}
		s.notifier.NotifyAlert("saved_command", title, detail, 0)
	}
}
