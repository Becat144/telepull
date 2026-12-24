package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/downloader"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/notify"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (s *Server) configure(group *engine.Sessions) {
	s.sessions = group
	s.configureSync()
	s.dl = s.newDownloader()
}

func (s *Server) configureSync() {
	globalRouting := s.effectiveGlobalRouting()
	s.poller = poller.New(s.db, s.sessions)
	s.poller.Rule = s.settings.Rule
	s.poller.GlobalRouting = globalRouting
	s.poller.AllowedRoots = s.cfg.AllowedRoots
	s.poller.ProxyReady = s.proxyReady
	ss := s.sessions
	s.poller.OnError = func(id int64, e error) { s.workerError(ss, fmt.Sprintf("poll:%d", id), e) }
	s.scanner = scanner.New(s.db, s.sessions)
	s.scanner.Rule = s.settings.Rule
	s.scanner.GlobalRouting = globalRouting
	s.scanner.AllowedRoots = s.cfg.AllowedRoots
}

func (s *Server) workerError(group *engine.Sessions, category string, err error) {
	s.audit(category, err)
	if errors.Is(err, proxy.ErrProxyUnavailable) {
		return
	}
	var flood *engine.FloodWaitError
	if errors.As(err, &flood) && s.notifier != nil {
		s.notifier.NotifyAlert("flood_wait", "TG 视频下载器 · 触发 Telegram 限流", fmt.Sprintf("接口请求触发限流，系统已自动退避 %s 后继续。", flood.Wait), 30*time.Minute)
	}
	if errors.Is(err, engine.ErrOffline) || errors.Is(err, engine.ErrAccountMismatch) {
		if s.notifier != nil {
			s.notifier.NotifyAlert("auth_expired", "TG 视频下载器 · Telegram 会话已离线", err.Error(), 60*time.Minute)
		}
		select {
		case s.recheck <- group:
		default:
		}
	}
}

// 不能从工作协程内部停止并等待自己。迟到的旧会话错误不能撤销新授权。
func (s *Server) watchAuth() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case group := <-s.recheck:
			s.mu.Lock()
			if group != nil && s.sessions == group && s.flow == nil {
				s.stopWorkers()
				s.bind()
			}
			s.mu.Unlock()
		}
	}
}

func (s *Server) newDownloader() *downloader.Downloader {
	d := downloader.New(s.db, s.sessions, s.cfg.PkgVar, s.cfg.AllowedRoots)
	d.Assets = media.New(s.db, s.settings.FFmpegPath)
	d.Categories = s.settings.Categories
	d.GlobalRouting = s.effectiveGlobalRouting()
	d.Limit, d.Threads, d.Reserve = s.settings.Limit, s.settings.Threads, s.settings.MinFreeMB<<20
	if s.settings.StallTimeoutSec >= 0 {
		d.StallTimeout = time.Duration(s.settings.StallTimeoutSec) * time.Second
	}
	if s.settings.LargeFileMB >= 0 {
		d.LargeFileBytes = s.settings.LargeFileMB << 20
	}
	d.OnError = func(e error) { s.audit("download", e) }
	d.OnTaskCompleted = func(a store.Task, src store.Source) {
		s.lastRPCAt.Store(time.Now().Unix())
		if s.notifier != nil {
			raw := ruleengine.RawMessage{MsgID: a.MsgID, Caption: a.Caption, FileName: a.FileName}
			s.notifier.NotifyCompleted(notify.CompletedItem{
				Title:     raw.DisplayTitle(),
				Channel:   src.Title,
				Category:  a.ResolvedCategory,
				FinalPath: a.FinalPath,
				Size:      a.FileSize,
			})
		}
	}
	d.OnTaskFailed = func(a store.Task, reason string) {
		if s.notifier != nil {
			raw := ruleengine.RawMessage{MsgID: a.MsgID, Caption: a.Caption, FileName: a.FileName}
			s.notifier.NotifyAlert("failed", "TG 视频下载器 · 下载任务失败", fmt.Sprintf("任务 #%d (%s) 最终失败：%s", a.ID, raw.DisplayTitle(), reason), 0)
		}
	}
	d.ProxyReady = s.proxyReady
	d.SetPaused(s.paused.Load(), !s.pauseGraceful.Load())
	return d
}

func (s *Server) stopWorkers() {
	if s.stop != nil {
		s.stop()
		s.stop = nil
	}
	s.poller.Stop()
	s.workers.Wait()
}

// hasTDLSession 判断隔离目录中是否已有该命名空间的 BoltDB 会话文件，避免首次未登录时拉起 tdl 阻塞网络。
func (s *Server) hasTDLSession(ns string) bool {
	if s.api.Mode() != "tdl" {
		return true
	}
	_, err := os.Stat(filepath.Join(s.cfg.PkgVar, "tdl_home", ns, "data", ns))
	return err == nil
}

// bindAsync 在不持有写锁的情况下完成初始会话探测，防止网络不通或代理未启动时阻塞 HTTP 监听与 Web 管理台。
func (s *Server) bindAsync() {
	if s.ctx.Err() != nil {
		return
	}
	if !s.hasTDLSession("control") {
		s.mu.Lock()
		if s.flow == nil && s.sessions == nil {
			s.sessionError = engine.ErrOffline.Error()
		}
		s.mu.Unlock()
		return
	}
	if !s.proxyReady() {
		s.mu.Lock()
		if s.flow == nil && s.sessions == nil {
			s.sessionError = proxy.ErrProxyUnavailable.Error()
		}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	dual := s.dual
	hasFlow := s.flow != nil
	if hasFlow {
		s.mu.Unlock()
		return
	}
	probeCtx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
	s.bindCancel = cancel
	s.mu.Unlock()
	defer cancel()
	group, e := engine.NewBoundSessions(probeCtx, s.api, dual, s.db)
	if s.ctx.Err() != nil || errors.Is(probeCtx.Err(), context.Canceled) {
		s.mu.Lock()
		s.bindCancel = nil
		s.mu.Unlock()
		return
	}
	var dlOnline bool
	if group != nil {
		dlOnline = dual
		if !dual && s.hasTDLSession("download") {
			pCtx, pCancel := context.WithTimeout(probeCtx, 15*time.Second)
			account, err := s.api.ProbeAuth(pCtx, "download")
			pCancel()
			dlOnline = err == nil && account.Online && account.UserID == group.UserID()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindCancel = nil
	// 如果探测期间用户已进入登录流程、切换了双会话设置或已有新会话，丢弃陈旧探测结果。
	if s.flow != nil || s.sessions != nil || s.dual != dual {
		return
	}
	s.applyBound(group, e, dlOnline)
}

// 调用方持有写锁，且旧会话的全部工作协程已退出。
func (s *Server) bind() error {
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if !s.hasTDLSession("control") {
		return s.applyBound(nil, engine.ErrOffline, false)
	}
	if !s.proxyReady() {
		return s.applyBound(nil, proxy.ErrProxyUnavailable, false)
	}
	group, e := engine.NewBoundSessions(s.ctx, s.api, s.dual, s.db)
	dlOnline := s.dual && e == nil
	if group != nil && !s.dual && s.hasTDLSession("download") {
		account, err := s.api.ProbeAuth(s.ctx, "download")
		dlOnline = err == nil && account.Online && account.UserID == group.UserID()
	}
	return s.applyBound(group, e, dlOnline)
}

func (s *Server) applyBound(group *engine.Sessions, e error, dlOnline bool) error {
	s.sessionError = ""
	s.downloadOnline = dlOnline && group != nil
	if e != nil {
		s.sessionError = redact.RedactString(e.Error())
		s.audit("telegram", e)
	}
	s.configure(group)
	if group == nil {
		return e
	}
	s.lastRPCAt.Store(time.Now().Unix())
	s.recordAccountProbe(group.Account())
	// 确保首次启动和未手动刷新缓存时也能直接选择收藏夹。
	saved := savedDialog(group.UserID())
	if err := s.db.Write(s.ctx, func(tx *store.Tx) error { return tx.SaveDialog(saved) }); err != nil {
		s.audit("dialogs", err)
	}
	var ctx context.Context
	ctx, s.stop = context.WithCancel(s.ctx)
	s.poller.Start(ctx)
	s.workers.Add(2)
	go func() { defer s.workers.Done(); s.downloadLoop(ctx) }()
	go func() { defer s.workers.Done(); s.scanLoop(ctx) }()
	return nil
}

func savedDialog(id int64) store.Dialog {
	return store.Dialog{PeerKey: engine.FormatPeerKey("saved", id), PeerType: "saved", RawPeerID: id, TDLChatArg: strconv.FormatInt(id, 10), Title: "收藏夹 Saved Messages"}
}

func (s *Server) downloadLoop(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var check time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// 写锁可能正在等待旧工作组退出，此处不能阻塞取锁。
		if !s.mu.TryLock() {
			continue
		}
		if s.reloadDL {
			s.dl = s.newDownloader()
			s.reloadDL = false
		}
		d := s.dl
		s.mu.Unlock()
		if s.paused.Load() {
			if resumeTS := s.resumeAt.Load(); resumeTS > 0 && time.Now().Unix() >= resumeTS {
				_ = s.setDownloadPaused(ctx, false, false, 0)
			} else {
				continue
			}
		}
		if time.Now().After(check) {
			if e := d.ResumeAvailable(ctx); e != nil {
				s.audit("storage", e)
			}
			check = time.Now().Add(d.CheckInterval)
		}
		if e := d.RunOnce(ctx); e != nil {
			s.workerError(d.Sessions, "download", e)
			var flood *engine.FloodWaitError
			if errors.As(e, &flood) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(flood.Wait):
				}
			}
		}
	}
}

func (s *Server) scanLoop(ctx context.Context) {
	tick := time.NewTicker(600 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !s.proxyReady() {
			continue
		}
		if !s.mu.TryRLock() {
			continue
		}
		sc := s.scanner
		s.mu.RUnlock()
		jobs, e := s.db.RunnableScans()
		if e != nil {
			s.audit("scan", e)
			continue
		}
		for _, job := range jobs {
			if ctx.Err() != nil {
				return
			}
			if e = sc.Step(ctx, job.ID); e != nil && ctx.Err() == nil && !errors.Is(e, store.ErrStale) {
				if errors.Is(e, proxy.ErrProxyUnavailable) {
					break
				}
				var flood *engine.FloodWaitError
				if errors.As(e, &flood) {
					break
				}
				s.workerError(sc.Sessions, "scan", e)
				_ = s.db.Write(ctx, func(tx *store.Tx) error {
					cur, err := tx.ScanJob(job.ID)
					if err != nil {
						return err
					}
					if cur.Status != job.Status || cur.CursorMsgID != job.CursorMsgID {
						return store.ErrStale
					}
					cur.Status = "paused"
					cur.ErrorMsg = redact.RedactString(e.Error())
					return tx.SaveScanJob(&cur)
				})
			}
			// 短作业可能在两次进度采样之间完成，按已提交的游标发送变更。
			if row, err := s.db.ScanJob(job.ID); err == nil && (row.Status != job.Status || row.CursorMsgID != job.CursorMsgID) {
				s.scanEvent(row)
			}
		}
	}
}
