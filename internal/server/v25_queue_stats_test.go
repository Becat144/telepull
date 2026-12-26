package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func decodeBodyJSON[T any](t *testing.T, raw string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("json unmarshal failed: %v\nbody=%s", err, raw)
	}
	return out
}

func allWeekSlots(mode string, limit int, maxBPS int64) []store.ScheduleSlot {
	slots := make([]store.ScheduleSlot, 0, 7)
	for wd := 0; wd < 7; wd++ {
		slots = append(slots, store.ScheduleSlot{
			Weekday:  wd,
			StartMin: 0,
			EndMin:   1440,
			Mode:     mode,
			Limit:    limit,
			MaxBPS:   maxBPS,
		})
	}
	return slots
}

// TestV25QueueStats_ScheduleAndManualPause 验证 #01 分时段调度与手动暂停优先级。
func TestV25QueueStats_ScheduleAndManualPause(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	// 1. 默认禁用状态
	initSched := decodeBodyJSON[store.ScheduleConfig](t, f.request("GET", "schedule", "", 200))
	if initSched.Enabled {
		t.Fatalf("expected schedule disabled by default, got %+v", initSched)
	}

	// 2. 拒绝非法 IANA 时区与重叠时段
	f.request("PUT", "schedule", `{"enabled":true,"timezone":"Mars/Olympus_Mons","slots":[]}`, 400)
	f.request("PUT", "schedule", `{"enabled":true,"timezone":"UTC","slots":[
		{"weekday":1,"start_min":60,"end_min":240,"mode":"full"},
		{"weekday":1,"start_min":180,"end_min":360,"mode":"limited","limit":1,"max_bps":1048576}
	]}`, 400)
	// 跨午夜拆分后在次日产生重叠也必须拒绝
	f.request("PUT", "schedule", `{"enabled":true,"timezone":"UTC","slots":[
		{"weekday":1,"start_min":1320,"end_min":300,"mode":"limited","limit":1},
		{"weekday":2,"start_min":120,"end_min":480,"mode":"full"}
	]}`, 400)

	// 3. 接受跨午夜合法时段与 [0,1440) 各模式时段（full / limited / paused）
	crossSaved := decodeBodyJSON[store.ScheduleConfig](t, f.request("PUT", "schedule", `{
		"enabled":true,
		"timezone":"UTC",
		"slots":[
			{"weekday":1,"start_min":1320,"end_min":360,"mode":"limited","limit":2,"max_bps":2097152},
			{"weekday":3,"start_min":1200,"end_min":0,"mode":"paused"}
		]
	}`, 200))
	if len(crossSaved.Slots) != 3 {
		t.Fatalf("expected cross-midnight slot split cleanly into 3 non-empty segments, got %+v", crossSaved.Slots)
	}
	// 将拆分后的配置原样回存不应报错
	reputBody, _ := json.Marshal(crossSaved)
	f.request("PUT", "schedule", string(reputBody), 200)

	// 验证 limited 生效返回
	limPayload, _ := json.Marshal(store.ScheduleConfig{
		Enabled:  true,
		Timezone: "UTC",
		Slots:    allWeekSlots("limited", 2, 4194304),
	})
	f.request("PUT", "schedule", string(limPayload), 200)
	effLim := decodeBodyJSON[store.EffectiveSchedule](t, f.request("GET", "schedule/effective", "", 200))
	if effLim.Mode != "limited" || effLim.EffectiveLimit != 2 || effLim.EffectiveBPS != 4194304 || effLim.ManualPaused {
		t.Fatalf("unexpected limited effective schedule: %+v", effLim)
	}

	// 验证 paused 时段生效返回
	pausedPayload, _ := json.Marshal(store.ScheduleConfig{
		Enabled:  true,
		Timezone: "UTC",
		Slots:    allWeekSlots("paused", 0, 0),
	})
	f.request("PUT", "schedule", string(pausedPayload), 200)
	effPaused := decodeBodyJSON[store.EffectiveSchedule](t, f.request("GET", "schedule/effective", "", 200))
	if effPaused.Mode != "paused" || effPaused.PauseReason != "schedule" {
		t.Fatalf("unexpected paused effective schedule: %+v", effPaused)
	}

	// 4. full 时段内触发手动暂停：manual_paused=true 且 mode="paused"，恢复后回到 full
	fullPayload, _ := json.Marshal(store.ScheduleConfig{
		Enabled:  true,
		Timezone: "UTC",
		Slots:    allWeekSlots("full", 0, 0),
	})
	f.request("PUT", "schedule", string(fullPayload), 200)
	effFull := decodeBodyJSON[store.EffectiveSchedule](t, f.request("GET", "schedule/effective", "", 200))
	if effFull.Mode != "full" || effFull.ManualPaused {
		t.Fatalf("expected full mode before manual pause, got %+v", effFull)
	}

	f.request("POST", "downloader/pause", `{"mode":"immediate"}`, 200)
	effManual := decodeBodyJSON[store.EffectiveSchedule](t, f.request("GET", "schedule/effective", "", 200))
	if !effManual.ManualPaused || effManual.Mode != "paused" || effManual.PauseReason != "manual" {
		t.Fatalf("expected manual pause to override full schedule slot, got %+v", effManual)
	}

	f.request("POST", "downloader/resume", `{}`, 200)
	effResumed := decodeBodyJSON[store.EffectiveSchedule](t, f.request("GET", "schedule/effective", "", 200))
	if effResumed.ManualPaused || effResumed.Mode != "full" || effResumed.PauseReason != "" {
		t.Fatalf("expected resume to restore full schedule mode, got %+v", effResumed)
	}
}

// TestV25QueueStats_BandwidthAndAdaptiveConcurrency 验证 #02 多级带宽上限与 #43 智能并发边界。
func TestV25QueueStats_BandwidthAndAdaptiveConcurrency(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	// 配置全天 limited 时段限速 5 MiB/s (5_242_880 B/s)
	schedPayload, _ := json.Marshal(store.ScheduleConfig{
		Enabled:  true,
		Timezone: "UTC",
		Slots:    allWeekSlots("limited", 3, 5_242_880),
	})
	f.request("PUT", "schedule", string(schedPayload), 200)

	// 负数拒绝
	f.request("PUT", "profiles/bandwidth", `{"global_max_bps":-1}`, 400)
	f.request("PUT", "bandwidth", `{"account_max_bps":-100}`, 400)

	// 全局 8 MiB/s，账号 3 MiB/s，时段 5 MiB/s -> effective_bps 取正数最小值 3 MiB/s
	f.request("PUT", "profiles/bandwidth", `{"global_max_bps":8388608}`, 200)
	bw := decodeBodyJSON[map[string]any](t, f.request("PUT", "bandwidth", `{"account_max_bps":3145728}`, 200))
	if int64(bw["effective_bps"].(float64)) != 3145728 ||
		int64(bw["global_max_bps"].(float64)) != 8388608 ||
		int64(bw["schedule_bps"].(float64)) != 5242880 ||
		bw["active"] != true {
		t.Fatalf("unexpected bandwidth view (min=account): %+v", bw)
	}

	// 账号不限 (0) 时，取全局 8 MiB/s 与时段 5 MiB/s 的正数最小值 5 MiB/s
	f.request("PUT", "bandwidth", `{"account_max_bps":0}`, 200)
	bw2 := decodeBodyJSON[map[string]any](t, f.request("GET", "bandwidth", "", 200))
	if int64(bw2["effective_bps"].(float64)) != 5242880 {
		t.Fatalf("expected effective_bps=5242880 when account=0, got %+v", bw2)
	}

	// 全局改小到 2 MiB/s -> effective_bps = 2 MiB/s
	f.request("PUT", "profiles/bandwidth", `{"global_max_bps":2097152}`, 200)
	bw3 := decodeBodyJSON[map[string]any](t, f.request("GET", "bandwidth", "", 200))
	if int64(bw3["effective_bps"].(float64)) != 2097152 {
		t.Fatalf("expected effective_bps=2097152 when global=2MiB/s, got %+v", bw3)
	}

	// #43 智能并发边界校验
	f.request("PUT", "adaptive-concurrency", `{"enabled":true,"min_limit":0,"max_limit":4}`, 400)
	f.request("PUT", "adaptive-concurrency", `{"enabled":true,"min_limit":5,"max_limit":3}`, 400)
	f.request("PUT", "adaptive-concurrency", `{"enabled":true,"min_limit":1,"max_limit":64}`, 400)

	adSaved := decodeBodyJSON[store.AdaptiveView](t, f.request("PUT", "adaptive-concurrency", `{"enabled":true,"min_limit":2,"max_limit":8}`, 200))
	if !adSaved.Enabled || adSaved.MinLimit != 2 || adSaved.MaxLimit != 8 || adSaved.CurrentLimit != 2 {
		t.Fatalf("unexpected saved adaptive view: %+v", adSaved)
	}
	adGot := decodeBodyJSON[store.AdaptiveView](t, f.request("GET", "adaptive-concurrency", "", 200))
	if !adGot.Enabled || adGot.MinLimit != 2 || adGot.MaxLimit != 8 || adGot.CurrentLimit != 2 {
		t.Fatalf("unexpected fetched adaptive view: %+v", adGot)
	}
}

// TestV25QueueStats_ReorderSmartSortAndGroups 验证 #03 拖拽重排、#04 智能排序、#05 ETA 预估与 #06 分组批量控制。
func TestV25QueueStats_ReorderSmartSortAndGroups(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	// 先暂停全局下载器，防止后台 worker 在测试中途抢占待下载任务
	f.request("POST", "downloader/pause", `{"mode":"immediate"}`, 200)

	ctx := context.Background()
	accountID := f.extAccountID()
	if accountID == 0 {
		accountID = 42
	}

	var src store.Source
	var id1, id2, id3 int64
	err := f.db.Write(ctx, func(tx *store.Tx) error {
		src = store.Source{
			AccountID:       accountID,
			PeerKey:         "channel:1",
			PeerType:        "channel",
			RawPeerID:       1,
			TDLChatArg:      "1",
			Title:           "演示频道",
			Enabled:         true,
			PollIntervalSec: 300,
			TargetDir:       f.cfg.AllowedRoots[0],
			MediaMode:       "flat",
			FilterRulesJSON: "{}",
		}
		if err := tx.SaveSource(&src); err != nil {
			return err
		}
		var e error
		id1, e = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: 101,
			FileName: "large_30m.mp4", FileSize: 30 << 20, MsgDate: 1700000100,
			ResolvedTargetDir: f.cfg.AllowedRoots[0], IntakeID: "intake-alpha", ResolvedCategory: "纪录片",
		}})
		if e != nil {
			return e
		}
		id2, e = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: 102,
			FileName: "small_5m.mp4", FileSize: 5 << 20, MsgDate: 1700000300,
			ResolvedTargetDir: f.cfg.AllowedRoots[0], IntakeID: "intake-alpha", ResolvedCategory: "纪录片",
		}})
		if e != nil {
			return e
		}
		id3, e = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: 103,
			FileName: "mid_15m.mp4", FileSize: 15 << 20, MsgDate: 1700000200,
			ResolvedTargetDir: f.cfg.AllowedRoots[0], IntakeID: "intake-alpha", ResolvedCategory: "纪录片",
		}})
		return e
	})
	if err != nil {
		t.Fatalf("seed tasks failed: %v", err)
	}

	// #04 智能排序：读取默认、拒绝非法模式、切换 small_first + starvation_guard
	ord0 := decodeBodyJSON[store.QueueOrderConfig](t, f.request("GET", "queue/order", "", 200))
	if ord0.Mode != "fifo" || !ord0.StarvationGuard {
		t.Fatalf("unexpected initial queue order: %+v", ord0)
	}
	f.request("PUT", "queue/order", `{"mode":"invalid_mode"}`, 400)

	ordSmall := decodeBodyJSON[store.QueueOrderConfig](t, f.request("PUT", "queue/order", `{"mode":"small_first","starvation_guard":false}`, 200))
	if ordSmall.Mode != "small_first" || ordSmall.StarvationGuard || ordSmall.Revision <= ord0.Revision {
		t.Fatalf("unexpected small_first order config: %+v", ordSmall)
	}

	pendingIDs := func() []int64 {
		t.Helper()
		resp := decodeBodyJSON[struct {
			Items []store.Task `json:"items"`
		}](t, f.request("GET", "tasks?scope=active&status=pending", "", 200))
		ids := make([]int64, 0, len(resp.Items))
		for _, item := range resp.Items {
			ids = append(ids, item.ID)
		}
		return ids
	}

	// small_first 顺序应为 id2 (5MB) -> id3 (15MB) -> id1 (30MB)
	if got := pendingIDs(); len(got) != 3 || got[0] != id2 || got[1] != id3 || got[2] != id1 {
		t.Fatalf("expected small_first order [%d,%d,%d], got %v", id2, id3, id1, got)
	}

	// 切换为 manual 模式并开启 starvation_guard
	ordManual := decodeBodyJSON[store.QueueOrderConfig](t, f.request("PUT", "queue/order", `{"mode":"manual","starvation_guard":true}`, 200))
	if !ordManual.StarvationGuard || ordManual.Mode != "manual" {
		t.Fatalf("unexpected manual order config: %+v", ordManual)
	}

	// #03 拖拽重排：将任务 3 移动到任务 1 之前（after_id = id1），递增 revision
	reorderBody := fmt.Sprintf(`{"task_id":%d,"after_id":%d,"revision":%d}`, id3, id1, ordManual.Revision)
	reorderRes := decodeBodyJSON[struct {
		OK         bool  `json:"ok"`
		ManualRank int64 `json:"manual_rank"`
		Revision   int64 `json:"revision"`
	}](t, f.request("POST", "queue/reorder", reorderBody, 200))
	if !reorderRes.OK || reorderRes.Revision != ordManual.Revision+1 {
		t.Fatalf("expected revision=%d, got %+v", ordManual.Revision+1, reorderRes)
	}
	if got := pendingIDs(); len(got) != 3 || got[0] != id3 || got[1] != id1 || got[2] != id2 {
		t.Fatalf("expected reordered manual tasks [%d,%d,%d], got %v", id3, id1, id2, got)
	}

	// 过期 revision 提交必须返回 409 Conflict
	f.request("POST", "queue/reorder", reorderBody, 409)

	// #05 Dashboard 与 queue/estimate 必须包含 eta_sec 字段
	dashRaw := f.request("GET", "dashboard", "", 200)
	if !strings.Contains(dashRaw, `"eta_sec":`) {
		t.Fatalf("expected dashboard JSON to contain eta_sec field, got %s", dashRaw)
	}
	var dashMap map[string]any
	if err := json.Unmarshal([]byte(dashRaw), &dashMap); err != nil {
		t.Fatal(err)
	}
	qe, ok := dashMap["queue_estimate"].(map[string]any)
	if !ok {
		t.Fatalf("dashboard missing queue_estimate object: %v", dashRaw)
	}
	if _, exists := qe["eta_sec"]; !exists {
		t.Fatalf("queue_estimate missing eta_sec key: %+v", qe)
	}
	estRaw := f.request("GET", "queue/estimate", "", 200)
	if !strings.Contains(estRaw, `"eta_sec":`) {
		t.Fatalf("expected queue/estimate JSON to contain eta_sec, got %s", estRaw)
	}

	// #06 任务分组查询与整组暂停 / 恢复 / 取消清理
	grpResp := decodeBodyJSON[struct {
		By    string                   `json:"by"`
		Items []store.TaskGroupSummary `json:"items"`
	}](t, f.request("GET", "queue/groups?by=intake&scope=active", "", 200))
	if grpResp.By != "intake" || len(grpResp.Items) != 1 || grpResp.Items[0].GroupKey != "intake-alpha" || grpResp.Items[0].PendingCount != 3 {
		t.Fatalf("unexpected intake group summary: %+v", grpResp)
	}

	pauseGrp := decodeBodyJSON[map[string]int64](t, f.request("POST", "queue/groups/action", `{"group_by":"intake","group_key":"intake-alpha","action":"pause","scope":"active"}`, 200))
	if pauseGrp["affected"] != 3 {
		t.Fatalf("expected 3 tasks paused in group, got %+v", pauseGrp)
	}
	for _, id := range []int64{id1, id2, id3} {
		task, err := f.db.Task(id)
		if err != nil || task.Status != "paused" {
			t.Fatalf("expected task %d paused, got %+v (err=%v)", id, task, err)
		}
	}

	resumeGrp := decodeBodyJSON[map[string]int64](t, f.request("POST", "queue/groups/action", `{"group_by":"intake","group_key":"intake-alpha","action":"resume","scope":"active"}`, 200))
	if resumeGrp["affected"] != 3 {
		t.Fatalf("expected 3 tasks resumed in group, got %+v", resumeGrp)
	}
	for _, id := range []int64{id1, id2, id3} {
		task, err := f.db.Task(id)
		if err != nil || task.Status != "pending" {
			t.Fatalf("expected task %d pending after group resume, got %+v (err=%v)", id, task, err)
		}
	}

	cancelGrp := decodeBodyJSON[map[string]int64](t, f.request("POST", "queue/groups/action", `{"group_by":"intake","group_key":"intake-alpha","action":"cancel","scope":"active"}`, 200))
	if cancelGrp["affected"] != 3 {
		t.Fatalf("expected 3 tasks cancelled in group, got %+v", cancelGrp)
	}
	for _, id := range []int64{id1, id2, id3} {
		f.request("DELETE", fmt.Sprintf("tasks/%d", id), `{"delete_files":false,"clear_dedup":true}`, 200)
	}
	grpAfterDel := decodeBodyJSON[struct {
		Items []store.TaskGroupSummary `json:"items"`
	}](t, f.request("GET", "queue/groups?by=intake&scope=active", "", 200))
	if len(grpAfterDel.Items) != 0 {
		t.Fatalf("expected empty active groups after cancel+delete, got %+v", grpAfterDel.Items)
	}
}

// TestV25QueueStats_DailyQuotaAndCompletionActions 验证 #08 每日额度记账防重与 #10 完成后动作。
func TestV25QueueStats_DailyQuotaAndCompletionActions(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	f.request("POST", "downloader/pause", `{"mode":"immediate"}`, 200)

	// #08 每日额度配置与查询
	f.request("PUT", "quota", `{"enabled":true,"max_files_per_day":-1,"max_bytes_per_day":100}`, 400)
	qCfg := decodeBodyJSON[store.QuotaConfig](t, f.request("PUT", "quota", `{"enabled":true,"max_files_per_day":2,"max_bytes_per_day":1000}`, 200))
	if !qCfg.Enabled || qCfg.MaxFilesPerDay != 2 || qCfg.MaxBytesPerDay != 1000 {
		t.Fatalf("unexpected saved quota config: %+v", qCfg)
	}
	qGot := decodeBodyJSON[store.QuotaConfig](t, f.request("GET", "quota", "", 200))
	if qGot != qCfg {
		t.Fatalf("GET /api/quota mismatch: %+v vs %+v", qGot, qCfg)
	}

	accountID := f.extAccountID()
	day, resetAt, err := f.db.QuotaDay(time.Now())
	if err != nil || day == "" || resetAt <= time.Now().Unix() {
		t.Fatalf("unexpected QuotaDay: day=%q resetAt=%d err=%v", day, resetAt, err)
	}

	// 验证 QuotaRoom / ReserveQuota (重试幂等防重复计费) / BumpQuotaOversized / SettleQuota / ReleaseQuota
	filesRoom, bytesRoom, maxBytes, enabled, err := f.db.QuotaRoom(accountID, day)
	if err != nil || !enabled || filesRoom != 2 || bytesRoom != 1000 || maxBytes != 1000 {
		t.Fatalf("unexpected initial QuotaRoom: files=%d bytes=%d max=%d enabled=%v err=%v", filesRoom, bytesRoom, maxBytes, enabled, err)
	}

	ctx := context.Background()
	// 单文件超过整日预算 -> ErrQuotaOversized + BumpQuotaOversized
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		if rErr := tx.ReserveQuota(accountID, day, 9001, 2500); !errors.Is(rErr, store.ErrQuotaOversized) {
			return fmt.Errorf("expected ErrQuotaOversized, got %v", rErr)
		}
		return tx.BumpQuotaOversized(day)
	})
	if err != nil {
		t.Fatal(err)
	}

	// 首次预留任务 1 (600B)，并在重试时再次对同一任务调用 ReserveQuota -> 不得重复占用额度
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.ReserveQuota(accountID, day, 1001, 600); err != nil {
			return err
		}
		// 模拟同一任务重试再次预留
		return tx.ReserveQuota(accountID, day, 1001, 600)
	})
	if err != nil {
		t.Fatalf("idempotent ReserveQuota on retry failed: %v", err)
	}
	if has, err := f.db.HasQuotaReservation(1001); err != nil || !has {
		t.Fatalf("expected HasQuotaReservation(1001)=true, got %v %v", has, err)
	}

	usage1 := decodeBodyJSON[store.QuotaUsage](t, f.request("GET", "quota/usage", "", 200))
	if usage1.ReservedFiles != 1 || usage1.ReservedBytes != 600 || usage1.OversizedSkipped != 1 || usage1.NextResetAt <= 0 {
		t.Fatalf("unexpected quota usage after retry-reserve: %+v", usage1)
	}
	if usage1.RemainingFiles == nil || *usage1.RemainingFiles != 1 || usage1.RemainingBytes == nil || *usage1.RemainingBytes != 400 {
		t.Fatalf("unexpected remaining quota: %+v", usage1)
	}

	// 任务 2 请求 500B（600+500 > 1000）-> ErrQuotaExceeded；请求 400B -> 成功；随后 ReleaseQuota 释放
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		if rErr := tx.ReserveQuota(accountID, day, 1002, 500); !errors.Is(rErr, store.ErrQuotaExceeded) {
			return fmt.Errorf("expected ErrQuotaExceeded on 600+500>1000, got %v", rErr)
		}
		if err := tx.ReserveQuota(accountID, day, 1002, 400); err != nil {
			return err
		}
		// 文件数已满 2，任务 3 即使 1B 也应返回 ErrQuotaExceeded
		if rErr := tx.ReserveQuota(accountID, day, 1003, 1); !errors.Is(rErr, store.ErrQuotaExceeded) {
			return fmt.Errorf("expected ErrQuotaExceeded on file count > 2, got %v", rErr)
		}
		if err := tx.SettleQuota(1001); err != nil {
			return err
		}
		return tx.ReleaseQuota(1002)
	})
	if err != nil {
		t.Fatal(err)
	}

	usage2 := decodeBodyJSON[store.QuotaUsage](t, f.request("GET", "quota/usage", "", 200))
	if usage2.SettledFiles != 1 || usage2.SettledBytes != 600 || usage2.ReservedFiles != 0 || usage2.ReservedBytes != 0 {
		t.Fatalf("unexpected quota usage after settle+release: %+v", usage2)
	}

	// #10 完成后动作持久化、查询、执行与删除
	var src store.Source
	var taskA, taskB int64
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		src = store.Source{
			AccountID: accountID, PeerKey: "channel:1", PeerType: "channel", RawPeerID: 1, TDLChatArg: "1",
			Title: "演示频道", Enabled: true, PollIntervalSec: 300, TargetDir: f.cfg.AllowedRoots[0],
			MediaMode: "flat", FilterRulesJSON: "{}",
		}
		if err := tx.SaveSource(&src); err != nil {
			return err
		}
		var e error
		taskA, e = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: 201,
			FileName: "ca1.mp4", FileSize: 1024, ResolvedTargetDir: f.cfg.AllowedRoots[0],
		}})
		if e != nil {
			return e
		}
		taskB, e = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: 202,
			FileName: "ca2.mp4", FileSize: 1024, ResolvedTargetDir: f.cfg.AllowedRoots[0],
		}})
		return e
	})
	if err != nil {
		t.Fatal(err)
	}

	// 创建两条规则：一条测试查询与删除，一条测试终态触发执行（pause_claiming + notify_summary）
	ruleToDelete := decodeBodyJSON[store.CompletionAction](t, f.request("POST", "completion-actions",
		fmt.Sprintf(`{"scope":"current_active","task_ids":[%d],"trigger":"all_succeeded","actions":["notify_summary","reorg_preview"]}`, taskB), 200))
	ruleToRun := decodeBodyJSON[store.CompletionAction](t, f.request("POST", "completion-actions",
		fmt.Sprintf(`{"scope":"current_active","task_ids":[%d],"trigger":"all_terminal","actions":["pause_claiming","notify_summary"]}`, taskA), 200))

	listResp := decodeBodyJSON[struct {
		Items []store.CompletionAction `json:"items"`
	}](t, f.request("GET", "completion-actions", "", 200))
	if len(listResp.Items) != 2 {
		t.Fatalf("expected 2 completion actions persisted, got %+v", listResp.Items)
	}

	f.request("DELETE", fmt.Sprintf("completion-actions/%d", ruleToDelete.ID), "", 200)

	// 将 taskA 推进到取消终态（满足 all_terminal）并触发完成后动作执行
	f.request("POST", fmt.Sprintf("tasks/%d/cancel", taskA), `{}`, 200)
	f.dl.ProcessCompletionActions(ctx)

	claimPaused, err := f.db.ClaimPaused()
	if err != nil || !claimPaused {
		t.Fatalf("expected pause_claiming completion action to set claim_paused=true, got %v (err=%v)", claimPaused, err)
	}
	listAfterRun := decodeBodyJSON[struct {
		Items []store.CompletionAction `json:"items"`
	}](t, f.request("GET", "completion-actions", "", 200))
	if len(listAfterRun.Items) != 1 || listAfterRun.Items[0].ID != ruleToRun.ID || listAfterRun.Items[0].State != "done" {
		t.Fatalf("expected ruleToRun state='done', got %+v", listAfterRun.Items)
	}

	// 解除领取门禁
	f.request("POST", "claiming/resume", `{}`, 200)
	if claimPaused, _ := f.db.ClaimPaused(); claimPaused {
		t.Fatalf("expected claim_paused=false after POST /api/claiming/resume")
	}
}

// TestV25QueueStats_ImportExportBackupAndStatsReports 验证 #09 导入导出、#46 无密钥备份恢复、#47 统计与 #48 日报周报。
func TestV25QueueStats_ImportExportBackupAndStatsReports(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	f.request("POST", "downloader/pause", `{"mode":"immediate"}`, 200)

	// 1. #09 BOM 文本导入预览与幂等提交（首行带 UTF-8 BOM \xef\xbb\xbf）
	bomBody, _ := json.Marshal(map[string]string{
		"format":  "txt",
		"content": "\xef\xbb\xbfhttps://t.me/c/1/2\nhttps://t.me/c/1/3\n",
	})
	impPreview := decodeBodyJSON[struct {
		PlanID   string           `json:"plan_id"`
		Revision int64            `json:"revision"`
		Total    int              `json:"total"`
		Valid    int              `json:"valid"`
		Invalid  int              `json:"invalid"`
		Items    []taskImportItem `json:"items"`
	}](t, f.request("POST", "task-imports", string(bomBody), 200))
	if impPreview.Valid != 2 || impPreview.Invalid != 0 || len(impPreview.Items) != 2 {
		t.Fatalf("expected 2 valid items from BOM import, got %+v", impPreview)
	}
	if impPreview.Items[0].URL != "https://t.me/c/1/2" || strings.Contains(impPreview.Items[0].URL, "\xef\xbb\xbf") {
		t.Fatalf("UTF-8 BOM corrupted first imported URL: %q", impPreview.Items[0].URL)
	}
	impCommit := decodeBodyJSON[struct {
		Added int64 `json:"added"`
	}](t, f.request("POST", fmt.Sprintf("task-imports/%s/commit", impPreview.PlanID),
		fmt.Sprintf(`{"request_id":"imp-req-1","revision":%d}`, impPreview.Revision), 200))
	if impCommit.Added != 2 {
		t.Fatalf("expected 2 tasks added on import commit, got %+v", impCommit)
	}

	// 2. #09 导出 CSV 公式注入中和（=CMD, +1, -1, @SUM）与 JSON 格式校验
	ctx := context.Background()
	accountID := f.extAccountID()
	var src store.Source
	formulaNames := []string{
		`=CMD|' /C calc'!A0.mp4`,
		`+1+1.mp4`,
		`-1+2.mp4`,
		`@SUM(A1:A2).mp4`,
	}
	err := f.db.Write(ctx, func(tx *store.Tx) error {
		var e error
		src, e = tx.SourceByPeer(accountID, "channel:1")
		if e != nil {
			src = store.Source{
				AccountID: accountID, PeerKey: "channel:1", PeerType: "channel", RawPeerID: 1, TDLChatArg: "1",
				Title: "演示频道", Enabled: true, PollIntervalSec: 300, TargetDir: f.cfg.AllowedRoots[0],
				MediaMode: "flat", FilterRulesJSON: "{}",
			}
			if err := tx.SaveSource(&src); err != nil {
				return err
			}
		}
		for i, name := range formulaNames {
			_, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
				AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: int64(500 + i),
				FileName: name, FileSize: 2048, ResolvedTargetDir: f.cfg.AllowedRoots[0],
			}})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	csvRaw := f.request("GET", "task-exports?format=csv&scope=active", "", 200)
	csvRows, err := csv.NewReader(strings.NewReader(csvRaw)).ReadAll()
	if err != nil || len(csvRows) < 1+len(formulaNames) {
		t.Fatalf("failed to parse exported CSV: err=%v rows=%d raw=%s", err, len(csvRows), csvRaw)
	}
	seenNeutralized := 0
	for _, row := range csvRows[1:] {
		cell := row[1] // file_name 列
		if strings.HasPrefix(cell, "=") || strings.HasPrefix(cell, "+") || strings.HasPrefix(cell, "-") || strings.HasPrefix(cell, "@") {
			t.Fatalf("unsafe unneutralized formula prefix in exported CSV cell: %q", cell)
		}
		for _, orig := range formulaNames {
			if cell == "'"+orig {
				seenNeutralized++
			}
		}
	}
	if seenNeutralized != len(formulaNames) {
		t.Fatalf("expected all %d formula names neutralized with leading quote, got %d; csv=\n%s", len(formulaNames), seenNeutralized, csvRaw)
	}

	jsonExportRaw := f.request("GET", "task-exports?format=json&scope=active", "", 200)
	jsonExport := decodeBodyJSON[struct {
		SchemaVersion int              `json:"schema_version"`
		Items         []map[string]any `json:"items"`
	}](t, jsonExportRaw)
	if jsonExport.SchemaVersion != 1 || len(jsonExport.Items) < len(formulaNames) {
		t.Fatalf("unexpected JSON task export: %+v", jsonExport)
	}

	// 3. #46 配置备份导出（零敏感凭据泄漏）
	const (
		fakeBotToken    = "99887766:AAFakeSecretBotTokenValue123456"
		fakeWebhook     = "https://hooks.example.com/secret-webhook-key-xyz"
		fakeProxySecret = "superSecretProxyPass99"
	)
	f.request("PUT", "notifications", fmt.Sprintf(`{
		"config":{
			"enabled":true,
			"telegram_enabled":true,
			"telegram_bot_token":%q,
			"telegram_chat_id":"123456",
			"webhook_enabled":true,
			"webhook_provider":"generic",
			"webhook_url":%q,
			"batch_window_sec":0,
			"events":["completed"]
		},
		"keep_secrets":false
	}`, fakeBotToken, fakeWebhook), 200)
	f.request("PUT", "telegram/proxy", fmt.Sprintf(`{"proxy_url":"socks5://proxyuser:%s@127.0.0.1:1080"}`, fakeProxySecret), 200)

	// 先把现有订阅源水位设为已初始化且 last_seen_msg_id=777，随后验证恢复不破坏水位
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		cur, err := tx.Source(src.ID)
		if err != nil {
			return err
		}
		cur.WatermarkInitialized = true
		cur.LastSeenMsgID = 777
		cur.Enabled = true
		if err := tx.SaveSource(&cur); err != nil {
			return err
		}
		return tx.AdvanceWatermark(cur.ID, 777)
	})
	if err != nil {
		t.Fatal(err)
	}

	backupRaw := f.request("GET", "config-backup", "", 200)
	pwRow, err := f.db.Setting("admin_password_hash")
	if err != nil || pwRow.Value == "" {
		t.Fatalf("expected admin_password_hash in store, err=%v", err)
	}
	forbiddenSecrets := []string{
		"test-12345",
		pwRow.Value,
		"$2a$",
		"argon2id",
		fakeBotToken,
		fakeWebhook,
		fakeProxySecret,
		"proxyuser",
	}
	for _, secret := range forbiddenSecrets {
		if secret != "" && strings.Contains(backupRaw, secret) {
			t.Fatalf("config backup leaked sensitive value %q!\nbackup=%s", secret, backupRaw)
		}
	}

	// 4. #46 配置恢复预检、旧目录重映射到 AllowedRoots[0]、保留现有水位、请求号幂等重放与异参 409
	backupMap := decodeBodyJSON[map[string]any](t, backupRaw)
	aliases, ok := backupMap["source_aliases"].([]any)
	if !ok || len(aliases) == 0 {
		t.Fatalf("expected source_aliases in backup: %s", backupRaw)
	}
	alias0 := aliases[0].(map[string]any)
	alias0["target_dir"] = "/old_nas/downloads/chan1"
	alias0["title"] = "恢复后的演示频道"
	settingsMap := backupMap["settings"].(map[string]any)
	settingsMap["default_target"] = "/old_nas/downloads"
	delete(backupMap, "checksum")
	backupMap["checksum"] = sha256Hex(mustJSON(backupMap))

	previewReq1, _ := json.Marshal(map[string]any{
		"backup":        backupMap,
		"path_mappings": map[string]string{},
	})
	prev1 := decodeBodyJSON[struct {
		PlanID        string   `json:"plan_id"`
		Revision      int64    `json:"revision"`
		Valid         bool     `json:"valid"`
		UnmappedPaths []string `json:"unmapped_paths"`
	}](t, f.request("POST", "config-restores", string(previewReq1), 200))
	if !prev1.Valid || len(prev1.UnmappedPaths) == 0 {
		t.Fatalf("expected valid checksum with unmapped_paths detected, got %+v", prev1)
	}

	commitPayloadMap := map[string]any{
		"request_id": "restore-req-001",
		"revision":   prev1.Revision,
		"path_mappings": map[string]string{
			"/old_nas/downloads": f.cfg.AllowedRoots[0],
		},
		"merge_mode": "overwrite_settings",
	}
	commitBody, _ := json.Marshal(commitPayloadMap)
	commitRes1 := decodeBodyJSON[struct {
		Applied        bool  `json:"applied"`
		SourcesUpdated int64 `json:"sources_updated"`
	}](t, f.request("POST", fmt.Sprintf("config-restores/%s/commit", prev1.PlanID), string(commitBody), 200))
	if !commitRes1.Applied || commitRes1.SourcesUpdated < 1 {
		t.Fatalf("expected config restore applied with updated source, got %+v", commitRes1)
	}

	// 验证目录已重映射到 AllowedRoots[0] 且已有水位完整保留
	restoredSrc, err := f.db.Source(src.ID)
	if err != nil {
		t.Fatal(err)
	}
	expectedDir := filepath.Join(f.cfg.AllowedRoots[0], "chan1")
	if filepath.Clean(restoredSrc.TargetDir) != filepath.Clean(expectedDir) {
		t.Fatalf("expected remapped source target_dir %q, got %q", expectedDir, restoredSrc.TargetDir)
	}
	if !restoredSrc.WatermarkInitialized || restoredSrc.LastSeenMsgID != 777 {
		t.Fatalf("expected source watermark preserved (true, 777), got (%v, %d)", restoredSrc.WatermarkInitialized, restoredSrc.LastSeenMsgID)
	}
	gotSettings := decodeBodyJSON[Settings](t, f.request("GET", "settings", "", 200))
	if filepath.Clean(gotSettings.DefaultTarget) != filepath.Clean(f.cfg.AllowedRoots[0]) {
		t.Fatalf("expected remapped settings.default_target %q, got %q", f.cfg.AllowedRoots[0], gotSettings.DefaultTarget)
	}

	// 同 request_id 同载荷幂等重放 -> 200 且结果一致
	commitResReplay := decodeBodyJSON[struct {
		Applied        bool  `json:"applied"`
		SourcesUpdated int64 `json:"sources_updated"`
	}](t, f.request("POST", fmt.Sprintf("config-restores/%s/commit", prev1.PlanID), string(commitBody), 200))
	if commitResReplay != commitRes1 {
		t.Fatalf("idempotent replay mismatch: %+v vs %+v", commitResReplay, commitRes1)
	}

	// 同 request_id 异参数重放 -> 409 Conflict
	conflictPayloadMap := map[string]any{
		"request_id": "restore-req-001",
		"revision":   prev1.Revision,
		"path_mappings": map[string]string{
			"/old_nas/downloads": f.cfg.AllowedRoots[0],
		},
		"merge_mode": "merge",
	}
	conflictBody, _ := json.Marshal(conflictPayloadMap)
	f.request("POST", fmt.Sprintf("config-restores/%s/commit", prev1.PlanID), string(conflictBody), 409)

	// 5. #47 统计聚合查询（写入进度与成功/失败终态事件）
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		tOk := store.Task{ID: 7001, AccountID: accountID, SourceID: src.ID, AttemptID: 1, FileSize: 10 << 20}
		tFail := store.Task{ID: 7002, AccountID: accountID, SourceID: src.ID, AttemptID: 1, FileSize: 4 << 20}
		if err := tx.RecordTransferProgress(tOk, "download", 10<<20, 10<<20); err != nil {
			return err
		}
		if err := tx.RecordTransferTerminal(tOk, "download", "completed"); err != nil {
			return err
		}
		if err := tx.RecordTransferProgress(tFail, "download", 2<<20, 2<<20); err != nil {
			return err
		}
		return tx.RecordTransferTerminal(tFail, "download", "failed")
	})
	if err != nil {
		t.Fatal(err)
	}

	statsResp := decodeBodyJSON[struct {
		Bucket  string `json:"bucket"`
		Summary struct {
			IngestedFiles         int64   `json:"ingested_files"`
			IngestedBytes         int64   `json:"ingested_bytes"`
			TransferDownloadBytes int64   `json:"transfer_download_bytes"`
			SuccessCount          int64   `json:"success_count"`
			FailCount             int64   `json:"fail_count"`
			SuccessRate           float64 `json:"success_rate"`
		} `json:"summary"`
		Series     []map[string]any `json:"series"`
		TopSources []struct {
			SourceID      int64  `json:"source_id"`
			Title         string `json:"title"`
			IngestedFiles int64  `json:"ingested_files"`
			IngestedBytes int64  `json:"ingested_bytes"`
		} `json:"top_sources"`
	}](t, f.request("GET", "stats?range=7d&bucket=day", "", 200))

	if statsResp.Bucket != "day" ||
		statsResp.Summary.IngestedFiles != 1 ||
		statsResp.Summary.IngestedBytes != 10<<20 ||
		statsResp.Summary.TransferDownloadBytes != 12<<20 ||
		statsResp.Summary.SuccessCount != 1 ||
		statsResp.Summary.FailCount != 1 ||
		statsResp.Summary.SuccessRate != 0.5 {
		t.Fatalf("unexpected stats summary: %+v", statsResp.Summary)
	}
	if len(statsResp.Series) == 0 || len(statsResp.TopSources) == 0 || statsResp.TopSources[0].SourceID != src.ID {
		t.Fatalf("expected non-empty series and top_sources for source %d, got series=%d top=%+v", src.ID, len(statsResp.Series), statsResp.TopSources)
	}

	// 6. #48 下载日报/周报配置、中文摘要预览与立即发送投递回执
	repSched := decodeBodyJSON[reportSchedule](t, f.request("PUT", "reports/schedule", `{
		"enabled":true,
		"daily_enabled":true,
		"weekly_enabled":true,
		"send_hour":8,
		"send_minute":30,
		"timezone":"Asia/Shanghai",
		"channels":["default"],
		"send_empty":true,
		"include_source_names":true
	}`, 200))
	if !repSched.Enabled || repSched.SendHour != 8 || repSched.SendMinute != 30 {
		t.Fatalf("unexpected report schedule: %+v", repSched)
	}

	// 在昨日统计窗口内写入一条已完成历史任务，验证日报统计数字与中文摘要
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	pStart, _ := store.ReportPeriod(time.Now(), false, shanghai)
	yesterdayDoneAt := pStart.Add(2 * time.Hour).Unix()
	err = f.db.Write(ctx, func(tx *store.Tx) error {
		tid, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: 888,
			FileName: "yesterday.mp4", FileSize: 8 << 20, MsgDate: yesterdayDoneAt,
			ResolvedTargetDir: f.cfg.AllowedRoots[0],
		}})
		if err != nil {
			return err
		}
		var b store.Batch
		b.Namespace = "default"
		b.Status = "running"
		if err := tx.SaveBatch(&b); err != nil {
			return err
		}
		fence, err := tx.StartTask(tid, b.ID)
		if err != nil {
			return err
		}
		sha := strings.Repeat("a", 64)
		finalPath := filepath.Join(f.cfg.AllowedRoots[0], "yesterday.mp4")
		if err := tx.Verify(fence, 8<<20, sha); err != nil {
			return err
		}
		if err := tx.SetIntent(fence, finalPath, finalPath, 0); err != nil {
			return err
		}
		if err := tx.Published(fence, finalPath); err != nil {
			return err
		}
		return tx.Complete(fence)
	})
	if err != nil {
		t.Fatal(err)
	}

	previewRep := decodeBodyJSON[struct {
		Title       string `json:"title"`
		Content     string `json:"content"`
		PeriodStart int64  `json:"period_start"`
		PeriodEnd   int64  `json:"period_end"`
	}](t, f.request("POST", "reports/preview", `{"period_kind":"daily","include_source_names":true}`, 200))
	for _, needle := range []string{"下载日报", "新增入库：1 个文件", "入库容量：", "成功率：100.0%"} {
		if !strings.Contains(previewRep.Title+"\n"+previewRep.Content, needle) {
			t.Fatalf("expected Chinese report digest to contain %q, got title=%q content=%q", needle, previewRep.Title, previewRep.Content)
		}
	}

	sendRep := decodeBodyJSON[struct {
		OK          bool   `json:"ok"`
		Sent        int64  `json:"sent"`
		PeriodKind  string `json:"period_kind"`
		PeriodStart int64  `json:"period_start"`
		Channel     string `json:"channel"`
		Title       string `json:"title"`
		Content     string `json:"content"`
	}](t, f.request("POST", "reports/send-now", `{"period_kind":"daily"}`, 200))
	if !sendRep.OK || sendRep.Sent != 1 || !strings.Contains(sendRep.Title, "下载日报") || !strings.Contains(sendRep.Content, "新增入库") {
		t.Fatalf("unexpected report send receipt: %+v", sendRep)
	}
}
