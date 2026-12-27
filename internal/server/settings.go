package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Settings struct {
	Limit           int                       `json:"limit"`
	Threads         int                       `json:"threads"`
	DefaultTarget   string                    `json:"default_target"`
	MediaMode       string                    `json:"media_mode"`
	NamingTemplate  string                    `json:"naming_template"`
	Rule            ruleengine.Rule           `json:"rule"`
	Categories      ruleengine.CategoryConfig `json:"categories"`
	Routing         ruleengine.RoutingConfig  `json:"routing"`
	MinFreeMB       uint64                    `json:"min_free_mb"`
	StallTimeoutSec int                       `json:"stall_timeout_sec"`
	LargeFileMB     int64                     `json:"large_file_mb"`
	FFmpegPath      string                    `json:"ffmpeg_path"`
	FrameAncestors  []string                  `json:"frame_ancestors"`
}

func (s *Server) effectiveGlobalRouting() ruleengine.RoutingConfig {
	r := s.settings.Routing.Normalize()
	if len(r.Rules) == 0 && r.FallbackMode == "none" && len(r.ExcludeTags) == 0 && r.TagIngestMode == "all" && s.settings.Categories.Enabled {
		return ruleengine.RoutingFromCategories(s.settings.Categories)
	}
	r.RoutingMode = "custom_only"
	return r
}

func SaveProxy(ctx context.Context, db *store.Store, key []byte, raw string) error {
	if e := tdl.ValidateProxy(raw); e != nil {
		return e
	}
	state, err := proxy.LoadState(db, key)
	if err != nil {
		state = proxy.StoredState{
			Profile: proxy.DefaultProfile(),
			Catalog: proxy.DefaultCatalog(),
		}
	}
	next := state.Profile
	if raw == "" {
		next.Mode = proxy.ModeDirect
		next.ExternalURL = ""
	} else {
		next.Mode = proxy.ModeExternal
		next.ExternalURL = raw
	}
	next.Revision++
	return proxy.SaveState(ctx, db, key, next, state.Catalog)
}

func (s *Server) setProxy(raw string) error {
	if a, ok := s.api.(interface{ SetProxy(string) error }); ok {
		if e := a.SetProxy(raw); e != nil {
			return e
		}
	}
	s.proxy = raw
	return nil
}

func (s *Server) frameHandler(v Settings) (http.Handler, error) {
	return auth.FrameAncestors(v.FrameAncestors, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }))
}

func (s *Server) loadSettings() error {
	s.settings = Settings{
		Limit:           2,
		Threads:         4,
		Rule:            ruleengine.DefaultRule(),
		Categories:      ruleengine.DefaultCategoryConfig(),
		Routing:         ruleengine.DefaultRoutingConfig(),
		DefaultTarget:   s.cfg.DefaultTarget,
		MediaMode:       "tvshow",
		MinFreeMB:       2048,
		StallTimeoutSec: 90,
		LargeFileMB:     300,
		FrameAncestors:  []string{},
	}
	for _, key := range []string{"web_settings", "dual_session_enabled", "download_paused", "download_resume_at"} {
		row, e := s.db.Setting(key)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return e
		}
		switch key {
		case "web_settings":
			if e = json.Unmarshal([]byte(row.Value), &s.settings); e != nil {
				return e
			}
			s.settings.Categories = s.settings.Categories.Normalize()
			s.settings.Routing = s.settings.Routing.Normalize()
			// 旧版分类迁移条件必须与 effectiveGlobalRouting 完全一致，
			// 否则仅配置了白名单/排除标签（无规则）的用户重启后会丢失过滤设置。
			if len(s.settings.Routing.Rules) == 0 && s.settings.Routing.FallbackMode == "none" &&
				len(s.settings.Routing.ExcludeTags) == 0 && s.settings.Routing.TagIngestMode == "all" && s.settings.Categories.Enabled {
				s.settings.Routing = ruleengine.RoutingFromCategories(s.settings.Categories)
			}
			if s.settings.StallTimeoutSec < 0 {
				s.settings.StallTimeoutSec = 90
			}
			if s.settings.LargeFileMB < 0 {
				s.settings.LargeFileMB = 300
			}
			roots := s.allowedRoots()
			if s.cfg.DefaultTarget != "" {
				if s.settings.DefaultTarget == "" {
					s.settings.DefaultTarget = s.cfg.DefaultTarget
				} else if _, err := config.ValidateAllowedPath(s.settings.DefaultTarget, roots); err != nil {
					s.settings.DefaultTarget = s.cfg.DefaultTarget
				} else if err := s.probeWritable(s.settings.DefaultTarget, roots); err != nil &&
					s.probeWritable(s.cfg.DefaultTarget, roots) == nil {
					s.settings.DefaultTarget = s.cfg.DefaultTarget
				}
			}
		case "dual_session_enabled":
			s.dual = row.Value == "true"
		case "download_paused":
			s.paused.Store(row.Value == "true")
		case "download_resume_at":
			if ts, err := strconv.ParseInt(row.Value, 10, 64); err == nil && ts > 0 {
				s.resumeAt.Store(ts)
			}
		}
	}
	if s.proxyMgr != nil {
		if s.proxyProf.Mode == proxy.ModeExternal {
			if e := s.setProxy(s.proxyProf.ExternalURL); e != nil {
				return e
			}
		} else {
			_ = s.setProxy("")
		}
	} else {
		state, e := proxy.LoadState(s.db, s.cfg.SecretKey)
		if e != nil {
			return e
		}
		s.proxyProf = state.Profile
		s.proxyCat = state.Catalog
		if state.Profile.Mode == proxy.ModeExternal {
			if e := s.setProxy(state.Profile.ExternalURL); e != nil {
				return e
			}
		} else {
			_ = s.setProxy("")
		}
	}
	h, e := s.frameHandler(s.settings)
	if e != nil {
		return e
	}
	s.frames.Store(h)
	return nil
}

func ffmpegVersion(ctx context.Context, path string) string {
	bin, e := config.DiscoverFFmpeg(path)
	if e != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-version")
	childproc.Configure(cmd)
	var output strings.Builder
	cmd.Stdout = &output
	if e := childproc.Run(cmd); e != nil {
		return ""
	}
	f := strings.Fields(output.String())
	if len(f) < 3 || f[0] != "ffmpeg" || f[1] != "version" {
		return ""
	}
	return f[2]
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	respond(w, s.settings, nil)
}

func (s *Server) validateGlobalRouting(r *ruleengine.RoutingConfig) error {
	norm := r.Normalize()
	norm.RoutingMode = "custom_only"
	if e := norm.Validate(); e != nil {
		return e
	}
	roots := s.allowedRoots()
	for i := range norm.Rules {
		if td := norm.Rules[i].Target.TargetDir; td != "" {
			real, err := config.ValidateAllowedPath(td, roots)
			if err == nil {
				err = s.probeWritable(real, roots)
			}
			if err != nil {
				return err
			}
			norm.Rules[i].Target.TargetDir = real
		}
	}
	*r = norm
	return nil
}

func (s *Server) applyGlobalRoutingLocked(ctx context.Context, routing ruleengine.RoutingConfig) error {
	b, _ := json.Marshal(s.settings)
	var v Settings
	if e := json.Unmarshal(b, &v); e != nil {
		return e
	}
	v.Routing = routing
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	if e := s.db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSetting(store.Setting{Key: "web_settings", Value: string(b)}) }); e != nil {
		return e
	}
	s.settings = v
	s.poller.Stop()
	s.configureSync()
	if s.sessions != nil {
		s.poller.Start(s.ctx)
		s.reloadDL = true
	} else {
		s.dl = s.newDownloader()
	}
	return nil
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// 解码到深拷贝，避免失败的部分更新修改正在运行的过滤器。
	b, _ := json.Marshal(s.settings)
	var v Settings
	if e := json.Unmarshal(b, &v); e != nil {
		fail(w, 500, e)
		return
	}
	if e := decode(r, &v); e != nil {
		fail(w, 400, e)
		return
	}
	if v.Limit < 1 || v.Limit > 32 || v.Threads < 1 || v.Threads > 64 || v.MinFreeMB > 1<<40 || v.StallTimeoutSec < 0 || v.StallTimeoutSec > 3600 || v.LargeFileMB < 0 || v.LargeFileMB > 102400 {
		fail(w, 400, errors.New("并发应为 1–32，线程应为 1–64，超时与体积参数不能超出范围"))
		return
	}
	if e := validateArchive(v.MediaMode, v.NamingTemplate, v.Rule); e != nil {
		fail(w, 400, e)
		return
	}
	v.Categories = v.Categories.Normalize()
	if e := v.Categories.Validate(); e != nil {
		fail(w, 400, e)
		return
	}
	if e := s.validateGlobalRouting(&v.Routing); e != nil {
		fail(w, 400, e)
		return
	}
	if v.DefaultTarget != "" {
		roots := s.allowedRoots()
		p, e := config.ValidateAllowedPath(v.DefaultTarget, roots)
		if e == nil {
			e = s.probeWritable(p, roots)
		}
		if e != nil {
			fail(w, 400, e)
			return
		}
		v.DefaultTarget = p
	}
	h, e := s.frameHandler(v)
	if e != nil {
		fail(w, 400, e)
		return
	}
	version := ffmpegVersion(r.Context(), v.FFmpegPath)
	if v.FFmpegPath != "" && version == "" {
		fail(w, 400, errors.New("ffmpeg 路径不可信或版本检查失败"))
		return
	}
	b, e = json.Marshal(v)
	if e == nil {
		e = s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.SaveSetting(store.Setting{Key: "web_settings", Value: string(b)}) })
	}
	if e != nil {
		fail(w, 500, e)
		return
	}
	s.settings = v
	s.frames.Store(h)
	s.ffmpeg = version
	s.poller.Stop()
	s.configureSync()
	if s.sessions != nil {
		s.poller.Start(s.ctx)
		s.reloadDL = true
	} else {
		s.dl = s.newDownloader()
	}
	respond(w, v, nil)
}

type reorgSourceDraft struct {
	Title          *string                   `json:"title"`
	TargetDir      *string                   `json:"target_dir"`
	MediaMode      *string                   `json:"media_mode"`
	NamingTemplate *string                   `json:"naming_template"`
	Routing        *ruleengine.RoutingConfig `json:"routing"`
}

func (s *Server) reorgArchive(w http.ResponseWriter, r *http.Request) {
	if !s.reorgMu.TryLock() {
		fail(w, 409, errors.New("已有归档整理任务正在进行，请稍候"))
		return
	}
	defer s.reorgMu.Unlock()
	var req struct {
		DryRun       bool                      `json:"dry_run"`
		SourceID     int64                     `json:"source_id"`
		PlanHash     string                    `json:"plan_hash"`
		ApplyDraft   bool                      `json:"apply_draft"`
		DraftRouting *ruleengine.RoutingConfig `json:"draft_routing"`
		DraftSource  *reorgSourceDraft         `json:"draft_source"`
	}
	if r.ContentLength != 0 {
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
	}
	if req.SourceID < 0 {
		fail(w, 400, errors.New("来源编号无效"))
		return
	}
	if req.DraftSource != nil && req.SourceID <= 0 {
		fail(w, 400, errors.New("使用订阅草稿试算时必须指定有效的订阅编号"))
		return
	}

	s.mu.RLock()
	routing := s.effectiveGlobalRouting()
	roots := s.allowedRoots()
	s.mu.RUnlock()

	var validatedGlobal ruleengine.RoutingConfig
	hasGlobalDraft := req.DraftRouting != nil
	if hasGlobalDraft {
		validatedGlobal = *req.DraftRouting
		if err := s.validateGlobalRouting(&validatedGlobal); err != nil {
			fail(w, 400, err)
			return
		}
		routing = validatedGlobal
	}

	var draftSrc store.Source
	var sourceOverride *media.SourceReorgOverride
	hasSourceDraft := req.DraftSource != nil
	if hasSourceDraft {
		cur, err := s.db.Source(req.SourceID)
		if err != nil || cur.Deleted {
			fail(w, 404, errors.New("订阅源不存在"))
			return
		}
		draftSrc = cur
		if req.DraftSource.Title != nil {
			draftSrc.Title = strings.TrimSpace(*req.DraftSource.Title)
		}
		if req.DraftSource.TargetDir != nil {
			draftSrc.TargetDir = *req.DraftSource.TargetDir
		}
		if req.DraftSource.MediaMode != nil {
			draftSrc.MediaMode = *req.DraftSource.MediaMode
		}
		if req.DraftSource.NamingTemplate != nil {
			draftSrc.NamingTemplate = *req.DraftSource.NamingTemplate
		}
		if req.DraftSource.Routing != nil {
			norm := req.DraftSource.Routing.Normalize()
			b, err := json.Marshal(norm)
			if err != nil {
				fail(w, 400, errors.New("订阅路由规则序列化失败"))
				return
			}
			draftSrc.RoutingRulesJSON = string(b)
		}
		if err := s.validateSource(&draftSrc); err != nil {
			fail(w, 400, err)
			return
		}
		sourceOverride = &media.SourceReorgOverride{
			SourceID:         draftSrc.ID,
			Title:            draftSrc.Title,
			TargetDir:        draftSrc.TargetDir,
			MediaMode:        draftSrc.MediaMode,
			NamingTemplate:   draftSrc.NamingTemplate,
			RoutingRulesJSON: draftSrc.RoutingRulesJSON,
		}
	}

	opts := media.ReorgOptions{
		SourceID:       req.SourceID,
		GlobalRouting:  routing,
		SourceOverride: sourceOverride,
		AllowedRoots:   roots,
		DryRun:         req.DryRun,
	}
	if req.DryRun {
		res, err := media.ReorgWithOptions(r.Context(), s.db, opts)
		if err != nil {
			fail(w, 500, err)
			return
		}
		respond(w, res, nil)
		return
	}

	// 执行前先按当前磁盘与规则快照校验 plan_hash，防止草稿落库后再因过期中止。
	if req.PlanHash != "" {
		checkOpts := opts
		checkOpts.DryRun = true
		check, err := media.ReorgWithOptions(r.Context(), s.db, checkOpts)
		if err != nil {
			fail(w, 500, err)
			return
		}
		if check.PlanHash != req.PlanHash {
			failCode(w, 409, "plan_stale", media.ErrReorgPlanStale.Error())
			return
		}
	}

	if req.ApplyDraft {
		if req.SourceID == 0 && hasGlobalDraft {
			s.mu.Lock()
			err := s.applyGlobalRoutingLocked(r.Context(), validatedGlobal)
			s.mu.Unlock()
			if err != nil {
				fail(w, 500, err)
				return
			}
		} else if req.SourceID > 0 && hasSourceDraft {
			if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
				return tx.SaveSource(&draftSrc)
			}); err != nil {
				fail(w, 500, err)
				return
			}
			s.poller.ReloadSources()
		}
	}

	execOpts := opts
	execOpts.DryRun = false
	execOpts.ExpectedPlanHash = req.PlanHash
	res, err := media.ReorgWithOptions(r.Context(), s.db, execOpts)
	if errors.Is(err, media.ErrReorgPlanStale) {
		failCode(w, 409, "plan_stale", err.Error())
		return
	}
	if err != nil {
		fail(w, 500, err)
		return
	}
	s.recordReorgAudit(r.Context(), req.SourceID, res)
	respond(w, res, nil)
}

func (s *Server) discoverArchiveTags(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SourceID int64 `json:"source_id"`
	}
	if r.ContentLength != 0 {
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
	}
	if req.SourceID < 0 {
		fail(w, 400, errors.New("来源编号无效"))
		return
	}
	tasks, err := s.db.CompletedTasksBySource(req.SourceID)
	if err != nil {
		fail(w, 500, err)
		return
	}
	raw := make([]ruleengine.RawMessage, 0, len(tasks))
	var taggedCount, untaggedCount int
	for _, a := range tasks {
		size := a.VerifiedSize
		if size <= 0 {
			size = a.FileSize
		}
		m := ruleengine.RawMessage{
			MsgID:       a.MsgID,
			Caption:     a.Caption,
			FileName:    a.FileName,
			Date:        a.MsgDate,
			Size:        size,
			DurationSec: a.DurationSec,
			Width:       int(a.Width),
			Height:      int(a.Height),
			MIMEType:    a.MIMEType,
			Video:       true,
		}
		if len(m.Hashtags()) > 0 {
			taggedCount++
		} else {
			untaggedCount++
		}
		raw = append(raw, m)
	}
	tags := ruleengine.DiscoverTags(raw, 60)
	if tags == nil {
		tags = []ruleengine.DiscoveredTag{}
	}
	respond(w, M{
		"scanned":  len(tasks),
		"tagged":   taggedCount,
		"untagged": untaggedCount,
		"tags":     tags,
	}, nil)
}

func (s *Server) recordReorgAudit(ctx context.Context, sourceID int64, res media.ReorgSummary) {
	scope := "全局"
	var srcPtr *int64
	if sourceID > 0 {
		scope = fmt.Sprintf("订阅 #%d", sourceID)
		srcPtr = &sourceID
		if src, err := s.db.Source(sourceID); err == nil && src.Title != "" {
			scope = fmt.Sprintf("订阅「%s」", src.Title)
		}
	}
	detail, _ := json.Marshal(map[string]any{
		"source_id":  sourceID,
		"total":      res.Total,
		"renamed":    res.Renamed,
		"refreshed":  res.Refreshed,
		"unchanged":  res.Unchanged,
		"skipped":    res.Skipped,
		"conflicts":  res.Conflicts,
		"truncated":  res.Truncated,
		"rule_stats": res.RuleStats,
		"items":      res.Items,
	})
	msg := fmt.Sprintf("%s已下载文件整理完成：共扫描 %d 项，移动 %d 项，刷新 %d 项，跳过 %d 项，冲突 %d 项",
		scope, res.Total, res.Renamed, res.Refreshed, res.Skipped, res.Conflicts)
	_ = s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.Audit(store.AuditLog{
			Level:      "info",
			Category:   "reorg",
			SourceID:   srcPtr,
			Message:    msg,
			DetailJSON: string(detail),
		})
	})
}
