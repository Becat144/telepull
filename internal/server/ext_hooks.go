package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// registerExtRoutes 挂载 50 项功能升级的共用接口，Wave 2 各批次在各自文件注册。
func (s *Server) registerExtRoutes(private, queue *http.ServeMux) {
	queue.HandleFunc("GET /api/jobs", s.listJobs)
	queue.HandleFunc("GET /api/jobs/{id}", s.getJob)
	queue.HandleFunc("POST /api/jobs/{id}/cancel", s.cancelJob)
	s.registerWave2A(private, queue)
	s.registerWave2A2(private, queue)
	s.registerWave2B(private, queue)
	s.registerWave2B2(private, queue)
	s.registerWave2C(private, queue)
	s.registerWave2D(private, queue)
}

// extAccountID 从当前会话取账号归属，忽略客户端伪造的账号字段。
func (s *Server) extAccountID() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.sessions == nil {
		return 0
	}
	return s.sessions.UserID()
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	limit, offset := pagination(r)
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	switch state {
	case "", "pending", "running", "completed", "failed", "cancelled":
	default:
		fail(w, 400, errors.New("作业状态无效"))
		return
	}
	items, total, err := s.db.ListJobs(s.extAccountID(), state, strings.TrimSpace(q.Get("kind")), limit, offset)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.Job{}
	}
	respond(w, M{"items": items, "total": total}, nil)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.db.GetJob(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) || err == nil && job.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("作业不存在"))
		return
	}
	respond(w, job, err)
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.db.GetJob(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) || err == nil && job.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("作业不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	job, err = s.db.CancelJob(r.Context(), job.ID)
	if errors.Is(err, store.ErrJobTerminal) {
		fail(w, 409, errors.New("作业已结束，无法取消"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true, "job": job}, nil)
}
