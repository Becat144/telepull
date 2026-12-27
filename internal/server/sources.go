package server

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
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
	Lag           int64                    `json:"actual_poll_lag_sec"`
	Rules         json.RawMessage          `json:"filter_rules"`
	Routing       ruleengine.RoutingConfig `json:"routing"`
	ContextTag    *store.ContextTagState   `json:"context_tag,omitempty"`
	InitialScanID int64                    `json:"initial_scan_id,omitempty"`
	Scope         ruleengine.SourceScope   `json:"scope"`
	AdPolicy      ruleengine.AdPolicy      `json:"ad_policy"`
	Health        *store.SourceHealth      `json:"health,omitempty"`
}

func (s *Server) sourceView(a store.Source) sourceView {
	rules := json.RawMessage(a.FilterRulesJSON)
	if len(rules) == 0 {
		rules = json.RawMessage("{}")
	}
	routing, err := ruleengine.ParseSourceRouting(a.RoutingRulesJSON)
	if err != nil {
		routing = ruleengine.DefaultRoutingConfig()
	}
	var ctxTag *store.ContextTagState
	if a.ContextTagJSON != "" {
		var parsed store.ContextTagState
		if json.Unmarshal([]byte(a.ContextTagJSON), &parsed) == nil && len(parsed.Tags) > 0 {
			ctxTag = &parsed
		}
	}
	scope := ruleengine.SourceScope{}
	if strings.TrimSpace(a.ScopeJSON) != "" {
		_ = json.Unmarshal([]byte(a.ScopeJSON), &scope)
	}
	adPolicy := ruleengine.DefaultAdPolicy()
	if strings.TrimSpace(a.AdPolicyJSON) != "" && a.AdPolicyJSON != "{}" {
		_ = json.Unmarshal([]byte(a.AdPolicyJSON), &adPolicy)
	}
	var health *store.SourceHealth
	if h, err := s.db.SourceHealthForView(a.ID); err == nil {
		health = &h
	}
	return sourceView{Source: a, Lag: s.poller.ActualPollLagSec(a.ID), Rules: rules, Routing: routing, ContextTag: ctxTag, Scope: scope, AdPolicy: adPolicy, Health: health}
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
	PeerKey         string                    `json:"peer_key"`
	Title           *string                   `json:"title"`
	Enabled         *bool                     `json:"enabled"`
	AutoWatch       *bool                     `json:"auto_watch"`
	PollIntervalSec *int64                    `json:"poll_interval_sec"`
	TargetDir       *string                   `json:"target_dir"`
	MediaMode       *string                   `json:"media_mode"`
	NamingTemplate  *string                   `json:"naming_template"`
	Rules           json.RawMessage           `json:"filter_rules"`
	Routing         *ruleengine.RoutingConfig `json:"routing"`
	InitialSyncMode string                    `json:"initial_sync_mode"`
	InitialRecent   int64                     `json:"initial_recent"`
	Scope           *ruleengine.SourceScope   `json:"scope"`
	AdPolicy        *ruleengine.AdPolicy      `json:"ad_policy"`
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
	if in.Routing != nil {
		norm := in.Routing.Normalize()
		b, err := json.Marshal(norm)
		if err != nil {
			fail(w, 400, errors.New("订阅路由规则序列化失败"))
			return
		}
		a.RoutingRulesJSON = string(b)
	}
	if in.Scope != nil {
		if err := validateSourceScope(*in.Scope); err != nil {
			fail(w, 400, err)
			return
		}
		b, err := json.Marshal(in.Scope)
		if err != nil {
			fail(w, 400, errors.New("订阅范围序列化失败"))
			return
		}
		a.ScopeJSON = string(b)
	}
	if in.AdPolicy != nil {
		policy, err := normalizeAdPolicy(*in.AdPolicy)
		if err != nil {
			fail(w, 400, err)
			return
		}
		b, err := json.Marshal(policy)
		if err != nil {
			fail(w, 400, errors.New("广告策略序列化失败"))
			return
		}
		a.AdPolicyJSON = string(b)
	}
	a.IsSystem = false
	if err = s.validateSource(&a); err != nil {
		fail(w, 400, err)
		return
	}
	if r.Method == "POST" {
		if in.InitialSyncMode != "" && in.InitialSyncMode != "from_now" && in.InitialSyncMode != "recent_n" {
			fail(w, 400, errors.New("首次同步方式无效"))
			return
		}
		if in.InitialSyncMode == "recent_n" && (in.InitialRecent < 0 || in.InitialRecent > 5000) {
			fail(w, 400, errors.New("首次补扫条数应在 1 至 5000 之间"))
			return
		}
	}
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		current, e := tx.SourceByPeer(a.AccountID, a.PeerKey)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if a.ID == 0 && e == nil && !current.Deleted && !current.IsSystem {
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
	view := s.sourceView(a)
	if err == nil && r.Method == "POST" && in.InitialSyncMode == "recent_n" && s.sessions != nil && s.scanner != nil {
		recent := in.InitialRecent
		if recent <= 0 {
			recent = 50
		}
		if scanID, scanErr := s.scanner.StartScan(r.Context(), scanner.Request{SourceID: a.ID, Mode: "recent_n", Recent: recent}); scanErr == nil {
			view.InitialScanID = scanID
			if j, e := s.db.ScanJob(scanID); e == nil {
				s.scanEvent(j)
			}
		} else {
			s.audit("scan", scanErr)
		}
	}
	respond(w, view, err)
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
	roots := s.allowedRoots()
	if strings.TrimSpace(a.RoutingRulesJSON) != "" {
		rc, err := ruleengine.ParseSourceRouting(a.RoutingRulesJSON)
		if err != nil {
			return err
		}
		for i := range rc.Rules {
			if td := rc.Rules[i].Target.TargetDir; td != "" {
				realTD, err := config.ValidateAllowedPath(td, roots)
				if err == nil {
					err = s.probeWritable(realTD, roots)
				}
				if err != nil {
					return err
				}
				rc.Rules[i].Target.TargetDir = realTD
			}
		}
		if b, err := json.Marshal(rc); err == nil {
			a.RoutingRulesJSON = string(b)
		}
	}
	real, err := config.ValidateAllowedPath(a.TargetDir, roots)
	if err != nil {
		return err
	}
	a.TargetDir = real
	return s.probeWritable(real, roots)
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
	// 通过根句柄逐级创建/打开频道目录，拒绝任何符号链接替换，杜绝海报写入跳出授权根。
	roots := s.allowedRoots()
	dir, err := s.mkdirAllAllowed(filepath.Join(src.TargetDir, title), 0755)
	if err != nil {
		return "", err
	}
	h, err := s.openAllowedDir(dir, roots)
	if err != nil {
		return "", err
	}
	defer h.Close()
	// 通过已打开句柄核对 poster.jpg 不是重解析点/链接（Lstat 仅作辅助）
	if fi, lerr := os.Lstat(filepath.Join(dir, "poster.jpg")); lerr == nil && (!fi.Mode().IsRegular() || fi.Mode()&os.ModeSymlink != 0) {
		return "", errors.New("海报路径不可用")
	} else if lerr != nil && !errors.Is(lerr, os.ErrNotExist) {
		return "", errors.New("海报路径不可用")
	}
	return dir, nil
}

func (s *Server) recentSourceMessages(r *http.Request, src store.Source, sample int) ([]engine.Message, error) {
	if s.sessions == nil {
		return nil, engine.ErrOffline
	}
	if sample <= 0 {
		sample = 200
	}
	if sample > 1000 {
		sample = 1000
	}
	latest, err := poller.Latest(r.Context(), s.sessions, engine.Interactive, src)
	if err != nil || latest <= 0 {
		return nil, err
	}
	lo := max(1, latest-int64(sample)+1)
	msgs, err := poller.Window(r.Context(), s.sessions, engine.Interactive, src, lo, latest)
	if err != nil {
		return nil, err
	}
	s.lastRPCAt.Store(time.Now().Unix())
	return msgs, nil
}

func (s *Server) discoverSourceTags(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PeerKey    string `json:"peer_key"`
		SampleSize int    `json:"sample_size"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	var src store.Source
	if rawID := r.PathValue("id"); rawID != "" && rawID != "0" {
		id, ok := queueID(w, r)
		if !ok {
			return
		}
		var err error
		src, err = s.db.Source(id)
		if err != nil || src.Deleted {
			fail(w, 404, errors.New("订阅源不存在"))
			return
		}
	} else if req.PeerKey != "" {
		if s.sessions == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		d, err := s.db.Dialog(req.PeerKey)
		if err != nil {
			fail(w, 404, errors.New("未找到该对话缓存"))
			return
		}
		src = store.Source{AccountID: s.sessions.UserID(), PeerKey: d.PeerKey, PeerType: d.PeerType, RawPeerID: d.RawPeerID, TDLChatArg: d.TDLChatArg, Title: d.Title}
	} else {
		fail(w, 400, errors.New("请指定订阅编号或 peer_key"))
		return
	}
	msgs, err := s.recentSourceMessages(r, src, req.SampleSize)
	if err != nil {
		fail(w, 400, err)
		return
	}
	raw := make([]ruleengine.RawMessage, len(msgs))
	for i, m := range msgs {
		raw[i] = m.RawMessage
	}
	tags := ruleengine.DiscoverTags(raw, 40)
	respond(w, M{"scanned": len(msgs), "tags": tags}, nil)
}

type previewBucket struct {
	Category    string   `json:"category"`
	TargetDir   string   `json:"target_dir"`
	Count       int      `json:"count"`
	Bytes       int64    `json:"bytes"`
	SamplePaths []string `json:"sample_paths,omitempty"`
}

func (s *Server) previewSourceRouting(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PeerKey        string                    `json:"peer_key"`
		Title          string                    `json:"title"`
		TargetDir      string                    `json:"target_dir"`
		MediaMode      string                    `json:"media_mode"`
		NamingTemplate string                    `json:"naming_template"`
		SampleSize     int                       `json:"sample_size"`
		FilterRules    json.RawMessage           `json:"filter_rules"`
		Routing        *ruleengine.RoutingConfig `json:"routing"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, 400, err)
			return
		}
	}
	var src store.Source
	if rawID := r.PathValue("id"); rawID != "" && rawID != "0" {
		id, ok := queueID(w, r)
		if !ok {
			return
		}
		var err error
		src, err = s.db.Source(id)
		if err != nil || src.Deleted {
			fail(w, 404, errors.New("订阅源不存在"))
			return
		}
	} else if req.PeerKey != "" {
		if s.sessions == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		d, err := s.db.Dialog(req.PeerKey)
		if err != nil {
			fail(w, 404, errors.New("未找到该对话缓存"))
			return
		}
		src = store.Source{
			AccountID:      s.sessions.UserID(),
			PeerKey:        d.PeerKey,
			PeerType:       d.PeerType,
			RawPeerID:      d.RawPeerID,
			TDLChatArg:     d.TDLChatArg,
			Title:          d.Title,
			TargetDir:      s.settings.DefaultTarget,
			MediaMode:      s.settings.MediaMode,
			NamingTemplate: s.settings.NamingTemplate,
		}
	} else {
		fail(w, 400, errors.New("请指定订阅编号或 peer_key"))
		return
	}
	if req.Title != "" {
		src.Title = strings.TrimSpace(req.Title)
	}
	if req.TargetDir != "" {
		src.TargetDir = strings.TrimSpace(req.TargetDir)
	}
	if req.MediaMode != "" {
		src.MediaMode = strings.TrimSpace(req.MediaMode)
	}
	if req.NamingTemplate != "" {
		src.NamingTemplate = strings.TrimSpace(req.NamingTemplate)
	}
	ruleBytes := []byte(src.FilterRulesJSON)
	if len(req.FilterRules) > 0 {
		ruleBytes = req.FilterRules
	}
	rule, err := s.settings.Rule.WithOverrides(ruleBytes)
	if err != nil {
		fail(w, 400, errors.New("过滤规则无效"))
		return
	}
	srcRoute, err := ruleengine.ParseSourceRouting(src.RoutingRulesJSON)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if req.Routing != nil {
		srcRoute = req.Routing.Normalize()
		if err := srcRoute.Validate(); err != nil {
			fail(w, 400, err)
			return
		}
	}
	sample := req.SampleSize
	if sample <= 0 {
		sample = 100
	}
	if sample > 500 {
		sample = 500
	}
	msgs, err := s.recentSourceMessages(r, src, sample)
	if err != nil {
		fail(w, 400, err)
		return
	}
	globalRoute := s.effectiveGlobalRouting()
	eff := ruleengine.EffectiveRouting(srcRoute, globalRoute)

	// 模拟 MediaGroup 合集归并 + 路由求值，生成落盘分类统计与真实路径示例。
	skipped := map[ruleengine.SkipReason]int64{}
	bucketsMap := map[string]*previewBucket{}
	var matched int64
	var totalBytes int64
	var samplePaths []string
	ep := 1

	flushGroup := func(group []engine.Message, ctxTags []string) {
		raw := make([]ruleengine.RawMessage, len(group))
		for i, m := range group {
			raw[i] = m.RawMessage
		}
		for _, v := range ruleengine.EvaluateGroup(raw, rule) {
			if v.SkipReason != "" {
				skipped[v.SkipReason]++
				continue
			}
			dec := ruleengine.EvaluateRouting(v.RawMessage, ctxTags, eff)
			if dec.SkipReason != "" {
				skipped[dec.SkipReason]++
				continue
			}
			matched++
			totalBytes += v.Size
			td := firstStr(dec.Primary.TargetDir, src.TargetDir)
			cat := dec.Primary.CategorySubdir
			mode := firstStr(dec.Primary.MediaMode, src.MediaMode)
			tpl := firstStr(dec.Primary.NamingTemplate, src.NamingTemplate)
			p, renderErr := ruleengine.RenderTargetPath(ruleengine.PathOptions{
				TargetDir:  td,
				Channel:    firstStr(src.Title, "频道"),
				Category:   cat,
				Mode:       firstStr(mode, "tvshow"),
				Template:   tpl,
				EpisodeNum: ep,
				Message:    v,
			})
			ep++
			catLabel := cat
			if catLabel == "" {
				catLabel = "（频道根目录）"
			}
			key := td + "::" + catLabel
			b := bucketsMap[key]
			if b == nil {
				b = &previewBucket{Category: catLabel, TargetDir: td}
				bucketsMap[key] = b
			}
			b.Count++
			b.Bytes += v.Size
			if renderErr == nil {
				slashPath := filepath.ToSlash(p)
				if len(b.SamplePaths) < 2 {
					b.SamplePaths = append(b.SamplePaths, slashPath)
				}
				if len(samplePaths) < 6 {
					samplePaths = append(samplePaths, slashPath)
				}
			}
		}
	}

	slices.SortFunc(msgs, func(a, b engine.Message) int { return cmp.Compare(a.MsgID, b.MsgID) })
	var tail []engine.Message
	var simCtx store.ContextTagState
	for _, m := range msgs {
		if len(tail) > 0 && m.GroupedID != tail[len(tail)-1].GroupedID {
			var active []string
			if eff.SavedContextTag.Enabled && src.PeerType == "saved" && len(simCtx.Tags) > 0 && tail[0].Date >= simCtx.AnchorDate && tail[0].Date <= simCtx.ExpiresAt {
				active = simCtx.Tags
			}
			flushGroup(tail, active)
			tail = nil
		}
		if eff.SavedContextTag.Enabled && src.PeerType == "saved" && m.GroupedID == 0 {
			if tags, isReset, ok := ruleengine.IsPureTagTextMessage(m.RawMessage, eff.SavedContextTag.ResetTags); ok {
				if isReset {
					simCtx = store.ContextTagState{}
				} else {
					simCtx = store.ContextTagState{Tags: tags, AnchorMsgID: m.MsgID, AnchorDate: m.Date, ExpiresAt: m.Date + int64(eff.SavedContextTag.TTLMinutes)*60}
				}
			}
		}
		tail = append(tail, m)
		if m.GroupedID == 0 {
			var active []string
			if eff.SavedContextTag.Enabled && src.PeerType == "saved" && len(simCtx.Tags) > 0 && m.Date >= simCtx.AnchorDate && m.Date <= simCtx.ExpiresAt {
				active = simCtx.Tags
			}
			flushGroup(tail, active)
			tail = nil
		}
	}
	if len(tail) > 0 {
		var active []string
		if eff.SavedContextTag.Enabled && src.PeerType == "saved" && len(simCtx.Tags) > 0 && tail[0].Date >= simCtx.AnchorDate && tail[0].Date <= simCtx.ExpiresAt {
			active = simCtx.Tags
		}
		flushGroup(tail, active)
	}
	buckets := make([]previewBucket, 0, len(bucketsMap))
	for _, b := range bucketsMap {
		buckets = append(buckets, *b)
	}
	slices.SortFunc(buckets, func(a, b previewBucket) int { return cmp.Compare(b.Count, a.Count) })
	respond(w, M{
		"scanned":      len(msgs),
		"matched":      matched,
		"bytes":        totalBytes,
		"skipped":      skipped,
		"buckets":      buckets,
		"sample_paths": samplePaths,
	}, nil)
}
