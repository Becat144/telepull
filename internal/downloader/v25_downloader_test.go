package downloader

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/bwlimit"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// TestV25Downloader_SchedulePauseAndEffectiveConcurrency 验证 #01 分时段门禁与 #43 有效并发计算。
func TestV25Downloader_SchedulePauseAndEffectiveConcurrency(t *testing.T) {
	f := setup(t, 3)
	f.Limit = 4
	now := time.Now()
	allPaused := make([]store.ScheduleSlot, 0, 7)
	allLimited := make([]store.ScheduleSlot, 0, 7)
	for wd := 0; wd < 7; wd++ {
		allPaused = append(allPaused, store.ScheduleSlot{Weekday: wd, StartMin: 0, EndMin: 1440, Mode: "paused"})
		allLimited = append(allLimited, store.ScheduleSlot{Weekday: wd, StartMin: 0, EndMin: 1440, Mode: "limited", Limit: 2})
	}

	// 1. 分时段暂停期间仅拦截领取，不得污染手动暂停标记。
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		_, e := tx.SaveSchedule(store.ScheduleConfig{Enabled: true, Timezone: "UTC", Slots: allPaused})
		return e
	}))
	must(t, f.RunOnce(ctx))
	sched, e := f.DB.EffectiveSchedule(now, f.Paused())
	must(t, e)
	if sched.Mode != "paused" || sched.PauseReason != "schedule" || f.Paused() {
		t.Fatalf("expected schedule pause without manual pause flag: sched=%+v manual=%v", sched, f.Paused())
	}
	if a := f.task(1); a.Status != "pending" {
		t.Fatalf("expected task 1 still pending under schedule pause, got %+v", a)
	}

	// 2. ClaimPaused 门禁独立阻止领取，也不得改变手动暂停标记。
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		if _, e := tx.SaveSchedule(store.ScheduleConfig{Enabled: false, Timezone: "UTC"}); e != nil {
			return e
		}
		return tx.SetClaimPaused(true)
	}))
	must(t, f.RunOnce(ctx))
	if gate, e := f.DB.ClaimPaused(); e != nil || !gate || f.Paused() || f.task(1).Status != "pending" {
		t.Fatalf("unexpected ClaimPaused gate behavior: gate=%v err=%v manual=%v task=%+v", gate, e, f.Paused(), f.task(1))
	}
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error { return tx.SetClaimPaused(false) }))

	// 3. 生效并发取 min(d.Limit, sched.EffectiveLimit, adaptive.CurrentLimit)。
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		_, e := tx.SaveSchedule(store.ScheduleConfig{Enabled: true, Timezone: "UTC", Slots: allLimited})
		return e
	}))
	sched, e = f.DB.EffectiveSchedule(now, f.Paused())
	must(t, e)
	if got := f.effectiveLimit(sched); got != 2 {
		t.Fatalf("expected schedule limit=2, got %d", got)
	}
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		_, e := tx.SaveAdaptive(true, 1, 4)
		return e
	}))
	if got := f.effectiveLimit(sched); got != 1 {
		t.Fatalf("expected adaptive min limit=1 to win, got %d", got)
	}
}

// TestV25Downloader_BandwidthForwarderAndWatchdogExclusion 验证 #02 回环限速转发器、看门狗豁免与连接回收。
func TestV25Downloader_BandwidthForwarderAndWatchdogExclusion(t *testing.T) {
	f := setup(t, 1)
	f.Bandwidth = bwlimit.NewCoordinator(nil)
	f.CheckInterval = 25 * time.Millisecond
	f.StallTimeout = 60 * time.Millisecond

	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: store.AccountBpsKey, Value: "16384"})
	}))

	var sawProxy string
	var sawBandwidthWait bool
	f.m.DownloadHook = func(c context.Context, _ string, r engine.DownloadBatchRequest, p func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		sawProxy = r.DownloadProxy
		sawBandwidthWait = r.BandwidthWait != nil
		// 模拟主动限速等待超过 StallTimeout，验证 throttleWait 被看门狗扣除而不会误判停滞中断。
		if r.BandwidthWait != nil {
			if err := r.BandwidthWait(c, 2048); err != nil {
				return engine.DownloadBatchResult{}, err
			}
		}
		item := r.Items[0]
		p(engine.TaskProgress{TaskID: item.Task.ID, Bytes: item.Task.FileSize / 2})
		p(engine.TaskProgress{TaskID: item.Task.ID, Bytes: item.Task.FileSize})
		if err := os.WriteFile(item.Path, bytes.Repeat([]byte{byte(item.Task.ID)}, int(item.Task.FileSize)), 0600); err != nil {
			return engine.DownloadBatchResult{}, err
		}
		return engine.DownloadBatchResult{CompletedTaskIDs: []int64{item.Task.ID}}, nil
	}

	must(t, f.RunOnce(ctx))
	if sawProxy == "" || !sawBandwidthWait {
		t.Fatalf("expected loopback DownloadProxy and BandwidthWait attached, got proxy=%q wait=%v", sawProxy, sawBandwidthWait)
	}
	if conns := ActiveForwarderConns(); conns != 0 {
		t.Fatalf("expected 0 active forwarder connections after RunOnce, got %d", conns)
	}
	a := f.completed(1)
	if a.Status != "completed" {
		t.Fatalf("expected task 1 completed, got %+v", a)
	}
}

// TestV25Downloader_QueueOrderingAndStarvationGuard 验证 #03 手动重排与 #04 小文件优先及防饿死救援。
func TestV25Downloader_QueueOrderingAndStarvationGuard(t *testing.T) {
	f := setup(t, 0)
	f.Limit = 1

	// 创建 10 个任务：任务 1 最老但体积最大（50 KiB），其余 2..10 为小文件（1..9 KiB），容量窗口 4*4=16 内验证排序；
	// 再额外补足到 20 个小文件使任务 1 落在 capacity*4 截断窗口之外，验证 batchSeq=10 防饿死救援！
	var oldestID int64
	var lastSmallID int64
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		oldestID, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 1001,
			FileName: "oldest_big.mp4", Caption: "最老的大文件", FileSize: 50 << 10, MsgDate: 1767225600,
		}})
		if err != nil {
			return err
		}
		for i := int64(1); i <= 20; i++ {
			lastSmallID, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
				SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 1001 + i,
				FileName: "small.mp4", Caption: "小文件", FileSize: i * 1024, MsgDate: 1767225600 + i,
			}})
			if err != nil {
				return err
			}
		}
		_, err = tx.SaveQueueOrder("small_first", true)
		return err
	}))

	// 非 10 倍数批次（batchSeq=1）：small_first 选最小文件（MsgID=1002, FileSize=1024）。
	f.batchSeq = 1
	items1, _, err := f.selectItems(ctx, drive.Config{}, 1)
	must(t, err)
	if len(items1) == 0 || items1[0].Task.MsgID != 1002 {
		t.Fatalf("expected smallest task (MsgID=1002) first under small_first, got %+v", items1)
	}

	// 第 10 轮（batchSeq=10）且 starvation_guard=true：最老任务 oldestID 即使排在截断窗口外也必须被救援到首位！
	f.batchSeq = 10
	itemsRescue, _, err := f.selectItems(ctx, drive.Config{}, 1)
	must(t, err)
	if len(itemsRescue) == 0 || itemsRescue[0].Task.ID != oldestID {
		t.Fatalf("expected starvation guard at batchSeq=10 to rescue oldest task %d, got %+v", oldestID, itemsRescue)
	}

	// 切换为 manual 模式并将 lastSmallID 移动到最前：应优先选中 lastSmallID。
	var rev int64
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		cfg, e := tx.SaveQueueOrder("manual", false)
		if e != nil {
			return e
		}
		rev = cfg.Revision
		_, _, e = tx.ReorderTask(lastSmallID, 0, oldestID, rev)
		return e
	}))
	f.batchSeq = 2
	itemsManual, _, err := f.selectItems(ctx, drive.Config{}, 1)
	must(t, err)
	if len(itemsManual) == 0 || itemsManual[0].Task.ID != lastSmallID {
		t.Fatalf("expected manually reordered task %d at head, got %+v", lastSmallID, itemsManual)
	}
}

// TestV25Downloader_DailyQuotaReservationAndOversizedSkip 验证 #08 超大单文件跳过不阻塞队头、额度结算与耗尽停领。
func TestV25Downloader_DailyQuotaReservationAndOversizedSkip(t *testing.T) {
	f := setup(t, 0)
	f.Limit = 1

	var oversizedID, okTaskID, thirdTaskID int64
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.SaveQuota(store.QuotaConfig{Enabled: true, MaxFilesPerDay: 1, MaxBytesPerDay: 2048}); err != nil {
			return err
		}
		var err error
		oversizedID, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 1,
			FileName: "huge.mp4", Caption: "超预算大文件", FileSize: 8192, MsgDate: 1767225600,
		}})
		if err != nil {
			return err
		}
		okTaskID, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 2,
			FileName: "fit.mp4", Caption: "合规文件", FileSize: 1024, MsgDate: 1767225601,
		}})
		if err != nil {
			return err
		}
		thirdTaskID, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 3,
			FileName: "extra.mp4", Caption: "超日限文件", FileSize: 512, MsgDate: 1767225602,
		}})
		return err
	}))

	f.m.DownloadHook = func(_ context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		var done []int64
		for _, it := range r.Items {
			if err := os.WriteFile(it.Path, bytes.Repeat([]byte{byte(it.Task.ID)}, int(it.Task.FileSize)), 0600); err != nil {
				return engine.DownloadBatchResult{}, err
			}
			done = append(done, it.Task.ID)
		}
		return engine.DownloadBatchResult{CompletedTaskIDs: done}, nil
	}

	// 首轮：跳过 oversizedID（不阻塞队头），下载并完成 okTaskID，结算 1 个文件 / 1024 B。
	must(t, f.RunOnce(ctx))
	if f.task(oversizedID).Status != "pending" {
		t.Fatalf("expected oversized task %d skipped and left pending, got %+v", oversizedID, f.task(oversizedID))
	}
	if f.task(okTaskID).Status != "completed" {
		t.Fatalf("expected fitting task %d completed, got %+v", okTaskID, f.task(okTaskID))
	}
	usage, err := f.DB.QuotaUsage(time.Now(), 42)
	must(t, err)
	if usage.SettledFiles != 1 || usage.SettledBytes != 1024 || usage.OversizedSkipped < 1 {
		t.Fatalf("unexpected quota usage after first run: %+v", usage)
	}

	// 次轮：当日 MaxFilesPerDay=1 已用尽，thirdTaskID 不得被领取。
	must(t, f.RunOnce(ctx))
	if f.task(thirdTaskID).Status != "pending" {
		t.Fatalf("expected third task %d blocked by exhausted daily quota, got %+v", thirdTaskID, f.task(thirdTaskID))
	}
}

// TestV25Downloader_DedupHardlinkCodecReviewAndCompletionActions 验证 #21 同卷硬链接去重、#25 下载后编码复核暂停/放行与 #10 完成后动作。
func TestV25Downloader_DedupHardlinkCodecReviewAndCompletionActions(t *testing.T) {
	f := setup(t, 0)
	f.Limit = 1

	// 启用同卷硬链接去重策略 (#21)
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: "dedup_policy_v1", Value: `{"mode":"hardlink"}`})
	}))

	identicalPayload := bytes.Repeat([]byte{0x5A}, 2048)
	var dup1, dup2 int64
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		dup1, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 10,
			FileName: "dup_a.mp4", Caption: "同源视频A", FileSize: int64(len(identicalPayload)), MsgDate: 1767225610,
		}})
		if err != nil {
			return err
		}
		dup2, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 11,
			FileName: "dup_b.mp4", Caption: "同源视频B", FileSize: int64(len(identicalPayload)), MsgDate: 1767225611,
		}})
		return err
	}))

	f.m.DownloadHook = func(_ context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		var done []int64
		for _, it := range r.Items {
			if err := os.WriteFile(it.Path, identicalPayload, 0600); err != nil {
				return engine.DownloadBatchResult{}, err
			}
			done = append(done, it.Task.ID)
		}
		return engine.DownloadBatchResult{CompletedTaskIDs: done}, nil
	}

	must(t, f.RunOnce(ctx))
	must(t, f.RunOnce(ctx))
	t1, t2 := f.task(dup1), f.task(dup2)
	if t1.Status != "completed" || t2.Status != "completed" || t1.FinalPath == t2.FinalPath {
		t.Fatalf("expected both duplicate-content tasks completed at distinct paths: t1=%+v t2=%+v", t1, t2)
	}
	b1, e1 := os.ReadFile(t1.FinalPath)
	b2, e2 := os.ReadFile(t2.FinalPath)
	if e1 != nil || e2 != nil || !bytes.Equal(b1, identicalPayload) || !bytes.Equal(b2, identicalPayload) {
		t.Fatalf("published content mismatch: e1=%v e2=%v", e1, e2)
	}
	if fi1, err1 := os.Stat(t1.FinalPath); err1 == nil {
		if fi2, err2 := os.Stat(t2.FinalPath); err2 == nil {
			// 在支持硬链接的本地文件系统上验证物理同一文件（os.SameFile）。
			probeLink := filepath.Join(f.dir, ".hl_probe_check")
			if os.Link(t1.FinalPath, probeLink) == nil {
				_ = os.Remove(probeLink)
				if !os.SameFile(fi1, fi2) {
					t.Fatalf("expected hardlink dedup to share physical inode between %s and %s", t1.FinalPath, t2.FinalPath)
				}
			}
		}
	}

	// #25 下载后编码复核 + #10 完成后动作联动：
	// 配置来源要求 allowed_codecs=["av1"] 且 unknown_codec="probe_after_download"，伪视频文件探测不匹配应进入 paused / codec_review。
	var reviewTaskID int64
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		src, err := tx.Source(1)
		if err != nil {
			return err
		}
		src.FilterRulesJSON = `{"allowed_codecs":["av1"],"unknown_codec":"probe_after_download"}`
		if err := tx.SaveSource(&src); err != nil {
			return err
		}
		reviewTaskID, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: 1, PeerKey: "channel:1", AccountID: 42, MsgID: 12,
			FileName: "mystery_codec.mp4", Caption: "待复核编码视频", FileSize: int64(len(identicalPayload)), MsgDate: 1767225612,
		}})
		if err != nil {
			return err
		}
		_, err = tx.CreateCompletionAction(42, "selected", []int64{reviewTaskID}, "all_succeeded", []string{"pause_claiming"})
		return err
	}))
	f.OnCompletionActions = func(c context.Context, _ store.CompletionAction, action string) error {
		if action == "pause_claiming" {
			return f.DB.Write(c, func(tx *store.Tx) error { return tx.SetClaimPaused(true) })
		}
		return nil
	}

	err := f.RunOnce(ctx)
	if err != nil && !errors.Is(err, errCodecReview) {
		t.Fatalf("unexpected RunOnce error on codec review: %v", err)
	}
	pausedTask := f.task(reviewTaskID)
	if pausedTask.Status != "paused" || pausedTask.PauseReason != "codec_review" || pausedTask.DownloadVerifiedAt == nil {
		t.Fatalf("expected task paused with codec_review and verified digest, got %+v", pausedTask)
	}

	// 人工确认发布：SetCodecDecisionPublish + ResumeTask -> 直接完成归档并触发完成后动作 pause_claiming！
	must(t, f.SetCodecDecisionPublish(ctx, reviewTaskID))
	must(t, f.ResumeTask(ctx, reviewTaskID, "codec_review"))
	f.ProcessCompletionActions(ctx)

	doneTask := f.task(reviewTaskID)
	if doneTask.Status != "completed" || doneTask.FinalPath == "" {
		t.Fatalf("expected codec_review task published to completed after decision, got %+v", doneTask)
	}
	if gate, err := f.DB.ClaimPaused(); err != nil || !gate {
		t.Fatalf("expected completion action pause_claiming to set ClaimPaused=true, got gate=%v err=%v", gate, err)
	}
}
