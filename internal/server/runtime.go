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
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (s *Server) configure(group *engine.Sessions) {
	s.sessions = group
	s.configureSync()
	s.dl = s.newDownloader()
}

func (s *Server) configureSync() {
	s.poller = poller.New(s.db, s.sessions)
	s.poller.Rule = s.settings.Rule
	ss := s.sessions
	s.poller.OnError = func(id int64, e error) { s.workerError(ss, fmt.Sprintf("poll:%d", id), e) }
	s.scanner = scanner.New(s.db, s.sessions)
	s.scanner.Rule = s.settings.Rule
}

func (s *Server) workerError(group *engine.Sessions, category string, err error) {
	s.audit(category, err)
	if errors.Is(err, engine.ErrOffline) || errors.Is(err, engine.ErrAccountMismatch) {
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
	d.Limit, d.Threads, d.Reserve = s.settings.Limit, s.settings.Threads, s.settings.MinFreeMB<<20
	d.OnError = func(e error) { s.audit("download", e) }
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

// 调用方持有写锁，且旧会话的全部工作协程已退出。
func (s *Server) bind() error {
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	group, e := engine.NewBoundSessions(s.ctx, s.api, s.dual, s.db)
	s.sessionError = ""
	s.downloadOnline = s.dual && e == nil
	if e != nil {
		s.sessionError = redact.RedactString(e.Error())
		s.audit("telegram", e)
	}
	s.configure(group)
	if group == nil {
		return e
	}
	// 关闭独立下载只切换调度方式，已授权的下载会话仍可再次启用。
	if !s.dual {
		_, statErr := os.Stat(filepath.Join(s.cfg.PkgVar, "tdl_home", "download", "data", "download"))
		if s.api.Mode() != "tdl" || statErr == nil {
			account, err := s.api.ProbeAuth(s.ctx, "download")
			s.downloadOnline = err == nil && account.Online && account.UserID == group.UserID()
		}
	}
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
