package server

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Settings struct {
	Limit          int                       `json:"limit"`
	Threads        int                       `json:"threads"`
	DefaultTarget  string                    `json:"default_target"`
	MediaMode      string                    `json:"media_mode"`
	NamingTemplate string                    `json:"naming_template"`
	Rule           ruleengine.Rule           `json:"rule"`
	Categories     ruleengine.CategoryConfig `json:"categories"`
	MinFreeMB      uint64                    `json:"min_free_mb"`
	FFmpegPath     string                    `json:"ffmpeg_path"`
	FrameAncestors []string                  `json:"frame_ancestors"`
}

func SaveProxy(ctx context.Context, db *store.Store, key []byte, raw string) error {
	if e := tdl.ValidateProxy(raw); e != nil {
		return e
	}
	b, e := config.Encrypt(key, []byte(raw))
	if e != nil {
		return e
	}
	return db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: "proxy_url", Encrypted: true, Value: base64.StdEncoding.EncodeToString(b)})
	})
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
	s.settings = Settings{Limit: 2, Threads: 4, Rule: ruleengine.DefaultRule(), Categories: ruleengine.DefaultCategoryConfig(), DefaultTarget: s.cfg.DefaultTarget, MediaMode: "tvshow", MinFreeMB: 2048, FrameAncestors: []string{}}
	for _, key := range []string{"web_settings", "dual_session_enabled", "proxy_url"} {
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
		case "dual_session_enabled":
			s.dual = row.Value == "true"
		case "proxy_url":
			if !row.Encrypted {
				return errors.New("禁止加载未加密的代理配置")
			}
			b, e := base64.StdEncoding.DecodeString(row.Value)
			if e != nil {
				return e
			}
			raw, e := config.Decrypt(s.cfg.SecretKey, b)
			if e != nil {
				return e
			}
			e = s.setProxy(string(raw))
			clear(raw)
			if e != nil {
				return e
			}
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
	b, e := cmd.Output()
	if e != nil {
		return ""
	}
	f := strings.Fields(string(b))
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
	if v.Limit < 1 || v.Limit > 32 || v.Threads < 1 || v.Threads > 64 || v.MinFreeMB > 1<<40 {
		fail(w, 400, errors.New("并发应为 1–32，线程应为 1–64，磁盘预留值不能超出范围"))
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
	if v.DefaultTarget != "" {
		p, e := config.ValidateAllowedPath(v.DefaultTarget, s.cfg.AllowedRoots)
		if e == nil {
			e = config.ProbeWritable(p, s.cfg.AllowedRoots)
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

func (s *Server) reorgArchive(w http.ResponseWriter, r *http.Request) {
	if !s.reorgMu.TryLock() {
		fail(w, 409, errors.New("已有归档整理任务正在进行，请稍候"))
		return
	}
	defer s.reorgMu.Unlock()
	var req struct {
		DryRun bool `json:"dry_run"`
	}
	if r.ContentLength != 0 {
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
	}
	s.mu.RLock()
	cats := s.settings.Categories
	s.mu.RUnlock()
	res, err := media.Reorg(r.Context(), s.db, cats, req.DryRun, nil)
	if err != nil {
		fail(w, 500, err)
		return
	}
	respond(w, res, nil)
}
