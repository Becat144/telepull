package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/bwlimit"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (d *Downloader) Start(ctx context.Context) error {
	if e := d.RecoverOnStartup(ctx); e != nil {
		return e
	}
	if e := d.DB.ReconcileQuota(ctx); e != nil && d.OnError != nil {
		d.OnError(e)
	}
	if e := d.DB.ReconcileTransferEvents(ctx); e != nil && d.OnError != nil {
		d.OnError(e)
	}
	d.processCompletionActions(ctx)
	nextCheck := time.Time{}
	for ctx.Err() == nil {
		if !time.Now().Before(nextCheck) {
			if e := d.ResumeAvailable(ctx); e != nil && d.OnError != nil {
				d.OnError(e)
			}
			nextCheck = time.Now().Add(d.CheckInterval)
		}
		e := d.RunOnce(ctx)
		if e != nil && d.OnError != nil {
			d.OnError(e)
		}
		delay := time.Second
		var flood *engine.FloodWaitError
		if errors.As(e, &flood) {
			delay = flood.Wait
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return ctx.Err()
}

func (d *Downloader) monitor(ctx context.Context, r engine.DownloadBatchRequest, cancel context.CancelFunc, reason *atomic.Int32, lastProgress, throttleWait *atomic.Int64, done chan struct{}) {
	defer close(done)
	paths := map[string]bool{r.Dir: true}
	for _, v := range r.Items {
		if r.Stream != nil {
			clear(paths)
			break
		}
		a, e := d.DB.Source(v.Task.SourceID)
		if e != nil {
			cancel()
			return
		}
		paths[v.Task.EffectiveTargetDir(a)] = true
	}
	interval := d.CheckInterval
	if d.StallTimeout > 0 && d.StallTimeout/2 > 0 && d.StallTimeout/2 < interval {
		interval = max(20*time.Millisecond, d.StallTimeout/2)
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			idle := time.Since(time.Unix(0, lastProgress.Load()))
			if throttleWait != nil {
				// 主动限速等待不计入停滞判定，避免低速大文件误触发看门狗。
				idle -= time.Duration(throttleWait.Swap(0))
			}
			if d.StallTimeout > 0 && lastProgress != nil && idle >= d.StallTimeout {
				reason.Store(3)
				cancel()
				return
			}
			for p := range paths {
				v, e := d.volume(p)
				if e != nil || !d.enough(v, 0) {
					if e != nil {
						reason.Store(2)
					} else {
						reason.Store(1)
					}
					cancel()
					return
				}
			}
		}
	}
}

func (d *Downloader) RunOnce(ctx context.Context) error {
	d.run.Lock()
	defer d.run.Unlock()
	if d.paused.Load() || (d.ProxyReady != nil && !d.ProxyReady()) {
		return nil
	}
	// 分时段与完成后动作只拦领取，不写手动暂停标记，在途批次自然完成。
	sched, e := d.DB.EffectiveSchedule(time.Now(), d.paused.Load())
	if e != nil {
		return e
	}
	gatePaused, e := d.DB.ClaimPaused()
	if e != nil {
		return e
	}
	if sched.Mode == "paused" || gatePaused {
		// 停止领取期间仍定期对账终态并检查完成后动作。
		if time.Since(d.lastExtMaintain) >= d.CheckInterval {
			d.lastExtMaintain = time.Now()
			d.processCompletionActions(ctx)
		}
		return nil
	}
	cfg, e := d.driveConfig()
	if e != nil {
		return e
	}
	r, dest, e := d.claimFor(ctx, cfg)
	if e != nil {
		return e
	}
	if len(r.Items) == 0 {
		// 空轮也定期对账终态事件与额度，覆盖恢复等旁路完成路径。
		if time.Since(d.lastExtMaintain) >= d.CheckInterval {
			d.lastExtMaintain = time.Now()
			d.reconcileExtState(ctx)
			d.processCompletionActions(ctx)
		}
		return nil
	}
	d.refreshBandwidth(sched)
	id := r.Items[0].Task.Fence().BatchID
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	d.mu.Lock()
	if d.paused.Load() && !d.gracefulPause.Load() {
		d.mu.Unlock()
		return d.interruptClaim(context.WithoutCancel(ctx), r, context.Canceled)
	}
	d.active = id
	d.abort = cancel
	d.mu.Unlock()
	fences := make(map[int64]store.Fence)
	prevBytes := make(map[int64]int64)
	var progressMu sync.Mutex
	var lastProgress, throttleWait atomic.Int64
	lastProgress.Store(time.Now().UnixNano())
	for _, v := range r.Items {
		fences[v.Task.ID] = v.Task.Fence()
	}
	done := make(chan struct{})
	var reason atomic.Int32
	start := time.Now()
	transferKind := "download"
	if dest != "" {
		transferKind = "upload"
	}
	recordProgress := func(task store.Task, seq, delta int64) {
		err := d.DB.Write(context.WithoutCancel(ctx), func(tx *store.Tx) error {
			return tx.RecordTransferProgress(task, transferKind, seq, delta)
		})
		if err != nil && d.OnError != nil {
			d.OnError(err)
		}
	}
	progress := func(p engine.TaskProgress) {
		f, ok := fences[p.TaskID]
		if !ok || p.Bytes < 0 {
			return
		}
		progressMu.Lock()
		delta := p.Bytes - prevBytes[p.TaskID]
		var recordTask store.Task
		if delta > 0 {
			prevBytes[p.TaskID] = p.Bytes
			lastProgress.Store(time.Now().UnixNano())
			for _, v := range r.Items {
				if v.Task.ID == p.TaskID {
					recordTask = v.Task
					break
				}
			}
		}
		progressMu.Unlock()
		if delta > 0 && recordTask.ID != 0 {
			recordProgress(recordTask, p.Bytes, delta)
		}
		err := d.DB.Write(c, func(tx *store.Tx) error { return tx.Progress(f, p.Bytes) })
		if err != nil && !errors.Is(err, store.ErrStale) && c.Err() == nil && d.OnError != nil {
			d.OnError(err)
		}
	}
	var res engine.DownloadBatchResult
	var runErr error
	var upload *drive.Upload
	first := r.Items[0].Task
	cloud := dest != ""
	if cloud {
		upload, runErr = d.beginDrive(c, dest, first)
		if runErr == nil {
			defer upload.Close()
			r.Limit, r.Threads = 1, 1
			r.Cache, r.DiskReserve = cfg.Cache, d.Reserve
			r.Stream = func(ctx context.Context, b []byte) error {
				lastProgress.Store(time.Now().UnixNano())
				err := upload.Write(ctx, b)
				lastProgress.Store(time.Now().UnixNano())
				return err
			}
		}
	}
	lastProgress.Store(time.Now().UnixNano())
	// 本地下载在有效限速大于 0 时挂接回环 SOCKS5 转发器，串联现有上游代理。
	var fwd *bwlimit.Forwarder
	var releaseUpstream func()
	accountKey := strconv.FormatInt(first.AccountID, 10)
	limited := d.coordinator().GlobalBucket.Rate() > 0 || d.coordinator().AccountBucket(accountKey).Rate() > 0
	if !cloud && runErr == nil && limited {
		upstream, release, e := d.upstreamProxy(c)
		if e != nil {
			runErr = e
		} else {
			releaseUpstream = release
			fwd, runErr = bwlimit.StartForwarder(d.coordinator(), accountKey, upstream, func(wait time.Duration) {
				throttleWait.Add(int64(wait))
			})
			if runErr == nil {
				activeForwarders.Store(fwd, struct{}{})
				r.DownloadProxy = fwd.ProxyURL()
				r.BandwidthWait = func(wctx context.Context, n int) error {
					waited, err := d.coordinator().Wait(wctx, accountKey, n)
					throttleWait.Add(int64(waited))
					return err
				}
			}
		}
	}
	defer func() {
		if fwd != nil {
			_ = fwd.Close()
			activeForwarders.Delete(fwd)
		}
		if releaseUpstream != nil {
			releaseUpstream()
		}
	}()
	go d.monitor(c, r, cancel, &reason, &lastProgress, &throttleWait, done)
	if runErr == nil {
		if cloud && upload.SHA != "" {
			res.CompletedTaskIDs = []int64{first.ID}
		} else {
			res, runErr = d.Sessions.DownloadBatch(c, r, progress)
		}
	}
	elapsed := time.Since(start).Seconds()
	d.mu.Lock()
	aborted := c.Err() != nil
	d.active = 0
	d.abort = nil
	d.mu.Unlock()
	cancel()
	<-done
	// 取消的是引擎批次，已确认完成的兄弟任务仍需独立完成归档。
	ctx = context.WithoutCancel(ctx)
	var bytes int64
	var result error
	for _, v := range r.Items {
		a, e := d.DB.Task(v.Task.ID)
		if e != nil {
			result = errors.Join(result, e)
			continue
		}
		if a.Fence() != v.Task.Fence() || a.Status != "downloading" {
			result = errors.Join(result, d.cleanup(v.Task))
			continue
		}
		itemErr := res.TaskErrors[a.ID]
		if itemErr == nil && slices.Contains(res.CompletedTaskIDs, a.ID) {
			if cloud {
				e = d.commitDrive(ctx, a, upload)
			} else {
				e = d.verify(ctx, a, v.Path)
			}
			if e == nil {
				bytes += a.FileSize
				continue
			}
			var stop interrupted
			if errors.As(e, &stop) {
				return e
			}
			cur, readErr := d.DB.Task(a.ID)
			if readErr != nil || cur.Status != "downloading" || cur.Fence() != a.Fence() {
				result = errors.Join(result, e, readErr)
				continue
			}
			itemErr = e
		}
		cause := errors.Join(runErr, itemErr)
		if reason.Load() == 3 {
			cause = errStalled
		} else if reason.Load() == 2 {
			cause = errUnavailable
		} else if reason.Load() == 1 || errors.Is(cause, syscall.ENOSPC) {
			cause = syscall.ENOSPC
		}
		if cause == nil {
			cause = errors.New("引擎未确认任务完成")
		}
		result = errors.Join(result, cause, d.unfinished(ctx, a, cause, aborted))
	}
	if bytes > 0 && elapsed > 0 {
		d.rate = 0.8*d.rate + 0.2*float64(bytes)/elapsed
	}
	// 智能并发按批次窗口观测：健康加档、停滞/限流减半并冷却。
	adaptive, aErr := d.DB.Adaptive()
	if aErr == nil && adaptive.Enabled && !cloud {
		backlog := false
		if counts, cErr := d.DB.TaskCounts(); cErr == nil {
			backlog = counts["pending"] > 0
		}
		saturated := false
		if rate := d.coordinator().GlobalBucket.Rate(); rate > 0 && d.rate >= float64(rate)*0.95 {
			saturated = true
		}
		var flood *engine.FloodWaitError
		stalled := reason.Load() == 3
		isFlood := errors.As(runErr, &flood)
		bps := d.rate
		_ = d.DB.Write(ctx, func(tx *store.Tx) error {
			return tx.ObserveAdaptive(time.Now(), bps, stalled, isFlood, backlog, saturated)
		})
	}
	b, e := d.DB.Batch(id)
	if e != nil {
		return errors.Join(result, e)
	}
	b.Status = "completed"
	if aborted || runErr != nil || result != nil {
		b.Status = "interrupted"
		b.InterruptedReason = "engine"
		if reason.Load() == 3 {
			b.InterruptedReason = "stalled"
		} else if reason.Load() == 2 {
			b.InterruptedReason = "storage_unavailable"
		} else if reason.Load() == 1 {
			b.InterruptedReason = "disk_low"
		} else if errors.Is(runErr, proxy.ErrProxyUnavailable) || errors.Is(result, proxy.ErrProxyUnavailable) {
			b.InterruptedReason = "proxy_unavailable"
		}
	}
	e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveBatch(&b) })
	if e == nil {
		e = d.cleanBatch(b)
	}
	d.processCompletionActions(ctx)
	return errors.Join(result, runErr, e)
}

// refreshBandwidth 在每次领取前同步全局桶与账号桶速率，缩容立即生效。
func (d *Downloader) refreshBandwidth(sched store.EffectiveSchedule) {
	if global, err := d.DB.GlobalMaxBPS(); err == nil {
		d.coordinator().GlobalBucket.SetRate(global)
	}
	account, err := d.DB.AccountMaxBPS()
	if err != nil {
		return
	}
	schedBPS := int64(0)
	if sched.Mode == "limited" {
		schedBPS = sched.EffectiveBPS
	}
	effective := store.MinNonZero(account, schedBPS)
	d.coordinator().AccountBucket(strconv.FormatInt(d.Sessions.UserID(), 10)).SetRate(effective)
}

// reconcileExtState 幂等补记终态事件并对账额度预留，重启与旁路完成均安全。
func (d *Downloader) reconcileExtState(ctx context.Context) {
	if e := d.DB.ReconcileQuota(ctx); e != nil && d.OnError != nil {
		d.OnError(e)
	}
	if e := d.DB.ReconcileTransferEvents(ctx); e != nil && d.OnError != nil {
		d.OnError(e)
	}
}

// ProcessCompletionActions 扫描快照满足触发条件的完成后动作，逐动作执行并留回执。
func (d *Downloader) ProcessCompletionActions(ctx context.Context) {
	d.extMu.Lock()
	defer d.extMu.Unlock()
	d.reconcileExtState(ctx)
	if d.OnCompletionActions == nil {
		return
	}
	rules, err := d.DB.OpenCompletionActions()
	if err != nil || len(rules) == 0 {
		return
	}
	for _, rule := range rules {
		if rule.AccountID != d.Sessions.UserID() {
			continue
		}
		var claimed store.CompletionAction
		var ready bool
		err := d.DB.Write(ctx, func(tx *store.Tx) error {
			var e error
			claimed, ready, e = tx.ClaimCompletionAction(rule.ID)
			return e
		})
		if err != nil || !ready {
			continue
		}
		receipts := map[string]any{}
		if claimed.ReceiptsJSON != "" && claimed.ReceiptsJSON != "{}" {
			_ = json.Unmarshal([]byte(claimed.ReceiptsJSON), &receipts)
		}
		var actions []string
		_ = json.Unmarshal([]byte(claimed.ActionsJSON), &actions)
		done := true
		for _, action := range actions {
			if prev, ok := receipts[action].(map[string]any); ok && prev["status"] == "ok" {
				continue
			}
			if err := d.OnCompletionActions(ctx, claimed, action); err != nil {
				receipts[action] = map[string]any{"status": "failed", "error": err.Error(), "at": time.Now().Unix()}
				done = false
			} else {
				receipts[action] = map[string]any{"status": "ok", "at": time.Now().Unix()}
			}
		}
		if err := d.DB.Write(ctx, func(tx *store.Tx) error {
			return tx.FinishCompletionAction(claimed.ID, receipts, done)
		}); err != nil && d.OnError != nil {
			d.OnError(err)
		}
	}
}

func (d *Downloader) processCompletionActions(ctx context.Context) {
	d.ProcessCompletionActions(ctx)
}

func (d *Downloader) unfinished(ctx context.Context, a store.Task, cause error, aborted bool) error {
	var failedFinal bool
	var failReason string
	e := d.DB.Write(ctx, func(tx *store.Tx) error {
		current, e := tx.Task(a.ID)
		if e != nil {
			return e
		}
		if current.Fence() != a.Fence() || current.Status != "downloading" {
			return store.ErrStale
		}
		f := a.Fence()
		var flood *engine.FloodWaitError
		switch {
		case current.PauseReason == "user":
			return tx.Pause(f, "user")
		case errors.Is(cause, errDriveMissing):
			failedFinal = true
			failReason = errDriveMissing.Error()
			return tx.Fail(f, "cloud_account_missing", failReason)
		case errors.Is(cause, errUnavailable):
			return tx.Pause(f, "storage_unavailable")
		case errors.Is(cause, proxy.ErrProxyUnavailable):
			return tx.RequeueInterrupted(f)
		case errors.Is(cause, engine.ErrOffline):
			return tx.Pause(f, "auth_expired")
		case errors.Is(cause, syscall.ENOSPC):
			return tx.Pause(f, "disk_low")
		case errors.Is(cause, errStalled):
			maxStall := int64(d.MaxStallRetries)
			if maxStall <= 0 {
				maxStall = 2
			}
			requeued, err := tx.StallRequeue(f, maxStall)
			if err != nil {
				return err
			}
			if requeued {
				_ = tx.Audit(store.AuditLog{Level: "warn", Category: "stall_watchdog", TaskID: &a.ID, Message: "下载传输长时间无响应，已自动重连"})
				return nil
			}
			if a.RetryCount >= int64(d.MaxRetries) {
				failedFinal = true
				failReason = cause.Error()
				return tx.Fail(f, "stalled", cause.Error())
			}
			return tx.Requeue(f)
		case aborted || errors.As(cause, &flood):
			return tx.RequeueInterrupted(f)
		case a.RetryCount >= int64(d.MaxRetries):
			failedFinal = true
			failReason = cause.Error()
			return tx.Fail(f, "download", cause.Error())
		}
		return tx.Requeue(f)
	})
	if e != nil && !errors.Is(e, store.ErrStale) {
		return e
	}
	if failedFinal && d.OnTaskFailed != nil {
		if latest, err := d.DB.Task(a.ID); err == nil {
			d.recordTerminal(latest, "failed")
			d.OnTaskFailed(latest, failReason)
		}
	}
	if errors.Is(cause, errUnavailable) {
		return nil
	}
	return d.cleanup(a)
}

var errUnavailable = errors.New("运行期间无法访问存储卷")
var errStalled = errors.New("下载传输超时无响应")

// ResumeAvailable 只处理系统空间及挂载暂停，用户与认证暂停必须由对应入口解除。
func (d *Downloader) ResumeAvailable(ctx context.Context) error {
	paused, e := d.DB.Tasks("paused", -1)
	if e != nil {
		return e
	}
	cfg, e := d.driveConfig()
	if e != nil {
		return e
	}
	for _, a := range paused {
		if a.PauseReason != "disk_low" && a.PauseReason != "storage_unavailable" {
			continue
		}
		dest, err := d.destination(cfg, a)
		if err != nil {
			return err
		}
		if a.DownloadVerifiedAt == nil && dest != "" {
			if cfg.Cache.Mode == "disk" && a.PauseReason == "disk_low" {
				v, err := d.volume(d.tmp)
				if err != nil || v.Free < d.Reserve || v.Free-d.Reserve < uint64(min(cfg.Cache.Bytes(), a.FileSize)) {
					continue
				}
			}
			e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.ResumeTask(a.Fence(), a.PauseReason) })
			if e != nil && !errors.Is(e, store.ErrStale) {
				return e
			}
			continue
		}
		s, e := d.DB.Source(a.SourceID)
		if e != nil {
			return e
		}
		v, e := d.taskTarget(ctx, a, s)
		if e != nil {
			continue
		}
		if a.PauseReason == "disk_low" {
			if a.IntendedFinalPath != "" {
				v, e = d.volume(filepath.Dir(a.IntendedFinalPath))
				if e != nil {
					continue
				}
			}
			if !d.enough(v, uint64(a.FileSize)) {
				continue
			}
			if a.DownloadVerifiedAt == nil {
				src, e := d.volume(d.tmp)
				if e != nil || !d.enough(src, uint64(a.FileSize)) {
					continue
				}
			}
		}
		if e = d.ResumeTask(ctx, a.ID, a.PauseReason); e != nil && !errors.Is(e, store.ErrStale) {
			return e
		}
	}
	return nil
}

func (d *Downloader) interrupt(a store.Task) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.abort != nil && a.Fence().BatchID == d.active {
		d.abort()
	}
}

func (d *Downloader) PauseTask(ctx context.Context, id int64, immediate bool) error {
	a, e := d.DB.Task(id)
	if e != nil {
		return e
	}
	if a.Status == "downloading" && !immediate {
		return d.DB.Write(ctx, func(tx *store.Tx) error { return tx.SoftPause(a.Fence()) })
	}
	if a.Status == "moving" {
		return store.ErrStale
	}
	e = d.DB.Write(ctx, func(tx *store.Tx) error {
		cur, e := tx.Task(id)
		if e != nil {
			return e
		}
		if cur.Status != a.Status || cur.Fence() != a.Fence() {
			return store.ErrStale
		}
		return tx.Pause(a.Fence(), "user")
	})
	if e == nil && a.Status == "downloading" {
		d.interrupt(a)
	}
	return e
}

func (d *Downloader) CancelTask(ctx context.Context, id int64) error {
	a, e := d.DB.Task(id)
	if e != nil {
		return e
	}
	if e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.Cancel(a.Fence()); e != nil {
			return e
		}
		return tx.ReleaseQuota(id)
	}); e != nil {
		return e
	}
	if a.Status == "downloading" {
		d.interrupt(a)
		d.processCompletionActions(ctx)
		return nil
	}
	if a.BatchID != nil {
		e = d.cleanup(a)
	}
	d.processCompletionActions(ctx)
	return e
}

// recordTerminal 幂等补记任务终态事件与额度结算/释放。
func (d *Downloader) recordTerminal(a store.Task, event string) {
	kind := "download"
	if drive.IsRemote(a.FinalPath) || drive.IsRemote(a.IntendedFinalPath) {
		kind = "upload"
	}
	_ = d.DB.Write(context.Background(), func(tx *store.Tx) error {
		if err := tx.RecordTransferTerminal(a, kind, event); err != nil {
			return err
		}
		if event == "completed" {
			return tx.SettleQuota(a.ID)
		}
		return tx.ReleaseQuota(a.ID)
	})
}

func (d *Downloader) ResumeTask(ctx context.Context, id int64, reason string) error {
	a, e := d.DB.Task(id)
	if e != nil {
		return e
	}
	if a.Status != "paused" || a.PauseReason != reason {
		return store.ErrStale
	}
	if reason == "storage_unavailable" {
		return d.recoverOne(ctx, a)
	}
	if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.ResumeTask(a.Fence(), reason) }); e != nil {
		return e
	}
	if a.DownloadVerifiedAt == nil {
		return nil
	}
	a, e = d.DB.Task(id)
	if e != nil {
		return e
	}
	return d.recoverOne(ctx, a)
}

func (d *Downloader) RetryTask(ctx context.Context, id int64) error {
	a, e := d.DB.Task(id)
	if e != nil {
		return e
	}
	if a.Status != "failed" {
		return store.ErrStale
	}
	if a.DownloadVerifiedAt == nil {
		cloud, err := d.cloudTask(a)
		if err != nil {
			return err
		}
		if cloud {
			_, err = d.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{RetryID: id, VerifiedFence: a.Fence()})
			if err != nil {
				return err
			}
			return d.cleanup(a)
		}
	}
	s, e := d.DB.Source(a.SourceID)
	if e != nil {
		return e
	}
	if _, e = d.taskTarget(ctx, a, s); e != nil {
		return e
	}
	reuse := false
	for _, p := range []string{a.IntendedFinalPath, a.StagingPath, d.temp(a)} {
		ok, e := matches(a, p)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if ok {
			reuse = true
			break
		}
	}
	if _, e = d.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{RetryID: id, ReuseVerified: reuse, VerifiedFence: a.Fence()}); e != nil {
		return e
	}
	if !reuse {
		return d.cleanup(a)
	}
	a, e = d.DB.Task(id)
	if e != nil {
		return e
	}
	return d.recoverOne(ctx, a)
}

// RedownloadTask 支持对失败、已取消、已完成、已暂停或下载中的任务发起全新重新下载（默认保留已有文件）。
func (d *Downloader) RedownloadTask(ctx context.Context, id int64) (int64, error) {
	return d.RedownloadTaskWithStrategy(ctx, id, "keep_both")
}

// RedownloadTaskWithStrategy 支持在重新下载已完成任务时选择 overwrite（先校验新文件再原子替换旧文件）或 keep_both（保留原文件另存）。
func (d *Downloader) RedownloadTaskWithStrategy(ctx context.Context, id int64, strategy string) (int64, error) {
	if strategy == "" {
		strategy = "keep_both"
	}
	if strategy != "keep_both" && strategy != "overwrite" {
		return 0, errors.New("重新下载策略无效，仅支持 overwrite 或 keep_both")
	}
	a, e := d.DB.Task(id)
	if e != nil {
		return 0, e
	}
	switch a.Status {
	case "moving":
		return 0, errors.New("任务正在归档中，请等待完成后再操作")
	case "pending":
		return 0, errors.New("任务已在等待下载队列中")
	case "downloading", "paused", "failed", "cancelled", "completed":
	default:
		return 0, store.ErrStale
	}
	s, e := d.DB.Source(a.SourceID)
	if e != nil {
		return 0, e
	}
	if s.Deleted {
		return 0, errors.New("请先重新添加该订阅源")
	}
	cloud, e := d.cloudTask(a)
	if e != nil {
		return 0, e
	}
	if !cloud {
		if _, e = d.taskTarget(ctx, a, s); e != nil {
			return 0, e
		}
	}
	if strategy == "overwrite" && (cloud || drive.IsRemote(a.FinalPath)) {
		return 0, errors.New("网盘重新下载仅支持保留原文件")
	}
	switch a.Status {
	case "downloading", "paused":
		if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.ResetForRedownload(a.Fence()) }); e != nil {
			return 0, e
		}
		if a.Status == "downloading" {
			d.interrupt(a)
			return a.ID, nil
		}
		if a.BatchID != nil || a.StagingPath != "" {
			if e = d.cleanup(a); e != nil {
				return a.ID, e
			}
		}
		return a.ID, nil
	case "failed", "cancelled":
		var taskID int64
		if e = d.DB.Write(ctx, func(tx *store.Tx) error {
			var err error
			taskID, err = tx.RequeueRedownload(a.ID)
			return err
		}); e != nil {
			return 0, e
		}
		if a.BatchID != nil || a.StagingPath != "" {
			if e = d.cleanup(a); e != nil {
				return taskID, e
			}
		}
		return taskID, nil
	case "completed":
		origID := a.ID
		clone := store.Task{
			AccountID:          a.AccountID,
			SourceID:           a.SourceID,
			PeerKey:            a.PeerKey,
			MsgID:              a.MsgID,
			GroupedID:          a.GroupedID,
			PartIndex:          a.PartIndex,
			PartTotal:          a.PartTotal,
			TGFileUniqueID:     a.TGFileUniqueID,
			FileName:           a.FileName,
			FileSize:           a.FileSize,
			DurationSec:        a.DurationSec,
			Width:              a.Width,
			Height:             a.Height,
			MIMEType:           a.MIMEType,
			Caption:            a.Caption,
			MsgDate:            a.MsgDate,
			TDLMsgJSON:         a.TDLMsgJSON,
			Priority:           max(a.Priority, 1),
			RedownloadStrategy: strategy,
			MatchedRuleName:    a.MatchedRuleName,
			MatchedTagsJSON:    a.MatchedTagsJSON,
			ResolvedTargetDir:  a.ResolvedTargetDir,
			ResolvedMediaMode:  a.ResolvedMediaMode,
			ResolvedCategory:   a.ResolvedCategory,
			ResolvedTemplate:   a.ResolvedTemplate,
			NFOGenresJSON:      a.NFOGenresJSON,
			ExtraTagsJSON:      a.ExtraTagsJSON,
		}
		if strategy == "overwrite" {
			clone.ReplacesTaskID = &origID
			clone.SeasonYear = a.SeasonYear
			clone.EpisodeNum = a.EpisodeNum
		}
		return d.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{Task: clone, ForceRedownload: true})
	}
	return 0, store.ErrStale
}
