package server

import (
	"net/http"
	"path/filepath"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type volumeInfo struct {
	Path    string `json:"path"`
	Free    uint64 `json:"free"`
	Total   uint64 `json:"total"`
	Warning bool   `json:"warning"`
}

func (s *Server) volumes() []volumeInfo {
	dirs := append([]string{}, s.cfg.AllowedRoots...)
	dirs = append(dirs, filepath.Join(s.cfg.PkgVar, "tmp"))
	seen := map[string]bool{}
	var out []volumeInfo
	for _, p := range dirs {
		id, free, total, e := capacity(p)
		if e == nil && seen[id] {
			continue
		}
		if e == nil {
			seen[id] = true
		}
		out = append(out, volumeInfo{p, free, total, e != nil || free <= s.settings.MinFreeMB<<20})
	}
	return out
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	counts, e := s.db.TaskCounts()
	if e != nil {
		fail(w, 500, e)
		return
	}
	recent, e := s.db.RecentTasks()
	if e != nil {
		fail(w, 500, e)
		return
	}
	sources, e := s.db.Sources()
	if e != nil {
		fail(w, 500, e)
		return
	}
	items := make([]M, 0, len(sources))
	for _, a := range sources {
		items = append(items, M{"id": a.ID, "title": a.Title, "enabled": a.Enabled, "auto_watch": a.AutoWatch, "poll_interval_sec": a.PollIntervalSec, "last_polled_at": a.LastPolledAt, "actual_poll_lag_sec": s.poller.ActualPollLagSec(a.ID)})
	}
	allSources, _ := s.db.AllSources()
	sourceTitles := make(map[int64]string, len(allSources))
	for _, a := range allSources {
		sourceTitles[a.ID] = a.Title
	}
	var flood int64
	if s.sessions != nil {
		if until := s.sessions.BackoffUntil(); until.After(time.Now()) {
			flood = until.Unix()
		}
	}
	pausing := false
	if s.dl != nil {
		pausing = s.dl.PausingAfterCurrent()
	}
	paused, e := s.db.DiskPaused()
	volumes := s.volumes()
	targetWritable := s.settings.DefaultTarget != "" && config.ProbeWritable(s.settings.DefaultTarget, s.cfg.AllowedRoots) == nil
	// Wave 2A：调度生效策略、队列预估与智能并发摘要。
	scheduleEffective, schedErr := s.db.EffectiveSchedule(time.Now(), s.paused.Load())
	if schedErr != nil {
		fail(w, 500, schedErr)
		return
	}
	queueEstimate, estErr := s.db.QueueEstimate(time.Now())
	if estErr != nil {
		fail(w, 500, estErr)
		return
	}
	adaptive, adaptErr := s.db.Adaptive()
	if adaptErr != nil {
		fail(w, 500, adaptErr)
		return
	}
	claimPaused, _ := s.db.ClaimPaused()
	respond(w, M{
		"version": Version, "engine_mode": s.api.Mode(), "engine_ready": s.version != "",
		"tdl_version": s.version, "ffmpeg_version": s.ffmpeg, "telegram": s.telegramStatus(),
		"counts": counts, "speed_bps": s.speed.Load(), "volumes": volumes, "recent": recent,
		"storage": s.storage.snapshot(volumes, s.settings.MinFreeMB<<20),
		"sources": items, "source_titles": sourceTitles, "flood_until": flood, "disk_paused": paused,
		"download_paused": s.paused.Load(), "download_pausing": pausing, "download_resume_at": s.resumeAt.Load(),
		"schedule_effective": scheduleEffective, "queue_estimate": queueEstimate,
		"adaptive_concurrency": adaptive, "claim_paused": claimPaused,
		"effective_limit": s.effectiveConcurrencyLocked(scheduleEffective, adaptive),
		"onboarding": M{
			"proxy_ok":           s.proxyReady(),
			"telegram_online":    s.sessions != nil,
			"target_dir":         s.settings.DefaultTarget,
			"target_writable":    targetWritable,
			"has_completed_task": counts["completed"] > 0,
		},
		"components": s.healthComponentsLocked(),
	}, e)
}

// effectiveConcurrencyLocked 展示下一批次的实际并发上限（用户、时段与自适应的最小值）。
func (s *Server) effectiveConcurrencyLocked(sched store.EffectiveSchedule, adaptive store.AdaptiveView) int {
	limit := s.settings.Limit
	if sched.EffectiveLimit > 0 && sched.EffectiveLimit < limit {
		limit = sched.EffectiveLimit
	}
	if adaptive.Enabled && adaptive.CurrentLimit > 0 && adaptive.CurrentLimit < limit {
		limit = adaptive.CurrentLimit
	}
	return max(limit, 1)
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	limit, offset := pagination(r)
	q := r.URL.Query().Get("q")
	export := r.URL.Path == "/api/logs/export"
	if export {
		limit, offset, q = -1, 0, ""
	}
	rows, total, e := s.db.SearchAudit(q, limit, offset)
	if e != nil {
		fail(w, 500, e)
		return
	}
	data := M{"items": rows, "total": total}
	if export {
		w.Header().Set("Content-Disposition", `attachment; filename="tg-fnos-dl-diagnostics.json"`)
		data["version"] = Version
		data["engine_mode"] = s.api.Mode()
		data["engine_version"] = s.version
		data["generated_at"] = time.Now().UTC().Format(time.RFC3339)
		data["counts"], e = s.db.TaskCounts()
	}
	respond(w, redact.RedactMap(data), e)
}
