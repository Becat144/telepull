// Package server 提供 Wave 2B-2 的订阅源高级能力接口（#13 评论视频、#16 编辑追踪、#19 批量订阅、#20 失效检测、#29 规则模板）。
package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// wave2b2SettingJSON 读取 JSON 应用设置；缺失或损坏时保留传入的默认值。
func wave2b2SettingJSON(s *Server, key string, value any) error {
	raw, err := s.db.AppSetting(key)
	if err != nil || strings.TrimSpace(raw) == "" {
		return err
	}
	_ = json.Unmarshal([]byte(raw), value)
	return nil
}

func wave2b2JSON(value any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func wave2b2Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum)
}

func wave2b2Normalize(caption string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(caption)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// wave2b2Revision 生成排除浏览量等易变值的消息版本摘要。
func wave2b2Revision(caption string, documentID, size, groupedID int64) string {
	return wave2b2Hash([]byte(fmt.Sprintf("%s|%d|%d|%d", wave2b2Normalize(caption), documentID, size, groupedID)))
}

// wave2b2OptionalDecode 允许空正文的 POST 使用默认参数。
func wave2b2OptionalDecode(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength == 0 {
		return true
	}
	if err := decode(r, v); err != nil {
		fail(w, 400, err)
		return false
	}
	return true
}

// wave2b2PlanError 把计划提交错误映射为契约要求的 HTTP 状态码。
func wave2b2PlanError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrPlanExpired):
		fail(w, 410, err)
	case errors.Is(err, store.ErrPlanConflict), errors.Is(err, store.ErrPlanRevision):
		fail(w, 409, err)
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, errors.New("记录不存在"))
	default:
		fail(w, 400, err)
	}
}

// wave2b2EnsureBotWorker 在登录绑定后恢复已启用的 Bot 长轮询（幂等）。
func (s *Server) wave2b2EnsureBotWorker() {
	if s.botRunning() {
		return
	}
	cfg, err := s.botConfigSnapshot()
	if err != nil || !cfg.Enabled || cfg.Token == "" || len(cfg.AllowedUserIDs) == 0 || cfg.WebhookConflict {
		return
	}
	token, err := s.botTokenPlain(cfg.Token)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	worker := &waveBotWorker{server: s, cfg: cfg, token: token, botID: strings.SplitN(token, ":", 2)[0],
		ctx: ctx, cancel: cancel, tickets: map[string]botTicket{}, done: make(chan struct{})}
	if _, loaded := s.extState.LoadOrStore(botStateKey, &waveBotRuntime{worker: worker}); loaded {
		cancel()
		return
	}
	go worker.run()
}

func (s *Server) wave2b2ReloadSources() {
	s.wave2b2EnsureBotWorker()
	s.mu.RLock()
	p := s.poller
	s.mu.RUnlock()
	if p != nil {
		p.ReloadSources()
	}
}

type waveReplyConfig struct {
	Enabled      bool  `json:"enabled"`
	MaxPosts     int64 `json:"max_posts"`
	LookbackDays int64 `json:"lookback_days"`
	Budget       int64 `json:"budget_per_round"`
}

func defaultWaveReplyConfig() waveReplyConfig {
	return waveReplyConfig{MaxPosts: 20, LookbackDays: 7, Budget: 20}
}

func (s *Server) replyConfig(sourceID int64) (waveReplyConfig, error) {
	cfg := defaultWaveReplyConfig()
	err := wave2b2SettingJSON(s, fmt.Sprintf("reply_cfg:%d", sourceID), &cfg)
	return cfg, err
}

func (s *Server) registerWave2B2Sources(m *http.ServeMux) {
	m.HandleFunc("GET /api/sources/{id}/replies", s.getReplyConfig)
	m.HandleFunc("PUT /api/sources/{id}/replies", s.putReplyConfig)
	m.HandleFunc("POST /api/sources/{id}/replies/scan", s.scanSourceReplies)
	m.HandleFunc("POST /api/sources/{id}/recheck", s.recheckSourceMessages)
	m.HandleFunc("GET /api/message-revisions", s.listMessageRevisions)
	m.HandleFunc("POST /api/message-revisions/{id}/apply", s.applyMessageRevision)
	m.HandleFunc("POST /api/source-imports", s.previewSourceImport)
	m.HandleFunc("POST /api/source-imports/{id}/commit", s.commitSourceImport)
	m.HandleFunc("GET /api/sources/health", s.listSourceHealth)
	m.HandleFunc("POST /api/sources/{id}/health-check", s.healthCheckSource)
	m.HandleFunc("GET /api/rule-templates", s.listRuleTemplates)
	m.HandleFunc("POST /api/rule-templates", s.saveRuleTemplate)
	m.HandleFunc("PUT /api/rule-templates/{id}", s.saveRuleTemplate)
	m.HandleFunc("DELETE /api/rule-templates/{id}", s.deleteRuleTemplate)
	m.HandleFunc("POST /api/rule-templates/{id}/apply-plan", s.applyRuleTemplatePlan)
	m.HandleFunc("POST /api/rule-templates/plans/{id}/commit", s.commitRuleTemplatePlan)
	m.HandleFunc("POST /api/sources/{id}/rule-rollback", s.rollbackSourceRules)
}

func (s *Server) existingSource(w http.ResponseWriter, r *http.Request) (store.Source, bool) {
	id, ok := queueID(w, r)
	if !ok {
		return store.Source{}, false
	}
	source, err := s.db.Source(id)
	if err != nil || source.Deleted || source.AccountID != s.wave2bAccountID() {
		fail(w, 404, errors.New("订阅源不存在"))
		return store.Source{}, false
	}
	return source, true
}

// ---------- #13 评论区视频下载 ----------

func (s *Server) getReplyConfig(w http.ResponseWriter, r *http.Request) {
	source, ok := s.existingSource(w, r)
	if !ok {
		return
	}
	cfg, err := s.replyConfig(source.ID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	watches, err := s.db.ReplyWatches(source.ID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"enabled": cfg.Enabled, "max_posts": cfg.MaxPosts, "lookback_days": cfg.LookbackDays, "budget_per_round": cfg.Budget, "watches": watches}, nil)
}

func (s *Server) putReplyConfig(w http.ResponseWriter, r *http.Request) {
	source, ok := s.existingSource(w, r)
	if !ok {
		return
	}
	var in waveReplyConfig
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	if in.MaxPosts < 0 || in.MaxPosts > 500 || in.LookbackDays < 0 || in.LookbackDays > 3650 || in.Budget < 0 || in.Budget > 1000 {
		fail(w, 400, errors.New("评论同步参数超出范围"))
		return
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: fmt.Sprintf("reply_cfg:%d", source.ID), Value: string(wave2b2JSON(in))})
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true}, nil)
}

// wave2b2UnsupportedReply 识别引擎尚未支持的错误：离线、限流等全局问题仍按冲突返回。
func wave2b2UnsupportedReply(err error) bool {
	if err == nil {
		return false
	}
	var flood *engine.FloodWaitError
	if errors.Is(err, engine.ErrOffline) || errors.Is(err, engine.ErrAccountMismatch) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &flood) {
		return false
	}
	return true
}

// waveReplyCandidate 是已评估通过的评论视频与其路由决策。
type waveReplyCandidate struct {
	postID   int64
	result   ruleengine.RuleResult
	rawJSON  string
	decision ruleengine.RoutingDecision
	task     store.Task
}

func (s *Server) scanSourceReplies(w http.ResponseWriter, r *http.Request) {
	source, ok := s.existingSource(w, r)
	if !ok {
		return
	}
	var input struct {
		PostID int64 `json:"post_id"`
	}
	if !wave2b2OptionalDecode(w, r, &input) {
		return
	}
	if input.PostID < 0 {
		fail(w, 400, errors.New("帖子 ID 无效"))
		return
	}
	cfg, err := s.replyConfig(source.ID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	jobID := wave2b2Hash([]byte(fmt.Sprintf("reply:%d:%d:%d", source.ID, input.PostID, time.Now().UnixNano())))[:16]
	if s.sessions == nil {
		respond(w, M{"job_id": jobID, "scanned_posts": 0, "matched_videos": 0, "supported": false, "reason": engine.ErrOffline.Error()}, nil)
		return
	}
	s.mu.RLock()
	baseRule := s.settings.Rule
	globalRouting := s.effectiveGlobalRouting()
	allowedRoots := slices.Clone(s.cfg.AllowedRoots)
	s.mu.RUnlock()
	rule, err := baseRule.WithOverrides([]byte(source.FilterRulesJSON))
	if err != nil {
		fail(w, 400, errors.New("来源过滤规则无效"))
		return
	}
	sourceRouting, err := ruleengine.ParseSourceRouting(source.RoutingRulesJSON)
	if err != nil {
		fail(w, 400, err)
		return
	}
	effRouting := ruleengine.EffectiveRouting(sourceRouting, globalRouting)

	// 先在事务外完成全部引擎导出，再进入短事务入队。
	postIDs := []int64{}
	if input.PostID > 0 {
		postIDs = append(postIDs, input.PostID)
	} else {
		maxPosts := cfg.MaxPosts
		if maxPosts <= 0 {
			maxPosts = 20
		}
		recent, err := s.recentSourceMessages(r, source, int(min(maxPosts*10, 500)))
		if err != nil {
			if wave2b2UnsupportedReply(err) {
				respond(w, M{"job_id": jobID, "scanned_posts": 0, "matched_videos": 0, "supported": false, "reason": redact.RedactString(err.Error())}, nil)
				return
			}
			fail(w, 409, err)
			return
		}
		cutoff := int64(0)
		if cfg.LookbackDays > 0 {
			cutoff = time.Now().AddDate(0, 0, -int(cfg.LookbackDays)).Unix()
		}
		seen := map[int64]bool{}
		for _, msg := range recent {
			if msg.MsgID <= 0 || seen[msg.MsgID] || msg.Date < cutoff {
				continue
			}
			seen[msg.MsgID] = true
			postIDs = append(postIDs, msg.MsgID)
			if int64(len(postIDs)) >= maxPosts {
				break
			}
		}
	}
	budget := cfg.Budget
	if budget <= 0 {
		budget = 20
	}
	var candidates []waveReplyCandidate
	scanned, matched := 0, 0
	for _, postID := range postIDs {
		out, err := s.sessions.Export(r.Context(), engine.Interactive, engine.ExportRequest{
			PeerKey: source.PeerKey, ChatArg: source.TDLChatArg, ReplyPostID: postID, Last: 100,
		})
		if err != nil {
			if wave2b2UnsupportedReply(err) {
				respond(w, M{"job_id": jobID, "scanned_posts": scanned, "matched_videos": 0, "supported": false, "reason": redact.RedactString(err.Error())}, nil)
				return
			}
			fail(w, 409, err)
			return
		}
		scanned++
		raw := make([]ruleengine.RawMessage, len(out.Messages))
		rawByID := make(map[int64]string, len(out.Messages))
		for i, msg := range out.Messages {
			raw[i] = msg.RawMessage
			rawByID[msg.MsgID] = msg.JSON
		}
		for _, ev := range ruleengine.EvaluateGroup(raw, rule) {
			if ev.SkipReason != "" {
				continue
			}
			dec := ruleengine.EvaluateRouting(ev.RawMessage, nil, effRouting)
			if dec.SkipReason != "" {
				continue
			}
			matched++
			if int64(len(candidates)) >= budget {
				continue
			}
			rawJSON := rawByID[ev.MsgID]
			candidates = append(candidates, waveReplyCandidate{
				postID: postID, result: ev, rawJSON: rawJSON, decision: dec,
				task: poller.TaskFromDecision(source, ev, rawJSON, dec, allowedRoots),
			})
		}
	}
	enqueued := 0
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		for _, postID := range postIDs {
			if err := tx.SaveReplyWatch(store.ReplyWatch{SourceID: source.ID, PostID: postID, DiscussionPeer: source.PeerKey, RootID: postID}); err != nil {
				return err
			}
		}
		for _, cand := range candidates {
			taskID, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: cand.task})
			if errors.Is(err, store.ErrDuplicate) {
				continue
			}
			if err != nil {
				return err
			}
			enqueued++
			if err := tx.SaveTaskOrigin(store.TaskOrigin{TaskID: taskID, ParentSourceID: source.ID, PostID: cand.postID, DiscussionPeer: source.PeerKey, CommentMsgID: cand.result.MsgID}); err != nil {
				return err
			}
			if err := tx.SaveReplyWatch(store.ReplyWatch{SourceID: source.ID, PostID: cand.postID, DiscussionPeer: source.PeerKey, RootID: cand.postID, Cursor: cand.result.MsgID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		fail(w, 409, err)
		return
	}
	if enqueued > 0 {
		if counts, e := s.db.TaskCounts(); e == nil {
			s.hub.broadcast("task_status", M{"counts": counts})
		}
	}
	respond(w, M{"job_id": jobID, "scanned_posts": scanned, "matched_videos": matched, "supported": true}, nil)
}

// ---------- #16 消息编辑追踪 ----------

// wave2b2RevisionDecision 是修订记录 decision_json 的扁平结构，与 MessageRevisionsDrawer.vue 字段一致。
type wave2b2RevisionDecision struct {
	OldCaption string `json:"old_caption"`
	NewCaption string `json:"new_caption"`
	ChangeKind string `json:"change_kind"`
	FileName   string `json:"file_name,omitempty"`
	TaskID     int64  `json:"task_id,omitempty"`
}

func wave2b2RevisionView(row store.MessageRevision) M {
	var decision wave2b2RevisionDecision
	_ = json.Unmarshal([]byte(row.DecisionJSON), &decision)
	decisionJSON := row.DecisionJSON
	if !json.Valid([]byte(decisionJSON)) {
		decisionJSON = "{}"
	}
	view := M{
		"id": row.ID, "source_id": row.SourceID, "peer_key": row.PeerKey, "msg_id": row.MsgID,
		"revision": row.Revision, "edit_date": row.EditDate, "created_at": row.CreatedAt,
		"document_id": row.DocumentID, "file_size": row.FileSize, "status": row.Status,
		"old_caption": decision.OldCaption, "new_caption": decision.NewCaption,
		"change_kind": decision.ChangeKind, "file_name": decision.FileName,
		"decision": json.RawMessage(decisionJSON),
	}
	if decision.TaskID > 0 {
		view["task_id"] = decision.TaskID
	}
	return view
}

// wave2b2ChangeKind 区分文案、媒体与两者同时变更。
func wave2b2ChangeKind(oldCaption, newCaption string, mediaChanged bool) string {
	captionChanged := wave2b2Normalize(oldCaption) != wave2b2Normalize(newCaption)
	switch {
	case captionChanged && mediaChanged:
		return "caption_and_video"
	case mediaChanged:
		return "video"
	default:
		return "caption"
	}
}

func (s *Server) recheckSourceMessages(w http.ResponseWriter, r *http.Request) {
	source, ok := s.existingSource(w, r)
	if !ok {
		return
	}
	var input struct {
		Recent        int64 `json:"recent"`
		LookbackHours int64 `json:"lookback_hours"`
	}
	if !wave2b2OptionalDecode(w, r, &input) {
		return
	}
	if input.Recent < 0 || input.Recent > 2000 || input.LookbackHours < 0 || input.LookbackHours > 720 {
		fail(w, 400, errors.New("复查窗口超出范围"))
		return
	}
	if input.Recent <= 0 {
		input.Recent = 100
	}
	if input.LookbackHours > 0 {
		input.Recent = 2000
	}
	if s.sessions == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	out, err := s.sessions.Export(r.Context(), engine.Scan, engine.ExportRequest{PeerKey: source.PeerKey, ChatArg: source.TDLChatArg, Last: int(input.Recent)})
	if err != nil {
		fail(w, 409, err)
		return
	}
	cutoff := int64(0)
	if input.LookbackHours > 0 {
		cutoff = time.Now().Add(-time.Duration(input.LookbackHours) * time.Hour).Unix()
	}
	items := []M{}
	scanned := 0
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		for _, message := range out.Messages {
			if message.Date < cutoff {
				continue
			}
			scanned++
			revision := wave2b2Revision(message.Caption, message.DocumentID, message.Size, message.GroupedID)
			prior, priorErr := tx.LatestMessageRevision(source.AccountID, source.PeerKey, message.MsgID)
			if priorErr != nil && !errors.Is(priorErr, sql.ErrNoRows) {
				return priorErr
			}
			hasPrior := priorErr == nil
			if hasPrior && prior.Revision == revision {
				continue
			}
			task, taskErr := tx.LatestTaskByPeerMsg(source.AccountID, source.PeerKey, message.MsgID)
			if taskErr != nil && !errors.Is(taskErr, sql.ErrNoRows) {
				return taskErr
			}
			hasTask := taskErr == nil
			mediaChanged := hasTask && (task.FileSize != message.Size || task.FileName != message.FileName)
			captionChanged := hasTask && wave2b2Normalize(task.Caption) != wave2b2Normalize(message.Caption)
			if !hasPrior {
				// 首次记录仅在既有任务确实变化，或尚未入队的消息本身带有编辑时间时落库，避免无变化噪音。
				if hasTask && !mediaChanged && !captionChanged || !hasTask && message.EditDate <= 0 {
					continue
				}
			}
			oldCaption := ""
			if hasTask {
				oldCaption = task.Caption
			}
			if hasPrior {
				var prevDecision wave2b2RevisionDecision
				if json.Unmarshal([]byte(prior.DecisionJSON), &prevDecision) == nil && prevDecision.NewCaption != "" {
					oldCaption = prevDecision.NewCaption
				}
				mediaChanged = mediaChanged || prior.DocumentID != message.DocumentID || prior.FileSize != message.Size
			}
			decision := wave2b2RevisionDecision{
				OldCaption: oldCaption, NewCaption: message.Caption,
				ChangeKind: wave2b2ChangeKind(oldCaption, message.Caption, mediaChanged),
				FileName:   message.FileName,
			}
			if hasTask {
				decision.TaskID = task.ID
			}
			row := store.MessageRevision{
				AccountID: source.AccountID, SourceID: source.ID, PeerKey: source.PeerKey, MsgID: message.MsgID,
				Revision: revision, EditDate: message.EditDate, DocumentID: message.DocumentID, FileSize: message.Size,
				CaptionNorm: wave2b2Normalize(message.Caption), DecisionJSON: string(wave2b2JSON(decision)), Status: "pending",
			}
			if err := tx.SaveMessageRevision(&row); err != nil {
				return err
			}
			saved, err := tx.MessageRevisionByID(row.ID)
			if err != nil {
				return err
			}
			items = append(items, wave2b2RevisionView(saved))
		}
		return nil
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"scanned": scanned, "changed": len(items), "items": items}, nil)
}

func (s *Server) listMessageRevisions(w http.ResponseWriter, r *http.Request) {
	sourceID, _ := strconv.ParseInt(r.URL.Query().Get("source_id"), 10, 64)
	status := r.URL.Query().Get("status")
	limit, offset := pagination(r)
	rows, total, err := s.db.MessageRevisionsPage(s.wave2bAccountID(), sourceID, status, limit, offset)
	if err != nil {
		fail(w, 400, err)
		return
	}
	items := make([]M, 0, len(rows))
	for _, row := range rows {
		items = append(items, wave2b2RevisionView(row))
	}
	respond(w, M{"items": items, "total": total}, nil)
}

func (s *Server) applyMessageRevision(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var input struct {
		Action string `json:"action"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	revision, err := s.db.MessageRevisionByID(id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && revision.AccountID != s.wave2bAccountID() {
		fail(w, 404, errors.New("消息变更不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	var decision wave2b2RevisionDecision
	_ = json.Unmarshal([]byte(revision.DecisionJSON), &decision)
	taskID := int64(0)
	switch input.Action {
	case "update_pending":
		s.mu.RLock()
		globalRouting := s.effectiveGlobalRouting()
		allowedRoots := slices.Clone(s.cfg.AllowedRoots)
		s.mu.RUnlock()
		err = s.db.Write(r.Context(), func(tx *store.Tx) error {
			task, e := tx.LatestTaskByPeerMsg(revision.AccountID, revision.PeerKey, revision.MsgID)
			if errors.Is(e, sql.ErrNoRows) {
				return errors.New("该消息没有可更新的任务")
			}
			if e != nil {
				return e
			}
			if task.Status != "pending" {
				return errors.New("只能更新等待中的任务")
			}
			source, e := tx.Source(task.SourceID)
			if e != nil {
				return e
			}
			sourceRouting, e := ruleengine.ParseSourceRouting(source.RoutingRulesJSON)
			if e != nil {
				return e
			}
			raw := ruleengine.RawMessage{
				MsgID: task.MsgID, GroupedID: task.GroupedID, Size: task.FileSize, FileName: task.FileName,
				Caption: decision.NewCaption, DurationSec: task.DurationSec, Width: int(task.Width), Height: int(task.Height),
			}
			if raw.Caption == "" {
				raw.Caption = task.Caption
			}
			dec := ruleengine.EvaluateRouting(raw, nil, ruleengine.EffectiveRouting(sourceRouting, globalRouting))
			targetDir := dec.Primary.TargetDir
			if targetDir != "" {
				if real, e := config.ValidateAllowedPath(targetDir, allowedRoots); e == nil {
					targetDir = real
				} else {
					targetDir = ""
				}
			}
			if e := tx.UpdatePendingTaskRevision(task.ID, decision.NewCaption, targetDir, dec.Primary.CategorySubdir, dec.Primary.RuleName, revision.FileSize); e != nil {
				return e
			}
			taskID = task.ID
			return tx.SetMessageRevisionStatus(id, "applied")
		})
	case "redownload_keep_both":
		if s.dl == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		oldTask, e := s.db.CompletedTaskByPeerMsg(revision.AccountID, revision.PeerKey, revision.MsgID)
		if errors.Is(e, sql.ErrNoRows) {
			fail(w, 409, errors.New("该消息没有已完成的下载任务，无法另存重下"))
			return
		}
		if e != nil {
			fail(w, 400, e)
			return
		}
		// 重下涉及引擎与文件操作，必须在数据库写事务之外执行。
		taskID, err = s.dl.RedownloadTaskWithStrategy(r.Context(), oldTask.ID, "keep_both")
		if err == nil {
			err = s.db.Write(r.Context(), func(tx *store.Tx) error {
				return tx.SetMessageRevisionStatus(id, "applied")
			})
		}
	case "ignore":
		err = s.db.Write(r.Context(), func(tx *store.Tx) error {
			return tx.SetMessageRevisionStatus(id, "ignored")
		})
	default:
		fail(w, 400, errors.New("操作类型无效"))
		return
	}
	if err != nil {
		fail(w, 409, err)
		return
	}
	out := M{"ok": true}
	if taskID > 0 {
		out["task_id"] = taskID
	}
	respond(w, out, nil)
}

// ---------- #19 频道批量订阅 ----------

// sourceImportOptions 是预览与提交共用的导入参数，随计划 payload 持久化。
type sourceImportOptions struct {
	TargetDir       string          `json:"target_dir"`
	MediaMode       string          `json:"media_mode"`
	NamingTemplate  string          `json:"naming_template"`
	PollIntervalSec int64           `json:"poll_interval_sec"`
	AutoWatch       bool            `json:"auto_watch"`
	FilterRules     json.RawMessage `json:"filter_rules"`
	UpdateExisting  bool            `json:"update_existing"`
	BackfillRecent  int64           `json:"backfill_recent"`
}

// sourceImportItem 与前端 SourceImportPreviewItem 一一对应。
type sourceImportItem struct {
	PeerKey           string       `json:"peer_key"`
	Title             string       `json:"title"`
	Username          string       `json:"username,omitempty"`
	PeerType          string `json:"peer_type,omitempty"`
	RawPeerID         int64  `json:"raw_peer_id,omitempty"`
	TDLChatArg        string `json:"tdl_chat_arg,omitempty"`
	Action            string `json:"action"`
	TargetDir         string `json:"target_dir"`
	ResolvedTargetDir string `json:"resolved_target_dir"`
	ExistingSourceID  int64  `json:"existing_source_id,omitempty"`
	Exists            bool   `json:"exists"`
	Reason            string `json:"reason,omitempty"`
	Error             string `json:"error,omitempty"`
	Valid             bool   `json:"valid"`
}

func (s *Server) previewSourceImport(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PeerKeys        []string        `json:"peer_keys"`
		TargetDir       string          `json:"target_dir"`
		MediaMode       string          `json:"media_mode"`
		NamingTemplate  string          `json:"naming_template"`
		PollIntervalSec int64           `json:"poll_interval_sec"`
		AutoWatch       bool            `json:"auto_watch"`
		FilterRules     json.RawMessage `json:"filter_rules"`
		UpdateExisting  bool            `json:"update_existing"`
		BackfillRecent  int64           `json:"backfill_recent"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	if len(input.PeerKeys) == 0 || len(input.PeerKeys) > 500 {
		fail(w, 400, errors.New("peer_keys 数量无效"))
		return
	}
	if input.MediaMode != "tvshow" && input.MediaMode != "movie" && input.MediaMode != "flat" {
		fail(w, 400, errors.New("归档布局无效"))
		return
	}
	if input.PollIntervalSec < 60 || input.PollIntervalSec > 86400 {
		fail(w, 400, errors.New("轮询间隔应在 60 至 86400 秒之间"))
		return
	}
	if input.BackfillRecent < 0 || input.BackfillRecent > 5000 {
		fail(w, 400, errors.New("补扫条数应在 0 至 5000 之间"))
		return
	}
	target, err := config.ValidateAllowedPath(strings.TrimSpace(input.TargetDir), s.cfg.AllowedRoots)
	if err != nil {
		fail(w, 400, err)
		return
	}
	filterJSON := strings.TrimSpace(string(input.FilterRules))
	if filterJSON == "" {
		filterJSON = "{}"
	}
	filterDec := json.NewDecoder(strings.NewReader(filterJSON))
	filterDec.DisallowUnknownFields()
	if !strings.HasPrefix(filterJSON, "{") || filterDec.Decode(new(ruleengine.Rule)) != nil {
		fail(w, 400, errors.New("统一过滤规则无效"))
		return
	}
	rule, err := s.settings.Rule.WithOverrides([]byte(filterJSON))
	if err != nil {
		fail(w, 400, errors.New("统一过滤规则无效"))
		return
	}
	if err := validateArchive(input.MediaMode, input.NamingTemplate, rule); err != nil {
		fail(w, 400, err)
		return
	}
	options := sourceImportOptions{
		TargetDir: target, MediaMode: input.MediaMode, NamingTemplate: input.NamingTemplate,
		PollIntervalSec: input.PollIntervalSec, AutoWatch: input.AutoWatch, FilterRules: json.RawMessage(filterJSON),
		UpdateExisting: input.UpdateExisting, BackfillRecent: input.BackfillRecent,
	}
	dialogs, err := s.db.Dialogs()
	if err != nil {
		fail(w, 400, err)
		return
	}
	dialogMap := make(map[string]store.Dialog, len(dialogs))
	for _, dialog := range dialogs {
		dialogMap[dialog.PeerKey] = dialog
	}
	account := s.wave2bAccountID()
	items := []sourceImportItem{}
	planItems := []store.PlanItem{}
	usedDirs := map[string]bool{}
	if existingSources, e := s.db.Sources(); e == nil {
		for _, src := range existingSources {
			if src.AccountID == account {
				usedDirs[src.TargetDir] = true
			}
		}
	}
	seenKeys := map[string]bool{}
	for _, key := range input.PeerKeys {
		key = strings.TrimSpace(key)
		if key == "" || seenKeys[key] {
			continue
		}
		seenKeys[key] = true
		item := sourceImportItem{PeerKey: key, Action: "create", Valid: true}
		dialog, ok := dialogMap[key]
		if !ok {
			item.Action, item.Valid, item.Error = "error", false, "对话缓存中没有该 peer_key，请先刷新对话列表"
			items = append(items, item)
			planItems = append(planItems, store.PlanItem{ItemKey: key, Decision: item.Action, Selected: false, PayloadJSON: string(wave2b2JSON(item)), Reason: item.Error})
			continue
		}
		item.Title, item.Username, item.PeerType = dialog.Title, dialog.Username, dialog.PeerType
		item.RawPeerID, item.TDLChatArg = dialog.RawPeerID, dialog.TDLChatArg
		existing, existErr := s.db.SourceByPeer(account, key)
		if existErr != nil && !errors.Is(existErr, sql.ErrNoRows) {
			fail(w, 400, existErr)
			return
		}
		hasExisting := existErr == nil && !existing.Deleted && !existing.IsSystem
		itemTarget := target
		switch {
		case hasExisting && !input.UpdateExisting:
			item.Action, item.Exists, item.ExistingSourceID = "skip", true, existing.ID
			item.TargetDir, item.ResolvedTargetDir = existing.TargetDir, existing.TargetDir
			item.Reason = "已订阅且未开启更新，保持现有配置与监听水位"
		case hasExisting:
			item.Action, item.Exists, item.ExistingSourceID = "update", true, existing.ID
			itemTarget = existing.TargetDir
			item.Reason = "更新规则与归档设置，保留监听水位"
			if input.MediaMode != existing.MediaMode && itemTarget == existing.TargetDir {
				itemTarget = wave2b2UniqueDir(target, dialog, usedDirs)
				item.Reason = "布局变化，已分配独立目标目录避免混档"
			}
		default:
			itemTarget = wave2b2UniqueDir(target, dialog, usedDirs)
			item.Reason = "已分配独立目标子目录"
		}
		if item.Action != "skip" {
			usedDirs[itemTarget] = true
			real, err := wave2b2ProbePreviewDir(itemTarget, s.cfg.AllowedRoots)
			if err != nil {
				item.Action, item.Valid, item.Error = "error", false, redact.RedactString(err.Error())
				item.TargetDir, item.ResolvedTargetDir = itemTarget, itemTarget
			} else {
				item.TargetDir, item.ResolvedTargetDir = itemTarget, real
			}
		}
		items = append(items, item)
		planItems = append(planItems, store.PlanItem{
			ItemKey: key, Version: strconv.FormatInt(dialog.UpdatedAt, 10), Decision: item.Action,
			Selected: item.Valid && item.Action != "skip", PayloadJSON: string(wave2b2JSON(item)), Reason: firstStr(item.Error, item.Reason),
		})
	}
	if len(items) == 0 {
		fail(w, 400, errors.New("没有可导入的 peer_key"))
		return
	}
	plan := store.Plan{AccountID: account, Kind: "source_import", PayloadJSON: string(wave2b2JSON(options))}
	if err := s.db.CreatePlan(r.Context(), &plan, planItems); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"plan_id": plan.ID, "revision": plan.Revision, "items": items}, nil)
}

// wave2b2UniqueDir 在授权目标根目录下为每个频道分配互不重叠的独立子目录。
func wave2b2UniqueDir(base string, dialog store.Dialog, used map[string]bool) string {
	folder, err := ruleengine.ChannelName(dialog.Title)
	if err != nil || folder == "" {
		folder = strings.NewReplacer(":", "_", "/", "_", "\\", "_").Replace(dialog.PeerKey)
	}
	candidate := filepath.Join(base, folder)
	if !used[candidate] {
		return candidate
	}
	for i := 2; ; i++ {
		next := filepath.Join(base, fmt.Sprintf("%s-%d", folder, i))
		if !used[next] {
			return next
		}
	}
}

// wave2b2ProbePreviewDir 在预览阶段只读校验授权范围与最近已存在父目录的可写性，不提前建目录。
func wave2b2ProbePreviewDir(target string, allowedRoots []string) (string, error) {
	real, err := config.ValidateAllowedPath(target, allowedRoots)
	if err != nil {
		return "", err
	}
	probe := real
	for {
		fi, statErr := os.Stat(probe)
		if statErr == nil {
			if !fi.IsDir() {
				return "", errors.New("目标路径已存在但不是目录")
			}
			break
		}
		parent := filepath.Dir(probe)
		if !errors.Is(statErr, os.ErrNotExist) || parent == probe {
			return "", statErr
		}
		probe = parent
	}
	if err := config.ProbeWritable(probe, allowedRoots); err != nil {
		return "", err
	}
	return real, nil
}

func (s *Server) commitSourceImport(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	var input struct {
		RequestID string `json:"request_id"`
		Revision  int64  `json:"revision"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	type importOutcome struct {
		sourceID int64
		created  bool
	}
	outcomes := map[string]importOutcome{}
	body, err := s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: s.wave2bAccountID(), Kind: "source_import", RequestID: input.RequestID,
		RequestHash: wave2b2Hash([]byte(fmt.Sprintf("%s|%s|%d", input.RequestID, planID, input.Revision))), PlanID: planID, Revision: input.Revision,
	}, func(tx *store.Tx) (any, error) {
		plan, err := tx.GetPlan(planID)
		if err != nil {
			return nil, err
		}
		if plan.Kind != "source_import" {
			return nil, store.ErrPlanExpired
		}
		var options sourceImportOptions
		if err := json.Unmarshal([]byte(plan.PayloadJSON), &options); err != nil {
			return nil, errors.New("导入计划参数损坏，请重新生成预览")
		}
		planItems, err := tx.ListPlanItems(planID)
		if err != nil {
			return nil, err
		}
		receiptItems := []M{}
		var created, updated, skipped, failed int64
		for _, item := range planItems {
			var payload sourceImportItem
			if err := json.Unmarshal([]byte(item.PayloadJSON), &payload); err != nil {
				failed++
				receiptItems = append(receiptItems, M{"peer_key": item.ItemKey, "result": "failed", "reason": "预览条目损坏"})
				continue
			}
			entry := M{"peer_key": payload.PeerKey, "title": payload.Title, "target_dir": payload.ResolvedTargetDir}
			if !item.Selected || item.Decision == "skip" || item.Decision == "error" {
				if item.Decision == "error" {
					failed++
					entry["result"], entry["reason"] = "failed", firstStr(payload.Error, item.Reason, "预览校验未通过")
				} else {
					skipped++
					entry["result"], entry["reason"] = "skipped", firstStr(payload.Reason, item.Reason, "已跳过")
				}
				receiptItems = append(receiptItems, entry)
				continue
			}
			real, err := config.ValidateAllowedPath(payload.ResolvedTargetDir, s.cfg.AllowedRoots)
			if err == nil {
				err = os.MkdirAll(real, 0755)
			}
			if err == nil {
				real, err = config.ValidateAllowedPath(real, s.cfg.AllowedRoots)
			}
			if err == nil {
				err = config.ProbeWritable(real, s.cfg.AllowedRoots)
			}
			if err != nil {
				failed++
				entry["result"], entry["reason"] = "failed", redact.RedactString(err.Error())
				_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", 0, err.Error())
				receiptItems = append(receiptItems, entry)
				continue
			}
			dialog, dlgErr := tx.Dialog(payload.PeerKey)
			if dlgErr != nil {
				dialog = store.Dialog{
					PeerKey: payload.PeerKey, PeerType: payload.PeerType,
					RawPeerID: payload.RawPeerID, TDLChatArg: payload.TDLChatArg,
					Title: payload.Title, Username: payload.Username,
				}
			}
			source := store.Source{
				AccountID: plan.AccountID, PeerKey: dialog.PeerKey, PeerType: dialog.PeerType, RawPeerID: dialog.RawPeerID,
				TDLChatArg: dialog.TDLChatArg, Title: dialog.Title, Username: dialog.Username,
				Enabled: true, AutoWatch: options.AutoWatch, PollIntervalSec: options.PollIntervalSec,
				TargetDir: real, MediaMode: options.MediaMode, NamingTemplate: options.NamingTemplate,
				FilterRulesJSON: string(options.FilterRules),
			}
			isUpdate := false
			if payload.ExistingSourceID > 0 {
				current, e := tx.Source(payload.ExistingSourceID)
				if e != nil {
					failed++
					entry["result"], entry["reason"] = "failed", "原订阅已不存在，请重新生成预览"
					_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", 0, "原订阅已不存在")
					receiptItems = append(receiptItems, entry)
					continue
				}
				if current.MediaMode != options.MediaMode {
					if busy, e := tx.Archiving(current.ID); e != nil || busy {
						failed++
						entry["result"], entry["reason"] = "failed", "下载或归档期间不能切换布局，请稍后重试"
						_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", current.ID, "下载或归档期间不能切换布局")
						receiptItems = append(receiptItems, entry)
						continue
					}
				}
				source.ID = current.ID
				source.WatermarkInitialized = current.WatermarkInitialized
				source.LastSeenMsgID = current.LastSeenMsgID
				source.LastPolledAt = current.LastPolledAt
				source.RoutingRulesJSON = current.RoutingRulesJSON
				source.ScopeJSON = current.ScopeJSON
				source.AdPolicyJSON = current.AdPolicyJSON
				isUpdate = true
			}
			if err := tx.SaveSource(&source); err != nil {
				failed++
				entry["result"], entry["reason"] = "failed", redact.RedactString(err.Error())
				_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", 0, err.Error())
				receiptItems = append(receiptItems, entry)
				continue
			}
			result := "created"
			if isUpdate {
				result = "updated"
				updated++
			} else {
				created++
			}
			entry["result"], entry["source_id"] = result, source.ID
			if err := tx.UpdatePlanItemResult(planID, item.ItemKey, result, source.ID, ""); err != nil {
				return nil, err
			}
			outcomes[item.ItemKey] = importOutcome{sourceID: source.ID, created: !isUpdate}
			receiptItems = append(receiptItems, entry)
		}
		return M{"created": created, "updated": updated, "skipped": skipped, "failed": failed, "items": receiptItems}, nil
	})
	if err != nil {
		wave2b2PlanError(w, err)
		return
	}
	s.wave2b2ReloadSources()
	// 水位探测与补扫都是引擎 I/O，必须在短事务提交之后执行。
	if s.sessions != nil {
		var options sourceImportOptions
		if plan, e := s.db.GetPlan(planID); e == nil {
			_ = json.Unmarshal([]byte(plan.PayloadJSON), &options)
		}
		for key, outcome := range outcomes {
			source, e := s.db.Source(outcome.sourceID)
			if e != nil || source.Deleted {
				continue
			}
			if outcome.created && !source.WatermarkInitialized {
				if latest, e := poller.Latest(r.Context(), s.sessions, engine.Scan, source); e == nil && latest > 0 {
					_ = s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.AdvanceWatermark(source.ID, latest) })
				}
			}
			if options.BackfillRecent > 0 && s.scanner != nil {
				if _, e := s.scanner.StartScan(r.Context(), scanner.Request{SourceID: source.ID, Mode: "recent_n", Recent: options.BackfillRecent}); e != nil {
					s.audit("source_import:"+key, e)
				}
			}
		}
		s.wave2b2ReloadSources()
	}
	respondRaw(w, body)
}

// ---------- #20 失效订阅检测 ----------

func (s *Server) listSourceHealth(w http.ResponseWriter, r *http.Request) {
	items, err := s.db.ListSourceHealth(s.wave2bAccountID())
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"items": items}, nil)
}

func (s *Server) healthCheckSource(w http.ResponseWriter, r *http.Request) {
	source, ok := s.existingSource(w, r)
	if !ok {
		return
	}
	state, reason := "healthy", ""
	increment := false
	if s.sessions == nil {
		state, reason = "unreachable", "Telegram 会话离线（全局状态，不计入连续失败）"
	} else if !s.proxyReady() {
		state, reason = "unreachable", "代理服务不可用（全局状态，不计入连续失败）"
	} else if _, err := s.sessions.Export(r.Context(), engine.Scan, engine.ExportRequest{PeerKey: source.PeerKey, ChatArg: source.TDLChatArg, Last: 1}); err != nil {
		var flood *engine.FloodWaitError
		lower := strings.ToLower(err.Error())
		switch {
		case errors.As(err, &flood) || strings.Contains(lower, "flood_wait") || strings.Contains(lower, "flood wait"):
			state, reason = "permission_pending", "Telegram 限流等待（不计入连续失败）"
		case errors.Is(err, engine.ErrOffline) || errors.Is(err, engine.ErrAccountMismatch):
			state, reason = "unreachable", "会话离线或账号不匹配（全局状态，不计入连续失败）"
		case strings.Contains(lower, "peer_id_invalid") || strings.Contains(lower, "channel_invalid") ||
			strings.Contains(lower, "chat not found") || strings.Contains(lower, "can't find") ||
			strings.Contains(lower, "cannot find") || strings.Contains(lower, "找不到") || strings.Contains(lower, "对话不存在"):
			state, reason, increment = "dead", redact.RedactString(err.Error()), true
		case strings.Contains(lower, "channel_private") || strings.Contains(lower, "user_banned") ||
			strings.Contains(lower, "chat_admin_required") || strings.Contains(lower, "access denied") ||
			strings.Contains(lower, "forbidden") || strings.Contains(lower, "无权限") || strings.Contains(lower, "权限不足"):
			state, reason, increment = "permission_pending", redact.RedactString(err.Error()), true
		default:
			state, reason = "unreachable", redact.RedactString(err.Error())
		}
	}
	var view store.SourceHealth
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		nextCheck := int64(0)
		if state != "healthy" {
			current, e := tx.SourceHealthForView(source.ID)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			streak := current.Consecutive
			if increment {
				streak++
			}
			nextCheck = time.Now().Add(time.Duration(min(max(streak, 1), 5)) * time.Minute).Unix()
		}
		var e error
		view, e = tx.RecordSourceHealth(source.ID, state, reason, increment, nextCheck)
		if e != nil {
			return e
		}
		if increment && view.Consecutive >= 3 {
			return tx.SetSourceAutoWatch(source.ID, false)
		}
		return nil
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	if increment && view.Consecutive >= 3 {
		s.wave2b2ReloadSources()
	}
	respond(w, view, nil)
}

// ---------- #29 自定义规则模板 ----------

// waveTemplateBody 是规则模板序列化到 rule_templates.body_json 的结构。
type waveTemplateBody struct {
	FilterRules json.RawMessage `json:"filter_rules"`
	Routing     json.RawMessage `json:"routing"`
	Priority    int64           `json:"priority"`
}

// wave2b2TemplateView 展开模板内容为前端 RuleTemplate 视图。
func wave2b2TemplateView(row store.RuleTemplate) M {
	var body waveTemplateBody
	_ = json.Unmarshal([]byte(row.BodyJSON), &body)
	filter := body.FilterRules
	if len(filter) == 0 {
		filter = json.RawMessage("{}")
	}
	routing := body.Routing
	if len(routing) == 0 {
		routing = json.RawMessage("{}")
	}
	return M{"id": row.ID, "name": row.Name, "version": row.Version,
		"filter_rules": filter, "routing": routing, "priority": body.Priority, "updated_at": row.UpdatedAt}
}

// wave2b2NormalizeRouting 把面板的完整 RoutingConfig 归一化为订阅可存储的路由 JSON。
func wave2b2NormalizeRouting(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return "{}", nil
	}
	var cfg ruleengine.RoutingConfig
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return "", errors.New("模板路由配置格式无效")
	}
	norm := cfg.Normalize()
	if err := norm.Validate(); err != nil {
		return "", err
	}
	body, err := json.Marshal(norm)
	if err != nil {
		return "", errors.New("模板路由序列化失败")
	}
	return string(body), nil
}

func (s *Server) listRuleTemplates(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.RuleTemplates()
	if err != nil {
		fail(w, 400, err)
		return
	}
	items := make([]M, 0, len(rows))
	for _, row := range rows {
		items = append(items, wave2b2TemplateView(row))
	}
	respond(w, M{"items": items}, nil)
}

func (s *Server) saveRuleTemplate(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name        string          `json:"name"`
		FilterRules json.RawMessage `json:"filter_rules"`
		Routing     json.RawMessage `json:"routing"`
		Priority    int64           `json:"priority"`
		Body        json.RawMessage `json:"body"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	if strings.TrimSpace(input.Name) == "" {
		fail(w, 400, errors.New("模板名称不能为空"))
		return
	}
	if input.Priority < 0 || input.Priority > 2147483647 {
		fail(w, 400, errors.New("模板优先级超出范围"))
		return
	}
	if len(input.FilterRules) == 0 && len(input.Routing) == 0 && len(input.Body) > 0 {
		var fallback waveTemplateBody
		if err := json.Unmarshal(input.Body, &fallback); err != nil {
			fail(w, 400, errors.New("模板内容无效"))
			return
		}
		input.FilterRules, input.Routing = fallback.FilterRules, fallback.Routing
		if input.Priority == 0 {
			input.Priority = fallback.Priority
		}
	}
	filterJSON := strings.TrimSpace(string(input.FilterRules))
	if filterJSON == "" {
		filterJSON = "{}"
	}
	filterDec := json.NewDecoder(strings.NewReader(filterJSON))
	filterDec.DisallowUnknownFields()
	if !strings.HasPrefix(filterJSON, "{") || filterDec.Decode(new(ruleengine.Rule)) != nil {
		fail(w, 400, errors.New("模板过滤规则无效"))
		return
	}
	if _, err := s.settings.Rule.WithOverrides([]byte(filterJSON)); err != nil {
		fail(w, 400, errors.New("模板过滤规则无效"))
		return
	}
	routingJSON, err := wave2b2NormalizeRouting(input.Routing)
	if err != nil {
		fail(w, 400, err)
		return
	}
	body := string(wave2b2JSON(waveTemplateBody{FilterRules: json.RawMessage(filterJSON), Routing: json.RawMessage(routingJSON), Priority: input.Priority}))
	if r.Method == http.MethodPut {
		id, ok := queueID(w, r)
		if !ok {
			return
		}
		row, err := s.db.UpdateRuleTemplate(r.Context(), id, strings.TrimSpace(input.Name), body)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 404, errors.New("规则模板不存在"))
			return
		}
		if err != nil {
			fail(w, 409, err)
			return
		}
		respond(w, wave2b2TemplateView(row), nil)
		return
	}
	row := store.RuleTemplate{Name: strings.TrimSpace(input.Name), BodyJSON: body}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.InsertRuleTemplate(&row) }); err != nil {
		fail(w, 409, err)
		return
	}
	created, err := s.db.RuleTemplateByID(row.ID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, wave2b2TemplateView(created), nil)
}

func (s *Server) deleteRuleTemplate(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.DeleteRuleTemplate(id) })
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, errors.New("规则模板不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true}, nil)
}

// waveTemplatePlanPayload 固化预览时的模板内容与选项，提交时不受模板后续编辑影响。
type waveTemplatePlanPayload struct {
	TemplateID    int64  `json:"template_id"`
	FilterJSON    string `json:"filter_json"`
	RoutingJSON   string `json:"routing_json"`
	Priority      int64  `json:"priority"`
	KeepTargetDir bool   `json:"keep_target_dir"`
}

// waveTemplateDiff 是逐源预览差异，字段与 RuleTemplatesPanel.vue 对齐。
type waveTemplateDiff struct {
	SourceID      int64    `json:"source_id"`
	Title         string   `json:"title"`
	Changes       []string `json:"changes"`
	Changed       bool     `json:"changed"`
	Error         string   `json:"error,omitempty"`
	BeforeFilter  string   `json:"-"`
	BeforeRouting string   `json:"-"`
	AfterFilter   string   `json:"-"`
	AfterRouting  string   `json:"-"`
}

func (d waveTemplateDiff) view() M {
	out := M{"source_id": d.SourceID, "title": d.Title, "changes": d.Changes, "changed": d.Changed}
	if d.Error != "" {
		out["error"] = d.Error
	}
	return out
}

// applyRuleTemplatePlan 只生成预览计划，绝不改动 sources。
func (s *Server) applyRuleTemplatePlan(w http.ResponseWriter, r *http.Request) {
	templateID, ok := queueID(w, r)
	if !ok {
		return
	}
	var input struct {
		SourceIDs     []int64 `json:"source_ids"`
		KeepTargetDir bool    `json:"keep_target_dir"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	if len(input.SourceIDs) == 0 || len(input.SourceIDs) > 500 {
		fail(w, 400, errors.New("请选择 1 至 500 个订阅源"))
		return
	}
	template, err := s.db.RuleTemplateByID(templateID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, errors.New("规则模板不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	var body waveTemplateBody
	if err := json.Unmarshal([]byte(template.BodyJSON), &body); err != nil {
		fail(w, 400, errors.New("模板内容损坏"))
		return
	}
	filterJSON := strings.TrimSpace(string(body.FilterRules))
	if filterJSON == "" {
		filterJSON = "{}"
	}
	if _, err := s.settings.Rule.WithOverrides([]byte(filterJSON)); err != nil {
		fail(w, 400, errors.New("模板过滤规则无效"))
		return
	}
	routingJSON, err := wave2b2NormalizeRouting(body.Routing)
	if err != nil {
		fail(w, 400, err)
		return
	}
	account := s.wave2bAccountID()
	diffs := []waveTemplateDiff{}
	planItems := []store.PlanItem{}
	seen := map[int64]bool{}
	for _, sourceID := range input.SourceIDs {
		if seen[sourceID] {
			continue
		}
		seen[sourceID] = true
		source, err := s.db.Source(sourceID)
		if err != nil || source.Deleted || source.AccountID != account {
			diffs = append(diffs, waveTemplateDiff{SourceID: sourceID, Title: fmt.Sprintf("订阅 #%d", sourceID), Error: "订阅源不存在或不属于当前账号"})
			planItems = append(planItems, store.PlanItem{ItemKey: strconv.FormatInt(sourceID, 10), Decision: "error", Selected: false,
				PayloadJSON: string(wave2b2JSON(diffs[len(diffs)-1])), Reason: "订阅源不存在"})
			continue
		}
		diff := waveTemplateDiff{SourceID: source.ID, Title: source.Title, Changed: true,
			BeforeFilter: source.FilterRulesJSON, BeforeRouting: source.RoutingRulesJSON,
			AfterFilter: filterJSON, AfterRouting: routingJSON}
		changes := []string{}
		if wave2b2JSONEqual(source.FilterRulesJSON, filterJSON) {
			changes = append(changes, "过滤规则无变化")
		} else {
			changes = append(changes, "更新物理过滤规则")
		}
		if wave2b2JSONEqual(source.RoutingRulesJSON, routingJSON) {
			changes = append(changes, "路由规则无变化")
		} else {
			changes = append(changes, "更新标签与分类路由")
		}
		if input.KeepTargetDir {
			changes = append(changes, "保留原目标目录 "+source.TargetDir)
		}
		diff.Changes = changes
		diff.Changed = !wave2b2JSONEqual(source.FilterRulesJSON, filterJSON) || !wave2b2JSONEqual(source.RoutingRulesJSON, routingJSON)
		diffs = append(diffs, diff)
		planItems = append(planItems, store.PlanItem{ItemKey: strconv.FormatInt(sourceID, 10),
			Version: strconv.FormatInt(source.UpdatedAt, 10), Decision: "apply", Selected: true,
			PayloadJSON: string(wave2b2JSON(diff))})
	}
	payload := waveTemplatePlanPayload{TemplateID: templateID, FilterJSON: filterJSON, RoutingJSON: routingJSON, Priority: body.Priority, KeepTargetDir: input.KeepTargetDir}
	plan := store.Plan{AccountID: account, Kind: "rule_template_apply", PayloadJSON: string(wave2b2JSON(payload))}
	if err := s.db.CreatePlan(r.Context(), &plan, planItems); err != nil {
		fail(w, 400, err)
		return
	}
	views := make([]M, 0, len(diffs))
	for _, diff := range diffs {
		views = append(views, diff.view())
	}
	respond(w, M{"plan_id": plan.ID, "revision": plan.Revision, "diffs": views}, nil)
}

func wave2b2JSONEqual(a, b string) bool {
	normalize := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return "{}"
		}
		var value any
		if json.Unmarshal([]byte(raw), &value) != nil {
			return raw
		}
		body, _ := json.Marshal(value)
		return string(body)
	}
	return normalize(a) == normalize(b)
}

// commitRuleTemplatePlan 在幂等事务内快照旧规则并套用模板，逐源独立回执。
func (s *Server) commitRuleTemplatePlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	var input struct {
		RequestID string `json:"request_id"`
		Revision  int64  `json:"revision"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	appliedAny := false
	body, err := s.db.CommitPlanIdempotent(r.Context(), store.PlanCommitRequest{
		AccountID: s.wave2bAccountID(), Kind: "rule_template_apply", RequestID: input.RequestID,
		RequestHash: wave2b2Hash([]byte(fmt.Sprintf("%s|%s|%d", input.RequestID, planID, input.Revision))), PlanID: planID, Revision: input.Revision,
	}, func(tx *store.Tx) (any, error) {
		plan, err := tx.GetPlan(planID)
		if err != nil {
			return nil, err
		}
		if plan.Kind != "rule_template_apply" {
			return nil, store.ErrPlanExpired
		}
		var payload waveTemplatePlanPayload
		if err := json.Unmarshal([]byte(plan.PayloadJSON), &payload); err != nil {
			return nil, errors.New("模板应用计划损坏，请重新生成预览")
		}
		planItems, err := tx.ListPlanItems(planID)
		if err != nil {
			return nil, err
		}
		var applied, failed int64
		receiptItems := []M{}
		for _, item := range planItems {
			var diff waveTemplateDiff
			if err := json.Unmarshal([]byte(item.PayloadJSON), &diff); err != nil {
				failed++
				receiptItems = append(receiptItems, M{"source_id": item.ItemKey, "result": "failed", "reason": "预览条目损坏"})
				continue
			}
			entry := M{"source_id": diff.SourceID, "title": diff.Title}
			if !item.Selected || item.Decision != "apply" {
				failed++
				entry["result"], entry["reason"] = "failed", firstStr(diff.Error, item.Reason, "预览校验未通过")
				receiptItems = append(receiptItems, entry)
				continue
			}
			source, err := tx.Source(diff.SourceID)
			if err != nil || source.Deleted || source.AccountID != plan.AccountID {
				failed++
				entry["result"], entry["reason"] = "failed", "订阅源已删除或不属于当前账号"
				_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", 0, "订阅源已删除")
				receiptItems = append(receiptItems, entry)
				continue
			}
			if strconv.FormatInt(source.UpdatedAt, 10) != item.Version {
				failed++
				entry["result"], entry["reason"] = "failed", "订阅规则在预览后已被修改，请重新生成预览"
				_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", source.ID, "订阅规则已变化")
				receiptItems = append(receiptItems, entry)
				continue
			}
			filterJSON, routingJSON := payload.FilterJSON, payload.RoutingJSON
			if payload.KeepTargetDir {
				var kept bool
				routingJSON, kept = wave2b2KeepRoutingTargetDir(routingJSON, source.TargetDir)
				if kept {
					entry["kept_target_dir"] = source.TargetDir
				}
			}
			if err := tx.InsertSourceRuleHistory(store.SourceRuleHistory{SourceID: source.ID, TemplateID: payload.TemplateID,
				PrevFilterJSON: source.FilterRulesJSON, PrevRoutingJSON: source.RoutingRulesJSON}); err != nil {
				return nil, err
			}
			if err := tx.SetSourceRules(source.ID, filterJSON, routingJSON); err != nil {
				failed++
				entry["result"], entry["reason"] = "failed", redact.RedactString(err.Error())
				_ = tx.UpdatePlanItemResult(planID, item.ItemKey, "failed", source.ID, err.Error())
				receiptItems = append(receiptItems, entry)
				continue
			}
			applied++
			appliedAny = true
			entry["result"] = "applied"
			if err := tx.UpdatePlanItemResult(planID, item.ItemKey, "applied", source.ID, ""); err != nil {
				return nil, err
			}
			receiptItems = append(receiptItems, entry)
		}
		return M{"applied": applied, "failed": failed, "items": receiptItems}, nil
	})
	if err != nil {
		wave2b2PlanError(w, err)
		return
	}
	if appliedAny {
		s.wave2b2ReloadSources()
	}
	respondRaw(w, body)
}

// wave2b2KeepRoutingTargetDir 把路由规则中的绝对目标目录改写回订阅原目录，返回是否发生改写。
func wave2b2KeepRoutingTargetDir(routingJSON, targetDir string) (string, bool) {
	if strings.TrimSpace(routingJSON) == "" || routingJSON == "{}" || strings.TrimSpace(targetDir) == "" {
		return routingJSON, false
	}
	var cfg ruleengine.RoutingConfig
	if json.Unmarshal([]byte(routingJSON), &cfg) != nil {
		return routingJSON, false
	}
	changed := false
	for i := range cfg.Rules {
		if cfg.Rules[i].Target.TargetDir != "" && cfg.Rules[i].Target.TargetDir != targetDir {
			cfg.Rules[i].Target.TargetDir = targetDir
			changed = true
		}
	}
	if !changed {
		return routingJSON, false
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		return routingJSON, false
	}
	return string(body), true
}

func (s *Server) rollbackSourceRules(w http.ResponseWriter, r *http.Request) {
	source, ok := s.existingSource(w, r)
	if !ok {
		return
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		history, err := tx.LatestSourceRuleHistory(source.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("该订阅源没有可回滚的模板套用记录")
		}
		if err != nil {
			return err
		}
		if err := tx.SetSourceRules(source.ID, history.PrevFilterJSON, history.PrevRoutingJSON); err != nil {
			return err
		}
		return tx.DeleteSourceRuleHistory(history.ID)
	})
	if err != nil {
		fail(w, 409, err)
		return
	}
	s.wave2b2ReloadSources()
	respond(w, M{"ok": true}, nil)
}
