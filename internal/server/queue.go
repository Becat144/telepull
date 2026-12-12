package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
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
	m.HandleFunc("GET /api/scans", s.listScans)
	m.HandleFunc("POST /api/scans", s.startScan)
	m.HandleFunc("POST /api/scans/preview", s.startScan)
	m.HandleFunc("POST /api/scans/{id}/{action}", s.controlScan)
	m.HandleFunc("GET /api/tasks", s.listTasks)
	m.HandleFunc("POST /api/tasks/batch", s.batchTasks)
	m.HandleFunc("POST /api/tasks/{id}/{action}", s.controlTask)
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
	items, total, err := s.db.TaskPage(q.Get("status"), source, limit, offset)
	if items == nil {
		items = []store.Task{}
	}
	respond(w, M{"items": items, "total": total}, err)
}

type taskOptions struct {
	Immediate bool   `json:"immediate"`
	Priority  *int64 `json:"priority"`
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

func (s *Server) batchTasks(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IDs       []int64 `json:"ids"`
		Action    string  `json:"action"`
		Immediate bool    `json:"immediate"`
	}
	if err := decode(r, &input); err != nil {
		fail(w, 400, err)
		return
	}
	switch input.Action {
	case "pause", "resume", "cancel", "retry":
		if len(input.IDs) == 0 {
			fail(w, 400, errors.New("请选择要操作的任务"))
			return
		}
	case "clear_completed":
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
	if input.Action == "clear_completed" {
		err = s.db.Write(r.Context(), func(tx *store.Tx) error {
			var e error
			affected, e = tx.ClearCompleted(input.IDs)
			return e
		})
	} else {
		for _, id := range input.IDs {
			if err = r.Context().Err(); err != nil {
				break
			}
			if e := s.changeTask(r.Context(), id, input.Action, taskOptions{Immediate: input.Immediate}); e != nil {
				failures[id] = redact.RedactString(e.Error())
			} else {
				affected++
			}
		}
	}
	respond(w, M{"affected": affected, "errors": failures}, err)
}
