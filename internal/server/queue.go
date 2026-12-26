package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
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
	m.HandleFunc("GET /api/tasks/{id}/cover", s.taskCover)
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
	if n, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && n >= 0 && n <= 500000000 {
		offset = n
	}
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
	groupBy, groupKey := strings.TrimSpace(q.Get("group_by")), strings.TrimSpace(q.Get("group_key"))
	if groupBy != "" && !validGroupBy(groupBy) {
		fail(w, 400, errors.New("不支持的分组维度"))
		return
	}
	if groupBy == "" {
		groupKey = ""
	}
	items, total, err := s.db.TaskPageGrouped(q.Get("scope"), q.Get("status"), source, strings.TrimSpace(q.Get("q")), groupBy, groupKey, limit, offset)
	type taskView struct {
		store.Task
		Destination taskDestination `json:"destination"`
	}
	views := make([]taskView, 0, len(items))
	var cfg drive.Config
	var configErr error
	loaded := false
	for _, item := range items {
		if !loaded && item.FinalPath == "" && item.Status != "completed" && item.Status != "cancelled" {
			cfg, configErr = s.driveService().Load()
			loaded = true
		}
		views = append(views, taskView{item, destinationForTask(item, cfg, configErr)})
	}
	respond(w, M{"items": views, "total": total}, err)
}

type taskDestination struct {
	Path     string `json:"path,omitempty"`
	Provider string `json:"provider,omitempty"`
	Account  string `json:"account,omitempty"`
	Issue    string `json:"issue,omitempty"`
}

// 已归档任务只认实际地址。直传重试沿用原绑定，不能按当前订阅分配推断历史。
func destinationForTask(t store.Task, cfg drive.Config, configErr error) taskDestination {
	if t.FinalPath != "" || t.Status == "completed" {
		return taskDestination{Path: t.FinalPath}
	}
	if t.Status == "cancelled" {
		return taskDestination{Issue: "任务已取消，未保存文件"}
	}
	if configErr != nil {
		return taskDestination{Issue: "无法读取网盘配置"}
	}
	id := ""
	if t.BoundDriveID != nil {
		id = *t.BoundDriveID
		if id == "" {
			return taskDestination{Issue: "网盘任务绑定无效"}
		}
		if id == drive.LocalDestination {
			if t.IntendedFinalPath != "" {
				return taskDestination{Path: t.IntendedFinalPath}
			}
			id = ""
		}
	} else if t.IntendedFinalPath != "" {
		return taskDestination{Path: t.IntendedFinalPath}
	} else if t.Status != "downloading" && t.Status != "moving" {
		var err error
		id, err = cfg.SourceDestination(t.SourceID)
		if err != nil {
			return taskDestination{Issue: "订阅的网盘账号配置冲突"}
		}
	}
	if id == "" {
		return taskDestination{Path: t.EffectiveTargetDir(store.Source{TargetDir: t.SourceTargetDir})}
	}
	for _, account := range cfg.Accounts {
		if account.ID == id {
			dest := taskDestination{Provider: account.Provider, Account: account.Email}
			if account.Provider == drive.ProviderGoogle {
				dest.Path = account.FolderURL()
			}
			return dest
		}
	}
	return taskDestination{Issue: "原直传网盘账号已断开，请恢复授权"}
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

type ownershipConflictError struct {
	message string
}

func (e ownershipConflictError) Error() string { return e.message }

func (s *Server) removeOneTaskRecord(ctx context.Context, id int64, opts deleteTaskOptions) (media.RemoveResult, error) {
	var res media.RemoveResult
	a, err := s.db.Task(id)
	if err != nil {
		return res, err
	}
	if a.Status != "completed" && a.Status != "cancelled" && a.Status != "failed" {
		return res, errors.New("仅允许删除已完成、已取消或已失败的任务记录")
	}
	if opts.DeleteFiles && a.FinalPath != "" {
		if a.SupersededByTaskID != nil {
			return res, ownershipConflictError{
				message: fmt.Sprintf("该历史记录已被任务 #%d 替换，不能删除当前有效归档文件；若仅清理历史记录请取消勾选删除本地文件", *a.SupersededByTaskID),
			}
		}
		ownerID, err := s.db.ActiveOwnerForPath(a.FinalPath, a.ID)
		if err != nil {
			return res, err
		}
		if ownerID > 0 {
			return res, ownershipConflictError{
				message: fmt.Sprintf("该路径当前归属于任务 #%d，已阻止删除本地文件", ownerID),
			}
		}
		src, err := s.db.Source(a.SourceID)
		if err != nil {
			return res, err
		}
		res, err = media.RemoveTaskFiles(a, src, s.cfg.AllowedRoots)
		if err != nil {
			return res, err
		}
		if len(res.Warnings) > 0 {
			_ = s.db.Write(ctx, func(tx *store.Tx) error {
				return tx.Audit(store.AuditLog{
					Level:    "warn",
					Category: "media",
					TaskID:   &a.ID,
					Message:  strings.Join(res.Warnings, "；"),
				})
			})
		}
	}
	var deletedAssetID int64
	if opts.DeleteFiles && a.FinalPath != "" {
		if asset, e := s.db.AssetByPath(a.AccountID, a.FinalPath); e == nil {
			deletedAssetID = asset.ID
		}
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if deletedAssetID > 0 {
			_ = tx.CancelPendingRepairs(deletedAssetID, "manual_delete")
			_ = tx.MarkAssetState(deletedAssetID, "trashed", "", 0, 0, 0, 0)
		}
		if opts.ClearDedup {
			if err := tx.DeleteDownloadedByMsg(a.AccountID, a.PeerKey, a.MsgID); err != nil {
				return err
			}
			_ = tx.DeleteRetentionExclusion(a.AccountID, a.PeerKey, a.MsgID)
		} else if opts.DeleteFiles {
			if err := tx.UpsertRetentionExclusion(store.RetentionExclusion{
				AccountID: a.AccountID,
				PeerKey:   a.PeerKey,
				MsgID:     a.MsgID,
				Reason:    "manual_delete",
			}); err != nil {
				return err
			}
		}
		return tx.DeleteTask(id)
	})
	return res, err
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
	res, err := s.removeOneTaskRecord(r.Context(), id, opts)
	if err != nil {
		var conflict ownershipConflictError
		if errors.As(err, &conflict) {
			failCode(w, 409, "file_superseded", conflict.Error())
			return
		}
		fail(w, 400, err)
		return
	}
	if counts, e := s.db.TaskCounts(); e == nil {
		s.hub.broadcast("task_status", M{"counts": counts})
	}
	out := M{"ok": true}
	if len(res.Warnings) > 0 {
		out["warnings"] = res.Warnings
	}
	respond(w, out, nil)
}

type taskOptions struct {
	Immediate   bool   `json:"immediate"`
	Priority    *int64 `json:"priority"`
	Strategy    string `json:"strategy"`
	Destination string `json:"destination"`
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
	case "destination":
		return s.setTaskDestination(ctx, id, strings.TrimSpace(opts.Destination))
	case "regenerate-media":
		a, err := s.db.Task(id)
		if err != nil {
			return err
		}
		if _, err = config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots); err != nil {
			return err
		}
		return s.dl.Assets.RegenerateAssets(ctx, id)
	case "refresh-media":
		a, err := s.db.Task(id)
		if err != nil {
			return err
		}
		if a.Status != "completed" {
			return store.ErrStale
		}
		return s.enqueueImmediateMediaRefresh(ctx, a)
	default:
		return errors.New("不支持的任务操作")
	}
}

func (s *Server) setTaskDestination(ctx context.Context, id int64, dest string) error {
	if dest == "" {
		return errors.New("请指定下载目标（local、auto 或网盘账号编号）")
	}
	if dest != drive.LocalDestination && dest != "auto" {
		cfg, err := s.driveService().Load()
		if err != nil {
			return err
		}
		found := false
		for _, acc := range cfg.Accounts {
			if acc.ID == dest {
				found = true
				break
			}
		}
		if !found {
			return errors.New("所选网盘账号不存在或已移除")
		}
	}
	if err := s.db.Write(ctx, func(tx *store.Tx) error {
		a, err := tx.Task(id)
		if err != nil {
			return err
		}
		switch a.Status {
		case "pending":
		case "paused", "failed":
			if a.DownloadedBytes > 0 || a.IntendedFinalPath != "" || a.DownloadVerifiedAt != nil {
				return errors.New("已产生下载进度的任务无法直接切换目标，请重新下载或等待完成")
			}
		default:
			return errors.New("仅等待中或未开始传输的任务可切换下载目标")
		}
		if dest == "auto" {
			return tx.DeleteSetting(drive.BindingKey(id))
		}
		return tx.SaveSetting(store.Setting{Key: drive.BindingKey(id), Value: dest})
	}); err != nil {
		return err
	}
	s.hub.broadcast("task_status", M{"task_id": id})
	return nil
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
		Destination string  `json:"destination"`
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
	case "pause", "resume", "cancel", "retry", "redownload", "delete_records", "destination":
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
	succeededIDs := make([]int64, 0)
	failures := map[int64]string{}
	failedList := make([]M, 0)
	warnings := map[int64][]string{}
	recordFail := func(id int64, msg string) {
		redacted := redact.RedactString(msg)
		failures[id] = redacted
		failedList = append(failedList, M{"id": id, "message": redacted})
	}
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
			res, e := s.removeOneTaskRecord(r.Context(), id, deleteTaskOptions{DeleteFiles: input.DeleteFiles, ClearDedup: input.ClearDedup})
			if e != nil {
				recordFail(id, e.Error())
			} else {
				affected++
				succeededIDs = append(succeededIDs, id)
				if len(res.Warnings) > 0 {
					warnings[id] = res.Warnings
				}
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
					recordFail(id, e.Error())
					continue
				}
				if task.Status != "failed" {
					recordFail(id, store.ErrStale.Error())
					continue
				}
				if e := s.changeTask(r.Context(), id, actName, taskOptions{}); e != nil {
					recordFail(id, e.Error())
				} else {
					affected++
					succeededIDs = append(succeededIDs, id)
				}
			}
		}
	default:
		for _, id := range input.IDs {
			if err = r.Context().Err(); err != nil {
				break
			}
			if e := s.changeTask(r.Context(), id, input.Action, taskOptions{Immediate: input.Immediate, Strategy: input.Strategy, Destination: input.Destination}); e != nil {
				recordFail(id, e.Error())
			} else {
				affected++
				succeededIDs = append(succeededIDs, id)
			}
		}
	}
	out := M{"affected": affected, "succeeded_ids": succeededIDs, "errors": failures, "failed": failedList}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	respond(w, out, err)
}
