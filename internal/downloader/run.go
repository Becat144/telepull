package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (d *Downloader) Start(ctx context.Context) error {
	if e := d.RecoverOnStartup(ctx); e != nil {
		return e
	}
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

func (d *Downloader) monitor(ctx context.Context, r engine.DownloadBatchRequest, cancel context.CancelFunc, reason *atomic.Int32, done chan struct{}) {
	defer close(done)
	paths := map[string]bool{r.Dir: true}
	for _, v := range r.Items {
		a, e := d.DB.Source(v.Task.SourceID)
		if e != nil {
			cancel()
			return
		}
		paths[a.TargetDir] = true
	}
	tick := time.NewTicker(d.CheckInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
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
	r, e := d.claim(ctx)
	if e != nil || len(r.Items) == 0 {
		return e
	}
	id := r.Items[0].Task.Fence().BatchID
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	d.mu.Lock()
	d.active = id
	d.abort = cancel
	d.mu.Unlock()
	fences := make(map[int64]store.Fence)
	for _, v := range r.Items {
		fences[v.Task.ID] = v.Task.Fence()
	}
	done := make(chan struct{})
	var reason atomic.Int32
	go d.monitor(c, r, cancel, &reason, done)
	start := time.Now()
	res, runErr := d.Sessions.DownloadBatch(c, r, func(p engine.TaskProgress) {
		f, ok := fences[p.TaskID]
		if !ok || p.Bytes < 0 {
			return
		}
		err := d.DB.Write(c, func(tx *store.Tx) error { return tx.Progress(f, p.Bytes) })
		if err != nil && !errors.Is(err, store.ErrStale) && c.Err() == nil && d.OnError != nil {
			d.OnError(err)
		}
	})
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
			e = d.verify(ctx, a, v.Path)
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
		if reason.Load() == 2 {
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
	b, e := d.DB.Batch(id)
	if e != nil {
		return errors.Join(result, e)
	}
	b.Status = "completed"
	if aborted || runErr != nil || result != nil {
		b.Status = "interrupted"
		b.InterruptedReason = "engine"
		if reason.Load() == 2 {
			b.InterruptedReason = "storage_unavailable"
		} else if reason.Load() == 1 {
			b.InterruptedReason = "disk_low"
		}
	}
	e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveBatch(&b) })
	if e == nil {
		e = d.cleanBatch(b)
	}
	return errors.Join(result, runErr, e)
}

func (d *Downloader) unfinished(ctx context.Context, a store.Task, cause error, aborted bool) error {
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
		case errors.Is(cause, errUnavailable):
			return tx.Pause(f, "storage_unavailable")
		case errors.Is(cause, engine.ErrOffline):
			return tx.Pause(f, "auth_expired")
		case errors.Is(cause, syscall.ENOSPC):
			return tx.Pause(f, "disk_low")
		case aborted || errors.As(cause, &flood):
			return tx.RequeueInterrupted(f)
		case a.RetryCount >= int64(d.MaxRetries):
			return tx.Fail(f, "download", cause.Error())
		}
		return tx.Requeue(f)
	})
	if e != nil && !errors.Is(e, store.ErrStale) {
		return e
	}
	if errors.Is(cause, errUnavailable) {
		return nil
	}
	return d.cleanup(a)
}

var errUnavailable = errors.New("运行期间无法访问存储卷")

// ResumeAvailable 只处理系统空间及挂载暂停，用户与认证暂停必须由对应入口解除。
func (d *Downloader) ResumeAvailable(ctx context.Context) error {
	paused, e := d.DB.Tasks("paused", -1)
	if e != nil {
		return e
	}
	for _, a := range paused {
		if a.PauseReason != "disk_low" && a.PauseReason != "storage_unavailable" {
			continue
		}
		s, e := d.DB.Source(a.SourceID)
		if e != nil {
			return e
		}
		v, e := d.target(ctx, s)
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
	if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.Cancel(a.Fence()) }); e != nil {
		return e
	}
	if a.Status == "downloading" {
		d.interrupt(a)
		return nil
	}
	if a.BatchID != nil {
		return d.cleanup(a)
	}
	return nil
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
	s, e := d.DB.Source(a.SourceID)
	if e != nil {
		return e
	}
	if _, e = d.target(ctx, s); e != nil {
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
