// Package downloader 执行有界微批次、可信完成校验和断电安全发布。
package downloader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/bwlimit"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Downloader struct {
	Drive                      *drive.Service
	DB                         *store.Store
	Sessions                   *engine.Sessions
	Roots                      []string
	Assets                     *media.Generator
	Categories                 ruleengine.CategoryConfig
	GlobalRouting              ruleengine.RoutingConfig
	Limit, Threads, MaxRetries int
	MaxStallRetries            int
	LargeFileBytes             int64
	Reserve                    uint64
	CheckInterval              time.Duration
	StallTimeout               time.Duration
	Hooks                      Hooks
	OnError                    func(error)
	OnTaskCompleted            func(store.Task, store.Source)
	OnTaskFailed               func(store.Task, string)
	OnCompletionActions        func(context.Context, store.CompletionAction, string) error
	ProxyReady                 func() bool
	// Bandwidth 为空时使用进程内共享协调器，保证主账号与子账号共用同一总桶。
	Bandwidth       *bwlimit.Coordinator
	tmp             string
	rate            float64
	run             sync.Mutex
	mu              sync.Mutex
	paused          atomic.Bool
	gracefulPause   atomic.Bool
	active          int64
	abort           context.CancelFunc
	batchSeq        int64
	lastExtMaintain time.Time
	extMu           sync.Mutex
	// 后台任务每次使用授权目录前都要复核当前快照，防止继续使用失效的路径。
	CurrentRoots func() []string
}

func (d *Downloader) allowedRoots() []string {
	if d.CurrentRoots != nil {
		return d.CurrentRoots()
	}
	return slices.Clone(d.Roots)
}

// 实例级共享限速协调器：主账号与子账号的下载批次共用同一全局桶。
var sharedBandwidth = bwlimit.NewCoordinator(nil)

// SharedBandwidth 返回进程内共享的限速协调器。
func SharedBandwidth() *bwlimit.Coordinator { return sharedBandwidth }

// 活跃限速转发器登记表，用于展示受控通道连接数与批次结束后的资源回收校验。
var activeForwarders sync.Map // *bwlimit.Forwarder -> struct{}

// ActiveForwarderConns 汇总当前所有受控转发通道的连接数。
func ActiveForwarderConns() int {
	total := 0
	activeForwarders.Range(func(k, _ any) bool {
		total += k.(*bwlimit.Forwarder).ActiveConns()
		return true
	})
	return total
}

func (d *Downloader) coordinator() *bwlimit.Coordinator {
	if d.Bandwidth != nil {
		return d.Bandwidth
	}
	return sharedBandwidth
}

// 上游代理提供器按数据库实例注册，随 Server 生命周期覆盖下载器重建。
var upstreamProviders sync.Map // *store.Store -> func(context.Context) (string, func(), error)

// RegisterUpstreamProxy 注册下载限速转发器的上游代理租约入口；返回空 URL 表示直连。
func RegisterUpstreamProxy(db *store.Store, fn func(context.Context) (string, func(), error)) {
	if fn == nil {
		upstreamProviders.Delete(db)
		return
	}
	upstreamProviders.Store(db, fn)
}

func (d *Downloader) upstreamProxy(ctx context.Context) (string, func(), error) {
	if v, ok := upstreamProviders.Load(d.DB); ok {
		return v.(func(context.Context) (string, func(), error))(ctx)
	}
	return "", func() {}, nil
}

// effectiveLimit 取用户档位、时段上限与自适应上限的最小值。
func (d *Downloader) effectiveLimit(sched store.EffectiveSchedule) int {
	limit := d.Limit
	if sched.EffectiveLimit > 0 && sched.EffectiveLimit < limit {
		limit = sched.EffectiveLimit
	}
	if adaptive, err := d.DB.Adaptive(); err == nil && adaptive.Enabled && adaptive.CurrentLimit > 0 && adaptive.CurrentLimit < limit {
		limit = adaptive.CurrentLimit
	}
	return max(limit, 1)
}

func (d *Downloader) Paused() bool { return d.paused.Load() }

func (d *Downloader) ActiveBatchID() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.active
}

func (d *Downloader) PausingAfterCurrent() bool {
	return d.paused.Load() && d.gracefulPause.Load() && d.ActiveBatchID() > 0
}

// SetPaused 控制全局下载调度启停；immediate 为 true 时立即中断当前下载批次，为 false 时允许当前在途批次自然完成。
func (d *Downloader) SetPaused(paused, immediate bool) {
	d.mu.Lock()
	d.paused.Store(paused)
	if !paused {
		d.gracefulPause.Store(false)
	} else {
		d.gracefulPause.Store(!immediate)
	}
	if paused && immediate && d.abort != nil {
		d.abort()
	}
	d.mu.Unlock()
}

func New(db *store.Store, s *engine.Sessions, pkgVar string, roots []string) *Downloader {
	return &Downloader{
		DB:              db,
		Sessions:        s,
		Roots:           roots,
		Assets:          media.New(db, ""),
		tmp:             filepath.Join(pkgVar, "tmp"),
		Limit:           2,
		Threads:         4,
		MaxRetries:      3,
		MaxStallRetries: 2,
		LargeFileBytes:  300 << 20,
		Reserve:         2 << 30,
		CheckInterval:   15 * time.Second,
		StallTimeout:    90 * time.Second,
		rate:            2 << 20,
	}
}

func tempPath(dir string, a store.Task) string {
	_, id, _ := engine.ParsePeerKey(a.PeerKey)
	return filepath.Join(dir, fmt.Sprintf("%d_%d", id, a.MsgID))
}

func (d *Downloader) batchDir(id int64) string {
	return filepath.Join(d.tmp, fmt.Sprintf("batch_%d", id))
}

type entry struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
	File string `json:"file"`
}

type manifest struct {
	ID       int64   `json:"id"`
	Messages []entry `json:"messages"`
}

func manifests(items []engine.DownloadItem) []manifest {
	var out []manifest
	index := map[string]int{}
	for _, v := range items {
		a := v.Task
		i, ok := index[a.PeerKey]
		if !ok {
			_, raw, _ := engine.ParsePeerKey(a.PeerKey)
			i = len(out)
			index[a.PeerKey] = i
			out = append(out, manifest{ID: raw})
		}
		name := a.FileName
		if name == "" {
			name = "video.mp4"
		}
		out[i].Messages = append(out[i].Messages, entry{a.MsgID, "message", name})
	}
	return out
}

func (d *Downloader) selectItems(ctx context.Context, cfg drive.Config, limit int) ([]engine.DownloadItem, string, error) {
	if d.Limit < 1 || d.Threads < 1 || d.CheckInterval <= 0 {
		return nil, "", errors.New("下载参数无效")
	}
	if limit < 1 {
		limit = d.Limit
	}
	// 防饿死候选单独查询，保证等待最久的任务不在截断窗口外时仍能获得机会。
	var oldest *store.Task
	if order, err := d.DB.QueueOrder(); err == nil && order.StarvationGuard && d.batchSeq > 0 && d.batchSeq%10 == 0 {
		if a, err := d.DB.OldestPendingTask(); err == nil {
			oldest = &a
		}
	}
	if e := os.MkdirAll(d.tmp, 0700); e != nil {
		return nil, "", e
	}
	source, e := d.volume(d.tmp)
	if e != nil {
		return nil, "", e
	}
	capacity := max(limit*2, 4)
	tasks, e := d.DB.PendingTasks(capacity * 4)
	if e != nil {
		return nil, "", e
	}
	if oldest != nil {
		found := false
		for i, a := range tasks {
			if a.ID == oldest.ID {
				found = true
				if i > 0 {
					tasks = append([]store.Task{*oldest}, append(tasks[:i:i], tasks[i+1:]...)...)
				}
				break
			}
		}
		if !found {
			tasks = append([]store.Task{*oldest}, tasks...)
		}
	}
	day, _, err := d.DB.QuotaDay(time.Now())
	if err != nil {
		return nil, "", err
	}
	required := map[uint64]uint64{}
	seen := map[int64]string{}
	var quotaFilesUsed int64
	var quotaBytesUsed int64
	var items []engine.DownloadItem
	for _, a := range tasks {
		_, raw, e := engine.ParsePeerKey(a.PeerKey)
		if e != nil {
			return nil, "", e
		}
		if seen[raw] != "" && seen[raw] != a.PeerKey {
			continue
		}
		if n := len(items); n > 0 && (n == capacity || items[0].Task.AccountID != a.AccountID || (d.LargeFileBytes > 0 && a.FileSize >= d.LargeFileBytes) || (float64(required[source.ID])+float64(a.FileSize))/d.rate > 600) {
			break
		}
		// 额度预检：超大单文件跳过不阻塞队头，额度用尽停止本轮领取。
		filesRoom, bytesRoom, maxBytes, quotaOn, err := d.DB.QuotaRoom(a.AccountID, day)
		if err != nil {
			return nil, "", err
		}
		if quotaOn {
			reserved, err := d.DB.HasQuotaReservation(a.ID)
			if err != nil {
				return nil, "", err
			}
			if !reserved {
				if maxBytes > 0 && a.FileSize > maxBytes {
					_ = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.BumpQuotaOversized(day) })
					continue
				}
				filesLeft, bytesLeft := filesRoom-quotaFilesUsed, bytesRoom-quotaBytesUsed
				if (a.FileSize <= 0 && maxBytes > 0) || (filesRoom >= 0 && filesLeft <= 0) || (bytesRoom >= 0 && a.FileSize > bytesLeft) {
					break
				}
				quotaFilesUsed++
				quotaBytesUsed += a.FileSize
			}
		}
		dest, e := d.destination(cfg, a)
		if e != nil {
			return nil, "", e
		}
		if dest != "" && d.Sessions.UserID() == a.AccountID {
			if len(items) == 0 {
				return []engine.DownloadItem{{Task: a}}, dest, nil
			}
			break
		}
		s, e := d.DB.Source(a.SourceID)
		if e != nil {
			return nil, "", e
		}
		v, e := d.taskTarget(ctx, a, s)
		reason := ""
		n := uint64(a.FileSize)
		switch {
		case d.Sessions.UserID() != a.AccountID:
			reason = "account_mismatch"
		case e != nil:
			reason = "storage_unavailable"
		case len(items) == 0 && (!d.enough(source, n) || !d.enough(v, n)):
			reason = "disk_low"
		}
		if reason != "" {
			if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.Pause(a.Fence(), reason) }); e != nil {
				return nil, "", e
			}
			continue
		}
		if !d.enough(source, required[source.ID]+n) || !d.enough(v, required[v.ID]+n) {
			break
		}
		required[source.ID] += n
		if v.ID != source.ID {
			required[v.ID] += n
		}
		seen[raw] = a.PeerKey
		items = append(items, engine.DownloadItem{Task: a})
		if d.LargeFileBytes > 0 && a.FileSize >= d.LargeFileBytes {
			break
		}
	}
	return items, "", nil
}

func (d *Downloader) claim(ctx context.Context) (engine.DownloadBatchRequest, error) {
	cfg, err := d.driveConfig()
	if err != nil {
		return engine.DownloadBatchRequest{}, err
	}
	r, _, err := d.claimFor(ctx, cfg)
	return r, err
}
func (d *Downloader) claimFor(ctx context.Context, cfg drive.Config) (engine.DownloadBatchRequest, string, error) {
	sched, e := d.DB.EffectiveSchedule(time.Now(), d.paused.Load())
	if e != nil {
		return engine.DownloadBatchRequest{}, "", e
	}
	limit := d.effectiveLimit(sched)
	r := engine.DownloadBatchRequest{Limit: limit, Threads: d.Threads}
	items, dest, e := d.selectItems(ctx, cfg, limit)
	if e != nil || len(items) == 0 {
		return r, "", e
	}
	day, _, e := d.DB.QuotaDay(time.Now())
	if e != nil {
		return r, "", e
	}
	b := store.Batch{Namespace: d.Sessions.DownloadNamespace(), Status: "running"}
	docs := manifests(items)
	e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SaveBatch(&b); e != nil {
			return e
		}
		b.BatchDir = d.batchDir(b.ID)
		r.Dir = b.BatchDir
		var ids []int64
		for i, v := range items {
			if e := tx.ReserveQuota(v.Task.AccountID, day, v.Task.ID, v.Task.FileSize); e != nil {
				return e
			}
			if _, e := tx.StartTask(v.Task.ID, b.ID); e != nil {
				return e
			}
			a, e := tx.Task(v.Task.ID)
			if e != nil {
				return e
			}
			// 领取和保存目标使用同一事务，重试不能覆盖已有绑定。
			if dest != "" {
				key := drive.BindingKey(a.ID)
				bound, err := tx.Setting(key)
				switch {
				case errors.Is(err, sql.ErrNoRows):
					if err = tx.SaveSetting(store.Setting{Key: key, Value: dest}); err != nil {
						return err
					}
				case err != nil:
					return err
				case bound.Value != dest:
					return store.ErrStale
				}
			}
			items[i] = engine.DownloadItem{Task: a, Path: tempPath(r.Dir, a)}
			ids = append(ids, a.ID)
		}
		for i := range docs {
			r.ManifestFiles = append(r.ManifestFiles, filepath.Join(r.Dir, fmt.Sprintf("chat_%d.json", i)))
		}
		files, _ := json.Marshal(r.ManifestFiles)
		order, _ := json.Marshal(ids)
		b.ManifestFilesJSON = string(files)
		b.TaskIDsJSON = string(order)
		return tx.SaveBatch(&b)
	})
	if e != nil {
		return r, "", e
	}
	r.Items = items
	if e = os.Mkdir(r.Dir, 0700); e == nil {
		for i, doc := range docs {
			data, err := json.Marshal(doc)
			if err != nil {
				e = err
				break
			}
			if e = os.WriteFile(r.ManifestFiles[i], data, 0600); e != nil {
				break
			}
		}
	}
	if e != nil {
		return r, "", errors.Join(e, d.interruptClaim(context.WithoutCancel(ctx), r, e))
	}
	d.batchSeq++
	return r, dest, nil
}

func (d *Downloader) interruptClaim(ctx context.Context, r engine.DownloadBatchRequest, cause error) error {
	var b store.Batch
	err := d.DB.Write(ctx, func(tx *store.Tx) error {
		var e error
		b, e = tx.Batch(r.Items[0].Task.Fence().BatchID)
		if e != nil {
			return e
		}
		b.Status = "abandoned"
		if errors.Is(cause, context.Canceled) {
			b.InterruptedReason = "paused"
		}
		for _, v := range r.Items {
			switch {
			case errors.Is(cause, syscall.ENOSPC):
				e = tx.Pause(v.Task.Fence(), "disk_low")
			case errors.Is(cause, context.Canceled):
				e = tx.RequeueInterrupted(v.Task.Fence())
			default:
				e = tx.Requeue(v.Task.Fence())
			}
			if e != nil && !errors.Is(e, store.ErrStale) {
				return e
			}
		}
		return tx.SaveBatch(&b)
	})
	if err == nil && b.BatchDir != "" {
		_ = d.cleanBatch(b)
	}
	return err
}
