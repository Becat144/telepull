package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/downloader"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/notify"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// Wave 2A-1：分时段调度、限速、排序、预估、分组、额度、完成后动作与智能并发的管理接口。

// ---------- 运行时挂载 ----------

type wave2ARuntime struct {
	once sync.Once
}

// ensureWave2A 惰性挂接下载器扩展回调与上游代理提供器，随 extState 生命周期存活。
func (s *Server) ensureWave2A() *wave2ARuntime {
	v, _ := s.extState.LoadOrStore("wave2a", &wave2ARuntime{})
	rt := v.(*wave2ARuntime)
	rt.once.Do(func() {
		downloader.RegisterUpstreamProxy(s.db, func(ctx context.Context) (string, func(), error) {
			if s.proxyMgr == nil {
				return "", func() {}, nil
			}
			lease, err := s.proxyMgr.Acquire(ctx)
			if err != nil {
				return "", func() {}, err
			}
			if lease == nil {
				return "", func() {}, proxy.ErrProxyUnavailable
			}
			release := lease.Release
			if release == nil {
				release = func() {}
			}
			return lease.URL, release, nil
		})
		s.installCompletionHook()
		if s.ctx != nil {
			go s.completionActionsLoop()
		}
	})
	return rt
}

// installCompletionHook 在每次会话重绑后恢复完成后动作执行器。
func (s *Server) installCompletionHook() {
	s.mu.Lock()
	d := s.dl
	s.mu.Unlock()
	if d == nil {
		return
	}
	d.OnCompletionActions = func(ctx context.Context, rule store.CompletionAction, action string) error {
		return s.executeCompletionAction(ctx, rule, action)
	}
}

func (s *Server) completionActionsLoop() {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
		}
		s.mu.RLock()
		d := s.dl
		s.mu.RUnlock()
		if d == nil {
			continue
		}
		if d.OnCompletionActions == nil {
			s.installCompletionHook()
		}
		ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
		d.ProcessCompletionActions(ctx)
		cancel()
	}
}

// executeCompletionAction 执行单个完成后动作，失败只影响该动作，不回滚下载。
func (s *Server) executeCompletionAction(ctx context.Context, rule store.CompletionAction, action string) error {
	switch action {
	case "notify_summary":
		if s.notifier == nil {
			return errors.New("通知管理器未初始化")
		}
		counts, err := s.db.TaskCounts()
		if err != nil {
			return err
		}
		detail := fmt.Sprintf("本批任务已结束：成功 %d，失败 %d，取消 %d。", counts["completed"], counts["failed"], counts["cancelled"])
		s.notifier.NotifyAlert("completion_summary", "TG 视频下载器 · 本批下载完成", detail, 0)
		return nil
	case "pause_claiming":
		if err := s.db.Write(ctx, func(tx *store.Tx) error { return tx.SetClaimPaused(true) }); err != nil {
			return err
		}
		s.hub.broadcast("task_status", M{"claim_paused": true})
		return nil
	case "reorg_preview":
		if !s.reorgMu.TryLock() {
			return errors.New("已有归档整理任务正在进行，稍后自动重试")
		}
		defer s.reorgMu.Unlock()
		s.mu.RLock()
		routing := s.effectiveGlobalRouting()
		roots := append([]string{}, s.cfg.AllowedRoots...)
		s.mu.RUnlock()
		res, err := media.ReorgWithOptions(ctx, s.db, media.ReorgOptions{
			GlobalRouting: routing, AllowedRoots: roots, DryRun: true,
		})
		if err != nil {
			return err
		}
		s.audit("completion_action", fmt.Errorf("整理预览已生成：共 %d 项，建议改名 %d，冲突 %d", res.Total, res.Renamed, res.Conflicts))
		return nil
	case "refresh_media":
		if s.notifier == nil {
			return errors.New("通知管理器未初始化")
		}
		cfg := s.notifier.Config()
		if !cfg.MediaRefreshEnabled || cfg.MediaRefreshURL == "" {
			return errors.New("请先在「通知与联动」中启用并配置媒体库刷新回调地址")
		}
		completed, err := s.db.CompletedTasks()
		if err != nil {
			return err
		}
		var ids []int64
		if e := jsonUnmarshalInts(rule.TaskIDsJSON, &ids); e != nil {
			return e
		}
		inSnapshot := map[int64]bool{}
		for _, id := range ids {
			inSnapshot[id] = true
		}
		queued := 0
		for _, a := range completed {
			if !inSnapshot[a.ID] {
				continue
			}
			src, err := s.db.Source(a.SourceID)
			if err != nil {
				continue
			}
			raw := ruleengine.RawMessage{MsgID: a.MsgID, Caption: a.Caption, FileName: a.FileName}
			item := notify.CompletedItem{Title: raw.DisplayTitle(), Channel: src.Title, Category: a.ResolvedCategory, FinalPath: a.FinalPath, Size: a.FileSize}
			s.enqueueMediaRefresh(a, item, cfg)
			queued++
		}
		if queued == 0 {
			return errors.New("快照内没有可刷新的已完成任务")
		}
		return nil
	}
	return errors.New("不支持的完成后动作")
}

func jsonUnmarshalInts(data string, out *[]int64) error {
	return json.Unmarshal([]byte(data), out)
}

// ---------- #01 分时段下载 ----------

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.db.Schedule()
	respond(w, cfg, err)
}

func (s *Server) putSchedule(w http.ResponseWriter, r *http.Request) {
	var cfg store.ScheduleConfig
	if err := decode(r, &cfg); err != nil {
		fail(w, 400, err)
		return
	}
	s.ensureWave2A()
	var saved store.ScheduleConfig
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		saved, e = tx.SaveSchedule(cfg)
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.hub.broadcast("task_status", M{"schedule_updated": true})
	respond(w, saved, nil)
}

func (s *Server) getScheduleEffective(w http.ResponseWriter, r *http.Request) {
	eff, err := s.db.EffectiveSchedule(time.Now(), s.paused.Load())
	respond(w, eff, err)
}

// ---------- #02 下载速度限制 ----------

func (s *Server) getProfilesBandwidth(w http.ResponseWriter, r *http.Request) {
	global, err := s.db.GlobalMaxBPS()
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, M{"global_max_bps": global, "active_connections": activeForwarderConns()}, nil)
}

func (s *Server) putProfilesBandwidth(w http.ResponseWriter, r *http.Request) {
	if s.child {
		fail(w, 403, errors.New("实例总限速请在主账号设置"))
		return
	}
	var req struct {
		GlobalMaxBPS int64 `json:"global_max_bps"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.GlobalMaxBPS < 0 {
		fail(w, 400, errors.New("总限速不能为负数，0 表示不限"))
		return
	}
	if err := s.db.SaveGroupSetting(r.Context(), store.GlobalBpsKey, strconv.FormatInt(req.GlobalMaxBPS, 10)); err != nil {
		fail(w, 500, err)
		return
	}
	// 已接入的连接在下一次发放令牌前立即使用新上限。
	downloader.SharedBandwidth().GlobalBucket.SetRate(req.GlobalMaxBPS)
	respond(w, M{"global_max_bps": req.GlobalMaxBPS}, nil)
}

func (s *Server) bandwidthView() (M, error) {
	account, err := s.db.AccountMaxBPS()
	if err != nil {
		return nil, err
	}
	global, err := s.db.GlobalMaxBPS()
	if err != nil {
		return nil, err
	}
	eff, err := s.db.EffectiveSchedule(time.Now(), false)
	if err != nil {
		return nil, err
	}
	schedBPS := int64(0)
	if eff.Mode == "limited" {
		schedBPS = eff.EffectiveBPS
	}
	effective := store.MinNonZero(account, schedBPS, global)
	return M{
		"account_max_bps": account, "global_max_bps": global,
		"effective_bps": effective, "schedule_bps": schedBPS,
		"active": effective > 0,
	}, nil
}

func (s *Server) getBandwidth(w http.ResponseWriter, r *http.Request) {
	view, err := s.bandwidthView()
	respond(w, view, err)
}

func (s *Server) putBandwidth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccountMaxBPS int64 `json:"account_max_bps"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.AccountMaxBPS < 0 {
		fail(w, 400, errors.New("账号限速不能为负数，0 表示不限"))
		return
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: store.AccountBpsKey, Value: strconv.FormatInt(req.AccountMaxBPS, 10)})
	}); err != nil {
		fail(w, 500, err)
		return
	}
	view, err := s.bandwidthView()
	respond(w, view, err)
}

// ---------- #03 拖拽排序 & #04 智能排序 ----------

func (s *Server) getQueueOrder(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.db.QueueOrder()
	respond(w, cfg, err)
}

func (s *Server) putQueueOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode            string `json:"mode"`
		StarvationGuard *bool  `json:"starvation_guard"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	cur, err := s.db.QueueOrder()
	if err != nil {
		fail(w, 500, err)
		return
	}
	guard := cur.StarvationGuard
	if req.StarvationGuard != nil {
		guard = *req.StarvationGuard
	}
	var saved store.QueueOrderConfig
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		saved, e = tx.SaveQueueOrder(req.Mode, guard)
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, saved, nil)
}

// resumeClaiming 解除完成后动作设置的领取门禁，不影响手动暂停。
func (s *Server) resumeClaiming(w http.ResponseWriter, r *http.Request) {
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.SetClaimPaused(false) }); err != nil {
		fail(w, 500, err)
		return
	}
	s.hub.broadcast("task_status", M{"claim_paused": false})
	respond(w, M{"ok": true, "claim_paused": false}, nil)
}

func (s *Server) reorderQueue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TaskID   int64 `json:"task_id"`
		BeforeID int64 `json:"before_id"`
		AfterID  int64 `json:"after_id"`
		Revision int64 `json:"revision"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.TaskID < 1 || req.BeforeID < 0 || req.AfterID < 0 || req.Revision < 0 {
		fail(w, 400, errors.New("任务编号或版本无效"))
		return
	}
	var rank, revision int64
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		rank, revision, e = tx.ReorderTask(req.TaskID, req.BeforeID, req.AfterID, req.Revision)
		return e
	})
	switch {
	case errors.Is(err, store.ErrQueueConflict) || errors.Is(err, store.ErrStale):
		failCode(w, 409, "queue_conflict", "队列版本或任务状态已变化，请刷新后重试")
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, errors.New("任务不存在"))
	case err != nil:
		fail(w, 400, err)
	default:
		respond(w, M{"ok": true, "manual_rank": rank, "revision": revision}, nil)
	}
}

// ---------- #05 剩余时间预估 ----------

func (s *Server) queueEstimateView() (store.QueueEstimate, error) {
	return s.db.QueueEstimate(time.Now())
}

func (s *Server) getQueueEstimate(w http.ResponseWriter, r *http.Request) {
	est, err := s.queueEstimateView()
	respond(w, est, err)
}

// ---------- #06 任务分组 ----------

func validGroupBy(by string) bool {
	switch by {
	case "source", "intake", "date", "category":
		return true
	}
	return false
}

func (s *Server) getQueueGroups(w http.ResponseWriter, r *http.Request) {
	by := r.URL.Query().Get("by")
	if by == "" {
		by = "source"
	}
	if !validGroupBy(by) {
		fail(w, 400, errors.New("不支持的分组维度"))
		return
	}
	scope := r.URL.Query().Get("scope")
	items, err := s.db.TaskGroupSummaries(by, scope)
	respond(w, M{"by": by, "items": items}, err)
}

func (s *Server) groupAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GroupBy  string `json:"group_by"`
		GroupKey string `json:"group_key"`
		Action   string `json:"action"`
		Scope    string `json:"scope"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if !validGroupBy(req.GroupBy) {
		fail(w, 400, errors.New("不支持的分组维度"))
		return
	}
	switch req.Action {
	case "pause", "resume", "cancel", "retry":
	default:
		fail(w, 400, errors.New("不支持的整组操作"))
		return
	}
	// 先冻结符合筛选的 ID，执行期间新增任务不受影响。
	ids, err := s.db.TaskGroupIDs(req.GroupBy, req.GroupKey, req.Scope)
	if err != nil {
		fail(w, 400, err)
		return
	}
	var affected, skipped int64
	for _, id := range ids {
		if r.Context().Err() != nil {
			break
		}
		opts := taskOptions{}
		if req.Action == "pause" {
			opts.Immediate = false
		}
		if err := s.changeTask(r.Context(), id, req.Action, opts); err != nil {
			if errors.Is(err, store.ErrStale) || errors.Is(err, sql.ErrNoRows) {
				skipped++
				continue
			}
			skipped++
			continue
		}
		affected++
	}
	if counts, e := s.db.TaskCounts(); e == nil {
		s.hub.broadcast("task_status", M{"counts": counts})
	}
	respond(w, M{"affected": affected, "skipped": skipped}, nil)
}

// ---------- #08 每日下载额度 ----------

func (s *Server) getQuota(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.db.Quota()
	respond(w, cfg, err)
}

func (s *Server) putQuota(w http.ResponseWriter, r *http.Request) {
	var cfg store.QuotaConfig
	if err := decode(r, &cfg); err != nil {
		fail(w, 400, err)
		return
	}
	var saved store.QuotaConfig
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		saved, e = tx.SaveQuota(cfg)
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, saved, nil)
}

func (s *Server) getQuotaUsage(w http.ResponseWriter, r *http.Request) {
	usage, err := s.db.QuotaUsage(time.Now(), s.extAccountID())
	respond(w, usage, err)
}

// ---------- #10 下载完成后动作 ----------

func (s *Server) listCompletionActions(w http.ResponseWriter, r *http.Request) {
	items, err := s.db.CompletionActions()
	respond(w, M{"items": items}, err)
}

func (s *Server) createCompletionAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope    string   `json:"scope"`
		GroupBy  string   `json:"group_by"`
		GroupKey string   `json:"group_key"`
		TaskIDs  []int64  `json:"task_ids"`
		Trigger  string   `json:"trigger"`
		Actions  []string `json:"actions"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	if req.Scope == "" {
		req.Scope = "current_active"
	}
	var ids []int64
	var err error
	switch {
	case len(req.TaskIDs) > 0:
		ids = req.TaskIDs
	case req.Scope == "group":
		if !validGroupBy(req.GroupBy) {
			fail(w, 400, errors.New("不支持的分组维度"))
			return
		}
		ids, err = s.db.TaskGroupIDs(req.GroupBy, req.GroupKey, "active")
	case req.Scope == "current_active":
		ids, err = s.db.TaskIDsByStatuses([]string{"pending", "downloading", "moving", "paused"})
	default:
		fail(w, 400, errors.New("快照范围无效"))
		return
	}
	if err != nil {
		fail(w, 500, err)
		return
	}
	s.ensureWave2A()
	account := s.extAccountID()
	var saved store.CompletionAction
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		saved, e = tx.CreateCompletionAction(account, req.Scope, ids, req.Trigger, req.Actions)
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, saved, nil)
}

func (s *Server) deleteCompletionAction(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.DeleteCompletionAction(id) })
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, errors.New("动作不存在或已执行完成"))
		return
	}
	respond(w, M{"ok": true}, err)
}

// ---------- #43 智能并发调节 ----------

func (s *Server) getAdaptiveConcurrency(w http.ResponseWriter, r *http.Request) {
	view, err := s.db.Adaptive()
	respond(w, view, err)
}

func (s *Server) putAdaptiveConcurrency(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled  bool `json:"enabled"`
		MinLimit int  `json:"min_limit"`
		MaxLimit int  `json:"max_limit"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	var saved store.AdaptiveView
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		var e error
		saved, e = tx.SaveAdaptive(req.Enabled, req.MinLimit, req.MaxLimit)
		return e
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, saved, nil)
}

// ---------- 共用小工具 ----------

// activeForwarderConns 汇总当前实例受控转发连接数（近似值，供展示）。
func activeForwarderConns() int {
	return downloader.ActiveForwarderConns()
}
