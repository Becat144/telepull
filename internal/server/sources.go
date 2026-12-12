package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func validateArchive(mode, template string, rule ruleengine.Rule) error {
	if rule.MinSizeMB < 0 || rule.MaxSizeMB < 0 || rule.MinDurationSec < 0 || rule.MaxDurationSec < 0 || rule.MinHeight < 0 ||
		rule.MaxSizeMB > 0 && rule.MinSizeMB > rule.MaxSizeMB || rule.MaxDurationSec > 0 && rule.MinDurationSec > rule.MaxDurationSec {
		return errors.New("过滤条件不能为负数，下限不能超过已设置的上限")
	}
	if _, err := rule.WithOverrides(nil); err != nil {
		return errors.New("排除正则表达式无效")
	}
	_, err := ruleengine.RenderTargetPath(ruleengine.PathOptions{Channel: "频道", Mode: mode, Template: template, EpisodeNum: 1})
	return err
}

type sourceView struct {
	store.Source
	Lag   int64           `json:"actual_poll_lag_sec"`
	Rules json.RawMessage `json:"filter_rules"`
}

func (s *Server) sourceView(a store.Source) sourceView {
	rules := json.RawMessage(a.FilterRulesJSON)
	if len(rules) == 0 {
		rules = json.RawMessage("{}")
	}
	return sourceView{a, s.poller.ActualPollLagSec(a.ID), rules}
}

func (s *Server) listSources(w http.ResponseWriter, r *http.Request) {
	sources, err := s.db.Sources()
	items := make([]sourceView, 0, len(sources))
	for _, a := range sources {
		items = append(items, s.sourceView(a))
	}
	respond(w, M{"items": items, "total": len(items)}, err)
}

type sourceInput struct {
	PeerKey         string          `json:"peer_key"`
	Title           *string         `json:"title"`
	Enabled         *bool           `json:"enabled"`
	AutoWatch       *bool           `json:"auto_watch"`
	PollIntervalSec *int64          `json:"poll_interval_sec"`
	TargetDir       *string         `json:"target_dir"`
	MediaMode       *string         `json:"media_mode"`
	NamingTemplate  *string         `json:"naming_template"`
	Rules           json.RawMessage `json:"filter_rules"`
}

func (s *Server) saveSource(w http.ResponseWriter, r *http.Request) {
	var in sourceInput
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	var a store.Source
	var err error
	if r.Method == "POST" {
		if s.sessions == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		d, e := s.db.Dialog(in.PeerKey)
		if e != nil {
			fail(w, 400, errors.New("请从已刷新的对话列表选择订阅源"))
			return
		}
		a = store.Source{AccountID: s.sessions.UserID(), PeerKey: d.PeerKey, PeerType: d.PeerType, RawPeerID: d.RawPeerID, TDLChatArg: d.TDLChatArg,
			Title: d.Title, Username: d.Username, Enabled: true, AutoWatch: true, PollIntervalSec: 60, TargetDir: s.settings.DefaultTarget, MediaMode: s.settings.MediaMode, NamingTemplate: s.settings.NamingTemplate, FilterRulesJSON: "{}"}
	} else {
		id, ok := queueID(w, r)
		if !ok {
			return
		}
		a, err = s.db.Source(id)
		if err != nil || a.Deleted {
			fail(w, 404, errors.New("订阅源不存在"))
			return
		}
		if in.PeerKey != "" && in.PeerKey != a.PeerKey {
			fail(w, 400, errors.New("订阅源不能更换对话"))
			return
		}
	}
	if in.Title != nil {
		a.Title = strings.TrimSpace(*in.Title)
	}
	if in.Enabled != nil {
		a.Enabled = *in.Enabled
	}
	if in.AutoWatch != nil {
		a.AutoWatch = *in.AutoWatch
	}
	if in.PollIntervalSec != nil {
		a.PollIntervalSec = *in.PollIntervalSec
	}
	if in.MediaMode != nil {
		a.MediaMode = *in.MediaMode
	}
	if in.NamingTemplate != nil {
		a.NamingTemplate = *in.NamingTemplate
	}
	if in.TargetDir != nil {
		a.TargetDir = *in.TargetDir
	}
	if in.Rules != nil {
		a.FilterRulesJSON = string(in.Rules)
	}
	if err = s.validateSource(&a); err != nil {
		fail(w, 400, err)
		return
	}
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		current, e := tx.SourceByPeer(a.AccountID, a.PeerKey)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if a.ID == 0 && e == nil && !current.Deleted {
			return errors.New("已订阅该对话")
		}
		if a.ID != 0 && (a.ID != current.ID || current.Deleted) {
			return store.ErrStale
		}
		if a.ID != 0 && (a.TargetDir != current.TargetDir || a.MediaMode != current.MediaMode) {
			busy, err := tx.Archiving(a.ID)
			if err != nil {
				return err
			}
			if busy {
				return errors.New("下载或归档期间不能切换目标目录或布局")
			}
		}
		return tx.SaveSource(&a)
	})
	if err != nil {
		fail(w, 409, err)
		return
	}
	s.poller.ReloadSources()
	a, err = s.db.Source(a.ID)
	respond(w, s.sourceView(a), err)
}

func (s *Server) validateSource(a *store.Source) error {
	if a.PollIntervalSec < 60 || a.PollIntervalSec > 3600 {
		return errors.New("轮询间隔应在 60 至 3600 秒之间")
	}
	if _, err := ruleengine.ChannelName(a.Title); err != nil {
		return err
	}
	rules := strings.TrimSpace(a.FilterRulesJSON)
	if rules == "" {
		rules = "{}"
	}
	d := json.NewDecoder(strings.NewReader(rules))
	d.DisallowUnknownFields()
	if !strings.HasPrefix(rules, "{") || d.Decode(new(ruleengine.Rule)) != nil {
		return errors.New("来源过滤规则无效")
	}
	rule, err := s.settings.Rule.WithOverrides([]byte(rules))
	if err != nil {
		return errors.New("来源过滤规则无效")
	}
	if err = validateArchive(a.MediaMode, a.NamingTemplate, rule); err != nil {
		return err
	}
	real, err := config.ValidateAllowedPath(a.TargetDir, s.cfg.AllowedRoots)
	if err != nil {
		return err
	}
	a.TargetDir = real
	return config.ProbeWritable(real, s.cfg.AllowedRoots)
}

func (s *Server) removeSource(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.RemoveSource(id) })
	if err != nil {
		fail(w, 409, err)
		return
	}
	s.poller.ReloadSources()
	respond(w, nil, nil)
}

func (s *Server) pollSource(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	if s.sessions == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	src, err := s.db.Source(id)
	if err != nil || src.Deleted || !src.Enabled {
		fail(w, 409, errors.New("该订阅源不存在或已禁用"))
		return
	}
	respond(w, nil, s.poller.TriggerNow(r.Context(), id))
}

func (s *Server) uploadPoster(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	src, err := s.db.Source(id)
	if err != nil || src.Deleted {
		fail(w, 404, errors.New("订阅源不存在"))
		return
	}
	const limit = 5 << 20
	r.Body = http.MaxBytesReader(w, r.Body, limit+(64<<10))
	file, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, errors.New("请上传不超过 5 MiB 的海报文件"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		fail(w, 413, errors.New("海报不能超过 5 MiB"))
		return
	}
	info, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || kind != "jpeg" && kind != "png" || info.Width > 8192 || info.Height > 8192 || int64(info.Width)*int64(info.Height) > 16000000 {
		fail(w, 400, errors.New("仅允许不超过 1600 万像素、单边不超过 8192 的 JPEG 或 PNG 图片"))
		return
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		fail(w, 400, errors.New("海报图片已损坏"))
		return
	}
	dir, err := s.posterDir(src)
	if err == nil {
		err = media.SaveChannelPoster(dir, img)
	}
	respond(w, nil, err)
}

func (s *Server) posterDir(src store.Source) (string, error) {
	title, err := ruleengine.ChannelName(src.Title)
	if err != nil {
		return "", err
	}
	root, err := config.ValidateAllowedPath(src.TargetDir, s.cfg.AllowedRoots)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, title)
	if err = os.Mkdir(dir, 0755); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	real, err := config.ValidateAllowedPath(dir, []string{root})
	if err != nil || real != dir {
		return "", errors.New("频道目录不允许使用符号链接")
	}
	if fi, err := os.Lstat(filepath.Join(dir, "poster.jpg")); err == nil && !fi.Mode().IsRegular() || err != nil && !os.IsNotExist(err) {
		return "", errors.New("海报路径不可用")
	}
	return dir, nil
}
