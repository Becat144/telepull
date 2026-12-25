package downloader

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestGracefulPauseFinishesCurrentBatch(t *testing.T) {
	f := setup(t, 3)
	f.Limit = 1
	var batches int
	f.m.DownloadHook = func(c context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		batches++
		// 在途批次进行中触发安全暂停（immediate=false），不应取消当前 context
		f.SetPaused(true, false)
		if !f.PausingAfterCurrent() {
			t.Fatal("期望处于当前批次完成后暂停状态")
		}
		if c.Err() != nil {
			t.Fatal("安全暂停不应中断正在传输的批次")
		}
		var done []int64
		for _, it := range r.Items {
			must(t, os.WriteFile(it.Path, bytes.Repeat([]byte{byte(it.Task.MsgID)}, int(it.Task.FileSize)), 0600))
			done = append(done, it.Task.ID)
		}
		return engine.DownloadBatchResult{CompletedTaskIDs: done}, nil
	}
	must(t, f.RunOnce(ctx))
	if f.PausingAfterCurrent() {
		t.Fatal("批次结束后不应仍处于在途待暂停状态")
	}
	f.completed(1)
	// 后续批次因已处于全局暂停，不应再启动剩余等待任务
	if f.task(3).Status == "pending" {
		must(t, f.RunOnce(ctx))
		if f.task(3).Status != "pending" || batches != 1 {
			t.Fatalf("安全暂停后不应继续领取下一批: batches=%d task3=%+v", batches, f.task(3))
		}
	}
}

func TestLargeFileIsolatedBatching(t *testing.T) {
	f := setup(t, 3)
	f.LargeFileBytes = 2048
	// 直接入队一个超过阈值的大文件任务 4
	src, err := f.DB.Source(1)
	must(t, err)
	bigID, err := f.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{
		Task: store.Task{
			AccountID:      src.AccountID,
			SourceID:       src.ID,
			PeerKey:        src.PeerKey,
			MsgID:          99,
			TGFileUniqueID: "1:9999",
			FileName:       "big.mp4",
			FileSize:       4096,
			Priority:       100, // 排在最前
		},
	})
	must(t, err)

	var batchSizes []int
	f.m.DownloadHook = func(_ context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		batchSizes = append(batchSizes, len(r.Items))
		var ids []int64
		for _, it := range r.Items {
			must(t, os.WriteFile(it.Path, bytes.Repeat([]byte{7}, int(it.Task.FileSize)), 0600))
			ids = append(ids, it.Task.ID)
		}
		return engine.DownloadBatchResult{CompletedTaskIDs: ids}, nil
	}
	must(t, f.RunOnce(ctx))
	if len(batchSizes) != 1 || batchSizes[0] != 1 || f.task(bigID).Status != "completed" {
		t.Fatalf("大文件应独立单独成批: sizes=%v task=%+v", batchSizes, f.task(bigID))
	}
	must(t, f.RunOnce(ctx))
	if len(batchSizes) != 2 || batchSizes[1] != 3 {
		t.Fatalf("后续小文件应正常合并成批: sizes=%v", batchSizes)
	}
}

func TestStallWatchdogAutoReconnect(t *testing.T) {
	f := setup(t, 1)
	f.StallTimeout = 80 * time.Millisecond
	f.CheckInterval = 30 * time.Millisecond

	var attempts atomic.Int32
	f.m.DownloadHook = func(c context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		n := attempts.Add(1)
		if n == 1 {
			// 第一次模拟网络假死，等待看门狗主动取消
			<-c.Done()
			return engine.DownloadBatchResult{}, c.Err()
		}
		must(t, os.WriteFile(r.Items[0].Path, bytes.Repeat([]byte{byte(r.Items[0].Task.ID)}, int(r.Items[0].Task.FileSize)), 0600))
		return engine.DownloadBatchResult{CompletedTaskIDs: []int64{r.Items[0].Task.ID}}, nil
	}

	err := f.RunOnce(ctx)
	if err == nil {
		t.Fatal("首次假死批次应返回超时中断错误")
	}
	afterStall := f.task(1)
	if afterStall.Status != "pending" || afterStall.StallRetryCount != 1 || afterStall.RetryCount != 0 {
		t.Fatalf("卡死看门狗应自动重排且不消耗常规失败次数: %+v", afterStall)
	}

	must(t, f.RunOnce(ctx))
	done := f.completed(1)
	if done.StallRetryCount != 1 {
		t.Fatalf("重连成功后计数异常: %+v", done)
	}
}

func TestOverwriteRedownloadSafetyAndGenreNFO(t *testing.T) {
	f := setup(t, 1)
	// 给任务 1 写入路由分类与流派标签
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error {
		_, err := f.DB.Task(1)
		return err
	}))
	src, err := f.DB.Source(1)
	must(t, err)
	routedID, err := f.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{
		Task: store.Task{
			AccountID:        src.AccountID,
			SourceID:         src.ID,
			PeerKey:          src.PeerKey,
			MsgID:            88,
			TGFileUniqueID:   "5:8888",
			FileName:         "planet.mp4",
			Caption:          "地球脉动 #纪录片 #4K",
			FileSize:         1024,
			MsgDate:          1767225600,
			MatchedRuleName:  "4K纪录片",
			ResolvedCategory: "纪录片精选",
			NFOGenresJSON:    `["纪录片"]`,
			ExtraTagsJSON:    `["BBC"]`,
			Priority:         10,
		},
	})
	must(t, err)

	// 完成首次下载
	must(t, f.RunOnce(ctx))
	must(t, f.RunOnce(ctx))
	orig := f.task(routedID)
	if orig.Status != "completed" || !orig.NFOGenerated {
		t.Fatalf("首次下载状态异常: %+v", orig)
	}
	origBytes, err := os.ReadFile(orig.FinalPath)
	must(t, err)
	nfoPath := strings.TrimSuffix(orig.FinalPath, filepath.Ext(orig.FinalPath)) + ".nfo"
	nfoText, err := os.ReadFile(nfoPath)
	must(t, err)
	if !strings.Contains(string(nfoText), "<genre>纪录片</genre>") || !strings.Contains(string(nfoText), "<tag>BBC</tag>") {
		t.Fatalf("NFO 未写入路由流派与扩展标签: %s", string(nfoText))
	}

	// 发起 overwrite 模式重下：先模拟失败，验证原文件毫发无损
	f.MaxRetries = 0
	newID, err := f.RedownloadTaskWithStrategy(ctx, orig.ID, "overwrite")
	must(t, err)
	f.m.DownloadHook = func(context.Context, string, engine.DownloadBatchRequest, func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		return engine.DownloadBatchResult{}, errors.New("network broken")
	}
	_ = f.RunOnce(ctx)
	if f.task(newID).Status != "failed" {
		t.Fatalf("预期新任务失败: %+v", f.task(newID))
	}
	stillOrig, err := os.ReadFile(orig.FinalPath)
	must(t, err)
	if !bytes.Equal(origBytes, stillOrig) {
		t.Fatal("覆盖重下失败时不应破坏原有已归档文件")
	}

	// 再次重试并写入新字节内容，验证原路径被原子替换且目录无重复副本
	_, err = f.RedownloadTaskWithStrategy(ctx, newID, "overwrite")
	must(t, err)
	replacementPayload := bytes.Repeat([]byte{0xAB}, 1024)
	f.m.DownloadHook = func(_ context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		must(t, os.WriteFile(r.Items[0].Path, replacementPayload, 0600))
		return engine.DownloadBatchResult{CompletedTaskIDs: []int64{r.Items[0].Task.ID}}, nil
	}
	must(t, f.RunOnce(ctx))
	replaced := f.task(newID)
	if replaced.Status != "completed" || replaced.PublishState != "committed" {
		t.Fatalf("覆盖重下状态异常: %+v", replaced)
	}
	idx, err := f.DB.FindDownloaded(42, replaced.PeerKey, replaced.MsgID)
	must(t, err)
	if idx.FinalPath != replaced.FinalPath || idx.FileSHA256 != replaced.VerifiedSHA256 {
		t.Fatalf("去重索引未同步更新为新文件: idx=%+v task=%+v", idx, replaced)
	}
	if filepath.Clean(replaced.FinalPath) != filepath.Clean(orig.FinalPath) {
		t.Fatalf("覆盖重下应落盘到同一归档路径: orig=%s new=%s", orig.FinalPath, replaced.FinalPath)
	}
	gotBytes, err := os.ReadFile(replaced.FinalPath)
	must(t, err)
	if !bytes.Equal(gotBytes, replacementPayload) {
		t.Fatal("覆盖重下后文件内容未更新为新校验文件")
	}
	supersededOrig := f.task(orig.ID)
	if supersededOrig.SupersededByTaskID == nil || *supersededOrig.SupersededByTaskID != replaced.ID {
		t.Fatalf("旧任务未标记 superseded_by_task_id=%d: %+v", replaced.ID, supersededOrig)
	}
	activeCompleted, err := f.DB.CompletedTasksBySource(replaced.SourceID)
	must(t, err)
	for _, item := range activeCompleted {
		if item.ID == orig.ID {
			t.Fatalf("CompletedTasksBySource 不应再返回已被替换的旧任务 #%d", orig.ID)
		}
	}
}
