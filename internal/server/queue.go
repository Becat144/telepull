package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (s *Server) registerQueue(m *http.ServeMux) {
	m.HandleFunc("GET /api/sources", s.listSources)
	m.HandleFunc("POST /api/sources", s.saveSource)
	m.HandleFunc("PUT /api/sources/{id}", s.saveSource)
	m.HandleFunc("DELETE /api/sources/{id}", s.removeSource)
	m.HandleFunc("POST /api/sources/{id}/poll", s.pollSource)
	m.HandleFunc("POST /api/sources/{id}/poster", s.uploadPoster)
	m.HandleFunc("POST /api/sources/{id}/discover-tags", s.discoverSourceTags)
	m.HandleFunc("POST /api/sources/{id}/routing/preview", s.previewSourceRouting)
	m.HandleFunc("GET /api/scans", s.listScans)
	m.HandleFunc("POST /api/scans", s.startScan)
	m.HandleFunc("POST /api/scans/preview", s.startScan)
	m.HandleFunc("POST /api/scans/{id}/{action}", s.controlScan)
	m.HandleFunc("GET /api/tasks", s.listTasks)
	m.HandleFunc("POST /api/tasks/batch", s.batchTasks)
	m.HandleFunc("GET /api/tasks/{id}/siblings", s.listTaskSiblings)
	m.HandleFunc("DELETE /api/tasks/{id}", s.deleteTask)
	m.HandleFunc("POST /api/tasks/{id}/{action}", s.controlTask)
	m.HandleFunc("POST /api/downloader/pause", s.pauseDownloader)
	m.HandleFunc("POST /api/downloader/resume", s.resumeDownloader)
	m.HandleFunc("GET /api/index", s.listIndex)
	m.HandleFunc("POST /api/index/check-missing", s.checkMissing)
	m.HandleFunc("POST /api/index/{id}/redownload", s.redownload)
	m.HandleFunc("GET /api/fs/browse", s.browse)
	m.HandleFunc("POST /api/fs/probe", s.probe)
}

func queueID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, 400, errors.New("记录编号无效"))
		return 0, false
	}
	return id, true
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	limit, offset := pagination(r)
	q := r.URL.Query()
	var source int64
	if raw := q.Get("source_id"); raw != "" {
		var err error
		source, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || source < 0 {
			fail(w, 400, errors.New("来源编号无效"))
			return
		}
	}
	items, total, err := s.db.TaskPageFiltered(q.Get("scope"), q.Get("status"), source, strings.TrimSpace(q.Get("q")), limit, offset)
	if items == nil {
		items = []store.Task{}
	}
	respond(w, M{"items": items, "total": total}, err)
}

func (s *Server) listTaskSiblings(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	siblings, err := s.db.ActiveSiblings(id)
	if siblings == nil {
		siblings = []store.Task{}
	}
	respond(w, M{"items": siblings, "total": len(siblings)}, err)
}

type deleteTaskOptions struct {
	DeleteFiles bool `json:"delete_files"`
	ClearDedup  bool `json:"clear_dedup"`
}

func (s *Server) removeOneTaskRecord(ctx context.Context, id int64, opts deleteTaskOptions) error {
	a, err := s.db.Task(id)
	if err != nil {
		return err
	}
	if a.Status != "completed" && a.Status != "cancelled" && a.Status != "failed" {
		return errors.New("仅允许删除已完成、已取消或已失败的任务记录")
	}
	if opts.DeleteFiles && a.FinalPath != "" {
		src, err := s.db.Source(a.SourceID)
		if err != nil {
			return err
		}
		if err := media.RemoveTaskFiles(a, src, s.cfg.AllowedRoots); err != nil {
			return err
		}
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		if opts.ClearDedup {
			if err := tx.DeleteDownloadedByMsg(a.AccountID, a.PeerKey, a.MsgID); err != nil {
				return err
			}
		}
		return tx.DeleteTask(id)
	})
}

func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var opts deleteTaskOptions
	if r.ContentLength != 0 {
		if err := decode(r, &opts); err != nil {
			fail(w, 400, err)
			return
		}
	}
	err := s.removeOneTaskRecord(r.Context(), id, opts)
	if err == nil {
		if counts, e := s.db.TaskCounts(); e == nil {
			s.hub.broadcast("task_status", M{"counts": counts})
		}
	}
	respond(w, nil, err)
}

type taskOptions struct {
	Immediate bool   `json:"immediate"`
	Priority  *int64 `json:"priority"`
	Strategy  string `json:"strategy"`
}

func (s *Server) controlTask(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var opts taskOptions
	if r.ContentLength != 0 {
		if err := decode(r, &opts); err != nil {
			fail(w, 400, err)
			return
		}
	}
	respond(w, nil, s.changeTask(r.Context(), id, r.PathValue("action"), opts))
}

func (s *Server) changeTask(ctx context.Context, id int64, action string, opts taskOptions) error {
	switch action {
	case "pause":
		return s.dl.PauseTask(ctx, id, opts.Immediate)
	case "cancel":
		return s.dl.CancelTask(ctx, id)
	case "retry":
		return s.dl.RetryTask(ctx, id)
	case "redownload":
		a, err := s.db.Task(id)
		if err != nil {
			return err
		}
		if a.Status == "paused" && (a.PauseReason == "account_mismatch" || a.PauseReason == "auth_expired") {
			if s.sessions == nil {
				return engine.ErrOffline
			}
			if s.sessions.UserID() != a.AccountID {
				return engine.ErrAccountMismatch
			}
		}
		_, err = s.dl.RedownloadTaskWithStrategy(ctx, id, opts.Strategy)
		return err
	case "resume":
		a, err := s.db.Task(id)
		if err != nil {
			return err
		}
		if a.Status == "downloading" && a.PauseReason == "user" {
			return s.db.Write(ctx, func(tx *store.Tx) error { return tx.ClearSoftPause(a.Fence()) })
		}
		if a.PauseReason == "account_mismatch" || a.PauseReason == "auth_expired" {
			if s.sessions == nil {
				return engine.ErrOffline
			}
			if s.sessions.UserID() != a.AccountID {
				return engine.ErrAccountMismatch
			}
		}
		return s.dl.ResumeTask(ctx, id, a.PauseReason)
	case "priority":
		if opts.Priority != nil && (*opts.Priority < 0 || *opts.Priority > 2147483647) {
			return errors.New("优先级应为非负的 32 位整数")
		}
		return s.db.Write(ctx, func(tx *store.Tx) error { return tx.SetPriority(id, opts.Priority) })
	case "regenerate-media":
		a, err := s.db.Task(id)
		if err != nil {
			return err
		}
		if _, err = config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots); err != nil {
			return err
		}
		return s.dl.Assets.RegenerateAssets(ctx, id)
	default:
		return errors.New("不支持的任务操作")
	}
}

func (s *Server) pauseDownloader(w http.ResponseWriter, r *http.Request) {
	var opts struct {
		Soft     bool   `json:"soft"`
		Mode     string `json:"mode"`
		ResumeAt int64  `json:"resume_at"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &opts); err != nil {
			fail(w, 400, err)
			return
		}
	}
	if opts.Mode != "" && opts.Mode != "graceful" && opts.Mode != "immediate" {
		fail(w, 400, errors.New("暂停模式无效，仅支持 graceful 或 immediate"))
		return
	}
	if opts.ResumeAt < 0 || (opts.ResumeAt > 0 && opts.ResumeAt <= time.Now().Unix()) {
		fail(w, 400, errors.New("定时恢复时间必须晚于当前时间"))
		return
	}
	graceful := opts.Soft || opts.Mode == "graceful"
	if err := s.setDownloadPaused(r.Context(), true, !graceful, opts.ResumeAt); err != nil {
		fail(w, 500, err)
		return
	}
	pausing := s.dl != nil && s.dl.PausingAfterCurrent()
	respond(w, M{"paused": true, "pausing": pausing, "resume_at": opts.ResumeAt}, nil)
}

func (s *Server) resumeDownloader(w http.ResponseWriter, r *http.Request) {
	if err := s.setDownloadPaused(r.Context(), false, false, 0); err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, M{"paused": false, "pausing": false, "resume_at": 0}, nil)
}

func (s *Server) setDownloadPaused(ctx context.Context, paused, immediate bool, resumeAt int64) error {
	val := "false"
	if paused {
		val = "true"
	} else {
		resumeAt = 0
	}
	if err := s.db.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SaveSetting(store.Setting{Key: "download_paused", Value: val}); e != nil {
			return e
		}
		if resumeAt > 0 {
			return tx.SaveSetting(store.Setting{Key: "download_resume_at", Value: strconv.FormatInt(resumeAt, 10)})
		}
		return tx.DeleteSetting("download_resume_at")
	}); err != nil {
		return err
	}
	s.paused.Store(paused)
	s.pauseGraceful.Store(paused && !immediate)
	s.resumeAt.Store(resumeAt)
	if s.dl != nil {
		s.dl.SetPaused(paused, immediate)
	}
	pausing := s.dl != nil && s.dl.PausingAfterCurrent()
	s.hub.broadcast("task_status", M{"download_paused": paused, "download_pausing": pausing, "download_resume_at": resumeAt})
	return nil
}

func (s *Server) batchTasks(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IDs         []int64 `json:"ids"`
		Action      string  `json:"action"`
		Immediate   bool    `json:"immediate"`
		Strategy    string  `json:"strategy"`
		DeleteFiles bool    `json:"delete_files"`
		ClearDedup  bool    `json:"clear_dedup"`
		SourceID    int64   `json:"source_id"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	if input.SourceID < 0 {
		fail(w, 400, errors.New("来源编号无效"))
		return
	}
	switch input.Action {
	case "pause", "resume", "cancel", "retry", "redownload", "delete_records":
		if len(input.IDs) == 0 {
			fail(w, 400, errors.New("请选择要操作的任务"))
			return
		}
	case "clear_completed", "redownload_failed", "retry_failed":
	default:
		fail(w, 400, errors.New("不支持的批量操作"))
		return
	}
	if len(input.IDs) > 1000 {
		fail(w, 400, errors.New("单次最多操作 1000 条任务"))
		return
	}
	seen := make(map[int64]bool)
	for _, id := range input.IDs {
		if id < 1 || seen[id] {
			fail(w, 400, errors.New("任务编号无效或重复"))
			return
		}
		seen[id] = true
	}
	var affected int64
	failures := map[int64]string{}
	var err error
	switch input.Action {
	case "clear_completed":
		err = s.db.Write(r.Context(), func(tx *store.Tx) error {
			var e error
			affected, e = tx.ClearCompleted(input.IDs)
			return e
		})
	case "delete_records":
		for _, id := range input.IDs {
			if err = r.Context().Err(); err != nil {
				break
			}
			if e := s.removeOneTaskRecord(r.Context(), id, deleteTaskOptions{DeleteFiles: input.DeleteFiles, ClearDedup: input.ClearDedup}); e != nil {
				failures[id] = redact.RedactString(e.Error())
			} else {
				affected++
			}
		}
	case "redownload_failed", "retry_failed":
		ids := input.IDs
		if len(ids) == 0 {
			ids, err = s.db.TaskIDsByStatus("failed", input.SourceID)
		}
		actName := "redownload"
		if input.Action == "retry_failed" {
			actName = "retry"
		}
		if err == nil {
			for _, id := range ids {
				if err = r.Context().Err(); err != nil {
					break
				}
				task, e := s.db.Task(id)
				if e != nil {
					failures[id] = redact.RedactString(e.Error())
					continue
				}
				if task.Status != "failed" {
					failures[id] = redact.RedactString(store.ErrStale.Error())
					continue
				}
				if e := s.changeTask(r.Context(), id, actName, taskOptions{}); e != nil {
					failures[id] = redact.RedactString(e.Error())
				} else {
					affected++
				}
			}
		}
	default:
		for _, id := range input.IDs {
			if err = r.Context().Err(); err != nil {
				break
			}
			if e := s.changeTask(r.Context(), id, input.Action, taskOptions{Immediate: input.Immediate, Strategy: input.Strategy}); e != nil {
				failures[id] = redact.RedactString(e.Error())
			} else {
				affected++
			}
		}
	}
	respond(w, M{"affected": affected, "errors": failures}, err)
}
