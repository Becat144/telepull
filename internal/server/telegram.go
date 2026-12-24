package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const profileSettingKey = "telegram_profile_json"

type storedProfile struct {
	UserID        int64  `json:"user_id"`
	DisplayName   string `json:"display_name"`
	Username      string `json:"username"`
	ManualPremium *bool  `json:"manual_premium,omitempty"`
	AutoPremium   *bool  `json:"auto_premium,omitempty"`
	PrimaryDC     int    `json:"primary_dc"`
	UpdatedAt     int64  `json:"updated_at"`
}

func dcRegionHint(dc int) string {
	switch dc {
	case 1, 3:
		return "DC" + strconv.Itoa(dc) + " · 美洲（推荐美国东海岸节点）"
	case 2, 4:
		return "DC" + strconv.Itoa(dc) + " · 欧洲（推荐荷兰/欧洲节点）"
	case 5:
		return "DC5 · 亚太（推荐新加坡节点，亚洲延迟最低）"
	default:
		return "待识别（下载首个视频后自动识别媒体所在数据中心）"
	}
}

func (s *Server) readStoredProfile(boundID int64) storedProfile {
	row, err := s.db.Setting(profileSettingKey)
	if err != nil || row.Value == "" {
		return storedProfile{UserID: boundID}
	}
	var p storedProfile
	if json.Unmarshal([]byte(row.Value), &p) != nil || (boundID > 0 && p.UserID != 0 && p.UserID != boundID) {
		return storedProfile{UserID: boundID}
	}
	if p.UserID == 0 {
		p.UserID = boundID
	}
	return p
}

func (s *Server) writeStoredProfile(ctx context.Context, p storedProfile) error {
	p.UpdatedAt = time.Now().Unix()
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: profileSettingKey, Value: string(b)})
	})
}

func (s *Server) recordAccountProbe(info engine.AccountInfo) {
	if info.UserID <= 0 {
		return
	}
	p := s.readStoredProfile(info.UserID)
	p.UserID = info.UserID
	if info.DisplayName != "" {
		p.DisplayName = info.DisplayName
	}
	if info.Username != "" {
		p.Username = info.Username
	}
	if info.IsPremium != nil {
		p.AutoPremium = info.IsPremium
	}
	if info.PrimaryDC >= 1 && info.PrimaryDC <= 5 {
		p.PrimaryDC = info.PrimaryDC
	}
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	_ = s.writeStoredProfile(ctx, p)
}

func (s *Server) registerTelegram(m *http.ServeMux) {
	m.HandleFunc("GET /api/telegram/status", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		respond(w, s.telegramStatus(), nil)
	})
	m.HandleFunc("POST /api/telegram/profile/refresh", s.refreshProfile)
	m.HandleFunc("PUT /api/telegram/profile/premium", s.updatePremiumProfile)
	m.HandleFunc("PUT /api/telegram/proxy", s.saveProxy)
	m.HandleFunc("POST /api/telegram/proxy/test", s.testProxy)
	m.HandleFunc("POST /api/telegram/proxy/speed", s.speedProxy)
	for _, mode := range []string{"qr", "code", "desktop"} {
		m.HandleFunc("POST /api/telegram/login/"+mode, func(w http.ResponseWriter, r *http.Request) { s.startLogin(w, r, mode) })
	}
	m.HandleFunc("POST /api/telegram/login/input", s.loginInput)
	m.HandleFunc("POST /api/telegram/login/cancel", s.loginInput)
	m.HandleFunc("POST /api/telegram/logout", s.changeSession)
	m.HandleFunc("PUT /api/telegram/dual-session", s.changeSession)
	m.HandleFunc("GET /api/telegram/dialogs", s.dialogs)
	m.HandleFunc("POST /api/telegram/dialogs/refresh", s.dialogs)
}

func (s *Server) telegramStatus() M {
	row, _ := s.db.Setting("bound_telegram_user_id")
	id, _ := strconv.ParseInt(row.Value, 10, 64)
	if id == 0 && s.sessions != nil {
		id = s.sessions.UserID()
	}
	proxyStr := ""
	hasAuth := false
	proxyMode := string(s.proxyProf.Mode)
	proxyState := ""
	if s.proxyMgr != nil {
		st := s.proxyMgr.Status()
		proxyMode = string(st.Mode)
		proxyState = string(st.State)
	}
	if proxyMode == "" {
		proxyMode = string(proxy.ModeDirect)
	}
	if proxyMode == string(proxy.ModeExternal) && s.proxy != "" {
		if u, e := url.Parse(s.proxy); e == nil {
			hasAuth = u.User != nil
			u.User = nil
			proxyStr = u.String()
		}
	}
	prof := s.readStoredProfile(id)
	if s.sessions != nil {
		acc := s.sessions.Account()
		if prof.DisplayName == "" && acc.DisplayName != "" {
			prof.DisplayName = acc.DisplayName
		}
		if prof.Username == "" && acc.Username != "" {
			prof.Username = acc.Username
		}
		if acc.IsPremium != nil {
			prof.AutoPremium = acc.IsPremium
		}
		if prof.PrimaryDC == 0 && acc.PrimaryDC > 0 {
			prof.PrimaryDC = acc.PrimaryDC
		}
	}
	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	stats, _ := s.db.AccountTrafficStats(id, todayStart)
	dc := stats.PrimaryDC
	if dc == 0 {
		dc = prof.PrimaryDC
	}
	isPremium := false
	premiumSource := "unknown"
	if prof.AutoPremium != nil {
		isPremium = *prof.AutoPremium
		premiumSource = "auto"
	} else if prof.ManualPremium != nil {
		isPremium = *prof.ManualPremium
		premiumSource = "manual"
	}
	var floodUntil int64
	if s.sessions != nil {
		if u := s.sessions.BackoffUntil(); u.After(now) {
			floodUntil = u.Unix()
		}
	}
	return M{
		"online":                 s.sessions != nil,
		"bound_telegram_user_id": id,
		"dual_session":           s.dual,
		"download_online":        s.downloadOnline,
		"error":                  s.sessionError,
		"proxy_url":              proxyStr,
		"proxy_has_auth":         hasAuth,
		"proxy_mode":             proxyMode,
		"proxy_state":            proxyState,
		"profile": M{
			"display_name":   prof.DisplayName,
			"username":       prof.Username,
			"is_premium":     isPremium,
			"premium_source": premiumSource,
			"primary_dc":     dc,
			"dc_region":      dcRegionHint(dc),
			"last_rpc_at":    s.lastRPCAt.Load(),
		},
		"stats": M{
			"today_files":   stats.TodayFiles,
			"today_bytes":   stats.TodayBytes,
			"total_files":   stats.TotalFiles,
			"total_bytes":   stats.TotalBytes,
			"dialogs_count": stats.DialogsCount,
			"flood_until":   floodUntil,
		},
	}
}

type proxyRequest struct {
	URL          *string `json:"proxy_url"`
	KeepAuth     bool    `json:"keep_auth"`
	CheckSession bool    `json:"check_session"`
}

func mergeProxyAuth(raw, existing string) string {
	if raw == "" || existing == "" {
		return raw
	}
	nu, e1 := url.Parse(raw)
	ou, e2 := url.Parse(existing)
	if e1 != nil || e2 != nil || nu.User != nil || ou.User == nil {
		return raw
	}
	nu.User = ou.User
	return nu.String()
}

func (s *Server) saveProxy(w http.ResponseWriter, r *http.Request) {
	var req proxyRequest
	if decode(r, &req) != nil || req.URL == nil {
		fail(w, 400, errors.New("请提供代理地址或传入空字符串关闭代理"))
		return
	}
	s.proxyOpMu.Lock()
	defer s.proxyOpMu.Unlock()

	s.mu.Lock()
	curProf := s.proxyProf
	curCat := s.proxyCat
	if s.bindCancel != nil {
		s.bindCancel()
	}
	s.mu.Unlock()

	nextProf, err := proxy.ApplyLegacyProxyUpdate(curProf, *req.URL, req.KeepAuth)
	if err != nil {
		failProxyError(w, err)
		return
	}
	persist := func(p proxy.Profile, c proxy.Catalog) error {
		return proxy.SaveState(r.Context(), s.db, s.cfg.SecretKey, p, c)
	}
	if s.proxyMgr != nil {
		if err := s.proxyMgr.Apply(r.Context(), nextProf, curCat, persist); err != nil {
			failProxyError(w, err)
			return
		}
	} else if err := persist(nextProf, curCat); err != nil {
		failProxyError(w, err)
		return
	}

	s.mu.Lock()
	s.proxyProf = nextProf
	if nextProf.Mode == proxy.ModeExternal {
		_ = s.setProxy(nextProf.ExternalURL)
	} else {
		_ = s.setProxy("")
	}
	if s.sessions == nil && s.flow == nil {
		if s.api.Mode() == "tdl" {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.bindAsync()
			}()
		} else {
			s.bind()
		}
	}
	status := s.telegramStatus()
	s.mu.Unlock()
	respond(w, status, nil)
}

func (s *Server) resolveProxyForTest(r *http.Request) (raw string, release func(), checkSession bool, online bool, err error) {
	release = func() {}
	var req proxyRequest
	if r.ContentLength != 0 {
		if e := decode(r, &req); e != nil {
			return "", release, false, false, e
		}
	}
	s.mu.RLock()
	existing := s.proxy
	mode := s.proxyProf.Mode
	online = s.sessions != nil
	busy := s.flow != nil && req.CheckSession
	s.mu.RUnlock()
	if busy {
		return "", release, false, online, errBusy
	}
	if req.URL != nil {
		raw = *req.URL
		if req.KeepAuth {
			raw = mergeProxyAuth(raw, existing)
		}
		if e := tdl.ValidateProxy(raw); e != nil {
			return "", release, false, online, e
		}
		return raw, release, req.CheckSession, online, nil
	}
	if s.proxyMgr != nil && mode == proxy.ModeBuiltin {
		lease, lErr := s.proxyMgr.Acquire(r.Context())
		if lErr != nil {
			return "", release, false, online, lErr
		}
		if lease == nil {
			return "", release, false, online, proxy.ErrProxyUnavailable
		}
		rel := lease.Release
		if rel == nil {
			rel = func() {}
		}
		return lease.URL, rel, req.CheckSession, online, nil
	}
	raw = existing
	if e := tdl.ValidateProxy(raw); e != nil {
		return "", release, false, online, e
	}
	return raw, release, req.CheckSession, online, nil
}

func (s *Server) testProxy(w http.ResponseWriter, r *http.Request) {
	raw, release, checkSession, online, err := s.resolveProxyForTest(r)
	if err != nil {
		if errors.Is(err, errBusy) {
			fail(w, 409, err)
		} else {
			failProxyError(w, err)
		}
		return
	}
	defer release()
	// 默认走极速端到端探测（不阻塞下载/扫描锁、不启动 tdl 子进程），按需再校验 RPC 会话。
	if !checkSession && s.api.Mode() == "tdl" {
		res := tdl.QuickTest(r.Context(), raw)
		res.RPCOK = online && res.DCOK && (s.proxyProf.Mode == proxy.ModeBuiltin || raw == s.currentProxy())
		respond(w, res, nil)
		return
	}
	var result engine.ProxyTestResult
	test := func(ctx context.Context, api engine.TelegramEngine, ns string) error {
		var e error
		result, e = api.TestProxy(ctx, raw, ns)
		return e
	}
	s.mu.RLock()
	sessions := s.sessions
	s.mu.RUnlock()
	var e error
	if sessions != nil {
		e = sessions.Control(r.Context(), engine.Interactive, test)
	} else {
		e = s.offline.Do(r.Context(), engine.Interactive, func(ctx context.Context) error { return test(ctx, s.api, "control") })
	}
	data := M{"direct": raw == "", "proxy_ok": raw != "" && result.ProxyOK, "dc_ok": result.DCOK, "rpc_ok": result.RPCOK, "rtt_ms": result.RTT.Milliseconds()}
	if e != nil {
		data["error"] = redact.RedactString(e.Error())
	}
	respond(w, data, nil)
}

func (s *Server) currentProxy() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.proxy
}

func (s *Server) speedProxy(w http.ResponseWriter, r *http.Request) {
	if !s.speedMu.TryLock() {
		failCode(w, 409, proxy.CodeSwitchBusy, "已有代理测速正在进行，请稍候")
		return
	}
	defer s.speedMu.Unlock()
	raw, release, _, _, err := s.resolveProxyForTest(r)
	if err != nil {
		failProxyError(w, err)
		return
	}
	defer release()
	if s.api.Mode() != "tdl" {
		respond(w, tdl.SpeedTestResult{Direct: raw == "", ProxyOK: raw != "", DCOK: true, RTTMS: 42, Bytes: 5 << 20, DurationMS: 1000, SpeedBPS: 5 << 20, Endpoint: "mock"}, nil)
		return
	}
	respond(w, tdl.SpeedTest(r.Context(), raw), nil)
}

func (s *Server) changeSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled   *bool  `json:"enabled"`
		Namespace string `json:"namespace"`
	}
	if r.ContentLength != 0 {
		if e := decode(r, &req); e != nil {
			fail(w, 400, e)
			return
		}
	}
	if req.Namespace == "" {
		req.Namespace = "control"
	}
	if req.Namespace != "control" && req.Namespace != "download" {
		fail(w, 400, errors.New("命名空间无效"))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flow != nil {
		fail(w, 409, errBusy)
		return
	}
	dual := s.dual
	var e error
	if r.URL.Path == "/api/telegram/logout" {
		s.stopWorkers()
		e = s.api.Logout(r.Context(), req.Namespace)
		if req.Namespace == "download" {
			dual = false
		}
	} else {
		if req.Enabled == nil {
			fail(w, 400, errors.New("缺少双会话开关"))
			return
		}
		s.stopWorkers()
		dual = *req.Enabled
		// 验证候选会话失败时保留原有模式，不让错误的第二账号冻结主账号。
		if dual {
			_, e = engine.NewSessions(r.Context(), s.api, true)
		}
	}
	if e == nil {
		e = s.db.Write(r.Context(), func(tx *store.Tx) error {
			return tx.SaveSetting(store.Setting{Key: "dual_session_enabled", Value: strconv.FormatBool(dual)})
		})
		if e == nil {
			s.dual = dual
		}
	}
	boundErr := s.bind()
	if e == nil && dual && req.Enabled != nil {
		e = boundErr
	}
	respond(w, s.telegramStatus(), e)
}

func (s *Server) refreshDialogsAndProfile(ctx context.Context, ss *engine.Sessions) error {
	var selfDialog *store.Dialog
	err := ss.Control(ctx, engine.Interactive, func(ctx context.Context, api engine.TelegramEngine, ns string) error {
		ds, e := api.ListDialogs(ctx, ns)
		if e != nil {
			return e
		}
		s.lastRPCAt.Store(time.Now().Unix())
		return s.db.Write(ctx, func(tx *store.Tx) error {
			old, e := tx.Dialogs()
			if e != nil {
				return e
			}
			for _, d := range old {
				if e = tx.DeleteDialog(d.PeerKey); e != nil {
					return e
				}
			}
			for _, d := range ds {
				if d.PeerType == "user" && d.RawPeerID == ss.UserID() {
					copySelf := d
					selfDialog = &copySelf
					continue
				}
				if e = tx.SaveDialog(d); e != nil {
					return e
				}
			}
			return tx.SaveDialog(savedDialog(ss.UserID()))
		})
	})
	if err == nil && selfDialog != nil {
		p := s.readStoredProfile(ss.UserID())
		p.UserID = ss.UserID()
		if selfDialog.Title != "" {
			p.DisplayName = selfDialog.Title
		}
		p.Username = selfDialog.Username
		_ = s.writeStoredProfile(ctx, p)
	}
	return err
}

func (s *Server) refreshProfile(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	ss := s.sessions
	s.mu.RUnlock()
	if ss == nil {
		fail(w, 409, engine.ErrOffline)
		return
	}
	if err := s.refreshDialogsAndProfile(r.Context(), ss); err != nil {
		fail(w, 400, err)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	respond(w, s.telegramStatus(), nil)
}

func (s *Server) updatePremiumProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsPremium *bool  `json:"is_premium"`
		Preset    string `json:"preset"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	row, _ := s.db.Setting("bound_telegram_user_id")
	id, _ := strconv.ParseInt(row.Value, 10, 64)
	if id == 0 && s.sessions != nil {
		id = s.sessions.UserID()
	}
	p := s.readStoredProfile(id)
	if req.IsPremium != nil {
		val := *req.IsPremium
		p.ManualPremium = &val
		if err := s.writeStoredProfile(r.Context(), p); err != nil {
			fail(w, 500, err)
			return
		}
	}
	if req.Preset != "" {
		var limit, threads int
		switch req.Preset {
		case "steady":
			limit, threads = 2, 4
		case "balanced":
			limit, threads = 2, 8
		case "premium":
			limit, threads = 4, 12
		default:
			fail(w, 400, errors.New("性能档位无效，仅支持 steady、balanced 或 premium"))
			return
		}
		next := s.settings
		next.Limit, next.Threads = limit, threads
		b, err := json.Marshal(next)
		if err == nil {
			err = s.db.Write(r.Context(), func(tx *store.Tx) error {
				return tx.SaveSetting(store.Setting{Key: "web_settings", Value: string(b)})
			})
		}
		if err != nil {
			fail(w, 500, err)
			return
		}
		s.settings = next
		if s.sessions != nil {
			s.reloadDL = true
		} else if s.dl != nil {
			s.dl = s.newDownloader()
		}
	}
	if _, err := s.db.Setting("bound_telegram_user_id"); errors.Is(err, sql.ErrNoRows) && id == 0 {
		// 未绑定账号时仍然允许预设保存
	}
	respond(w, M{"telegram": s.telegramStatus(), "limit": s.settings.Limit, "threads": s.settings.Threads}, nil)
}

func (s *Server) dialogs(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		s.mu.RLock()
		ss := s.sessions
		s.mu.RUnlock()
		if ss == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		if e := s.refreshDialogsAndProfile(r.Context(), ss); e != nil {
			fail(w, 400, e)
			return
		}
	}
	limit, offset := pagination(r)
	items, total, e := s.db.SearchDialogs(r.URL.Query().Get("q"), limit, offset)
	respond(w, M{"items": items, "total": total}, e)
}

func pagination(r *http.Request) (int, int) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if size < 1 {
		size = 50
	}
	size = min(size, 500)
	return size, (min(max(1, page), 1000000) - 1) * size
}
