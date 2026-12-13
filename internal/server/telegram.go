package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (s *Server) registerTelegram(m *http.ServeMux) {
	m.HandleFunc("GET /api/telegram/status", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		respond(w, s.telegramStatus(), nil)
	})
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
	proxy := ""
	hasAuth := false
	if s.proxy != "" {
		if u, e := url.Parse(s.proxy); e == nil {
			hasAuth = u.User != nil
			u.User = nil
			proxy = u.String()
		}
	}
	return M{"online": s.sessions != nil, "bound_telegram_user_id": id, "dual_session": s.dual, "download_online": s.downloadOnline, "error": s.sessionError, "proxy_url": proxy, "proxy_has_auth": hasAuth}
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
	s.mu.Lock()
	defer s.mu.Unlock()
	raw := *req.URL
	if req.KeepAuth {
		raw = mergeProxyAuth(raw, s.proxy)
	}
	if s.bindCancel != nil {
		s.bindCancel()
	}
	if e := SaveProxy(r.Context(), s.db, s.cfg.SecretKey, raw); e != nil {
		fail(w, 400, e)
		return
	}
	if e := s.setProxy(raw); e != nil {
		fail(w, 400, e)
		return
	}
	if s.sessions == nil && s.flow == nil {
		s.bind()
	}
	respond(w, s.telegramStatus(), nil)
}

func (s *Server) resolveProxyForTest(r *http.Request) (raw string, checkSession bool, online bool, err error) {
	var req proxyRequest
	if r.ContentLength != 0 {
		if e := decode(r, &req); e != nil {
			return "", false, false, e
		}
	}
	s.mu.RLock()
	existing := s.proxy
	raw = existing
	online = s.sessions != nil
	busy := s.flow != nil && req.CheckSession
	s.mu.RUnlock()
	if busy {
		return "", false, online, errBusy
	}
	if req.URL != nil {
		raw = *req.URL
		if req.KeepAuth {
			raw = mergeProxyAuth(raw, existing)
		}
	}
	if e := tdl.ValidateProxy(raw); e != nil {
		return "", false, online, e
	}
	return raw, req.CheckSession, online, nil
}

func (s *Server) testProxy(w http.ResponseWriter, r *http.Request) {
	raw, checkSession, online, err := s.resolveProxyForTest(r)
	if err != nil {
		if errors.Is(err, errBusy) {
			fail(w, 409, err)
		} else {
			fail(w, 400, err)
		}
		return
	}
	// 默认走极速端到端探测（不阻塞下载/扫描锁、不启动 tdl 子进程），按需再校验 RPC 会话。
	if !checkSession && s.api.Mode() == "tdl" {
		res := tdl.QuickTest(r.Context(), raw)
		res.RPCOK = online && res.DCOK && raw == s.currentProxy()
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
		fail(w, 409, errors.New("已有代理测速正在进行，请稍候"))
		return
	}
	defer s.speedMu.Unlock()
	raw, _, _, err := s.resolveProxyForTest(r)
	if err != nil {
		fail(w, 400, err)
		return
	}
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

func (s *Server) dialogs(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		s.mu.RLock()
		defer s.mu.RUnlock()
		ss := s.sessions
		if ss == nil {
			fail(w, 409, engine.ErrOffline)
			return
		}
		e := ss.Control(r.Context(), engine.Interactive, func(ctx context.Context, api engine.TelegramEngine, ns string) error {
			ds, e := api.ListDialogs(ctx, ns)
			if e != nil {
				return e
			}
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
						continue
					}
					if e = tx.SaveDialog(d); e != nil {
						return e
					}
				}
				return tx.SaveDialog(savedDialog(ss.UserID()))
			})
		})
		if e != nil {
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
