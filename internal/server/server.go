// Package server 提供管理接口、会话隔离和内嵌管理台。
package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/downloader"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/notify"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

var Version = "2.5.6"

type mountedPrefixKey struct{}

func withMountedPrefix(ctx context.Context) context.Context {
	return context.WithValue(ctx, mountedPrefixKey{}, true)
}

func hasMountedPrefix(ctx context.Context) bool {
	ok, _ := ctx.Value(mountedPrefixKey{}).(bool)
	return ok
}

type M = map[string]any

type Server struct {
	profiles      profileRegistry
	child         bool
	driveAuth     driveAuthorization
	driveQuotas   driveQuotaCache
	cfg           config.Config
	db            *store.Store
	auth          *auth.Manager
	api           engine.TelegramEngine
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	handler       http.Handler
	frames        atomic.Value
	hub           hub
	speed         atomic.Int64
	paused        atomic.Bool
	pauseGraceful atomic.Bool
	resumeAt      atomic.Int64
	lastRPCAt     atomic.Int64
	notifier      *notify.Manager
	offline       engine.Scheduler
	recheck       chan *engine.Sessions
	// 每次切换账号先停用旧工作组，再创建绑定到新命名空间的调度器。
	mu                                   sync.RWMutex
	reorgMu, speedMu                     sync.Mutex
	settings                             Settings
	sessions                             *engine.Sessions
	poller                               *poller.Poller
	scanner                              *scanner.Scanner
	dl                                   *downloader.Downloader
	stop, bindCancel                     context.CancelFunc
	workers                              sync.WaitGroup
	dual, downloadOnline, reloadDL       bool
	proxy, version, ffmpeg, sessionError string
	proxyMgr                             *proxy.Manager
	proxyProf                            proxy.Profile
	proxyCat                             proxy.Catalog
	ownsProxy                            bool
	subFetcher                           *proxy.SubscriptionFetcher
	proxyOpMu                            sync.Mutex
	rebindMu                             sync.Mutex
	storage                              storageCache
	rebindAttempts                       int
	nextRebindAt                         time.Time
	flow                                 *loginFlow
	roots                                atomic.Pointer[rootsSnapshot]
	rootsMu                              sync.RWMutex
	desktopMu                            sync.RWMutex
	desktop                              DesktopBridge
	bootstrapMu                          sync.Mutex
	bootstrapTicket                      string
	bootstrapExpires                     time.Time
	// extState 供 Wave 2A/2B/2C 挂载各自运行时服务，避免并发修改本文件。
	extState     sync.Map
	setupTokenMu sync.Mutex
	setupToken   string
}

func New(parent context.Context, c config.Config, db *store.Store, api engine.TelegramEngine) (*Server, error) {
	return NewWithProxy(parent, c, db, api, nil, proxy.Profile{}, proxy.Catalog{})
}

func NewWithProxy(parent context.Context, c config.Config, db *store.Store, api engine.TelegramEngine, mgr *proxy.Manager, prof proxy.Profile, cat proxy.Catalog) (*Server, error) {
	if err := db.InitDownloadGroup(); err != nil {
		return nil, err
	}
	s, err := newRuntime(parent, c, db, api, mgr, prof, cat, nil)
	if err != nil {
		return nil, err
	}
	if err = s.restoreProfiles(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func newRuntime(parent context.Context, c config.Config, db *store.Store, api engine.TelegramEngine, mgr *proxy.Manager, prof proxy.Profile, cat proxy.Catalog, admin *auth.Manager) (*Server, error) {
	var e error
	child := admin != nil
	if !child {
		admin, e = auth.New(db, c.SecretKey)
		if e != nil {
			return nil, e
		}
	}
	ctx, cancel := context.WithCancel(parent)
	ownsProxy := false
	if mgr == nil {
		state, err := proxy.LoadState(db, c.SecretKey)
		if err != nil {
			cancel()
			return nil, err
		}
		prof = state.Profile
		cat = state.Catalog
		singBoxBin, _ := config.DiscoverSingBox(c.SingBoxBin)
		mgr = proxy.NewManager(prof, cat, proxy.ManagerConfig{
			Core: &proxy.SingBoxCore{
				BinPath: singBoxBin,
				WorkDir: filepath.Join(c.PkgVar, "tmp"),
			},
			BlockedPorts: []uint16{uint16(c.ServicePort)},
		})
		ownsProxy = true
		if prof.Mode == proxy.ModeBuiltin {
			startDone := make(chan error, 1)
			go func() { startDone <- mgr.Start(ctx) }()
			select {
			case <-startDone:
			case <-time.After(5 * time.Second):
			case <-ctx.Done():
				_ = mgr.Close()
				cancel()
				return nil, ctx.Err()
			}
		} else {
			_ = mgr.Start(ctx)
		}
	}
	if setter, ok := api.(interface{ SetProxyProvider(proxy.Provider) }); ok {
		setter.SetProxyProvider(mgr)
	}
	s := &Server{
		cfg:        c,
		db:         db,
		api:        api,
		auth:       admin,
		child:      child,
		ctx:        ctx,
		cancel:     cancel,
		recheck:    make(chan *engine.Sessions, 1),
		proxyMgr:   mgr,
		proxyProf:  prof,
		proxyCat:   cat,
		ownsProxy:  ownsProxy,
		subFetcher: proxy.NewSubscriptionFetcher(proxy.DefaultSubscriptionFetchConfig()),
	}
	s.hub.clients = make(map[*clientWS]bool)
	s.notifier = notify.NewManager(s.currentProxy, func(e error) { s.audit("notify", e) })
	s.notifier.SkipMediaRefresh = true
	s.notifier.SetProxyProvider(mgr)
	if mgr != nil {
		mgr.SetOnStateChange(func(prev, next proxy.State) {
			if prev != next && next == proxy.StateRunning {
				s.scheduleRebind("代理恢复就绪，自动重新绑定 Telegram 会话")
			}
		})
	}
	s.initRoots()
	if e = s.loadSettings(); e != nil {
		cancel()
		if ownsProxy {
			_ = mgr.Close()
		}
		return nil, e
	}
	if e = s.initSetupTokenIfNeeded(); e != nil {
		cancel()
		if ownsProxy {
			_ = mgr.Close()
		}
		return nil, e
	}
	if nCfg, nErr := s.loadNotifyConfig(); nErr == nil {
		s.notifier.UpdateConfig(nCfg)
	} else {
		s.audit("notify", nErr)
	}
	s.version, e = api.Version(ctx)
	if e != nil {
		s.audit("engine", e)
		s.version = ""
	}
	s.ffmpeg = ffmpegVersion(ctx, s.settings.FFmpegPath)
	s.configure(nil)
	if e = s.dl.RecoverOnStartup(ctx); e != nil {
		cancel()
		if ownsProxy {
			_ = mgr.Close()
		}
		return nil, e
	}
	if s.api.Mode() == "tdl" {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.bindAsync()
		}()
	} else {
		s.bind()
	}
	s.handler = s.routes()
	s.wg.Add(3)
	go func() { defer s.wg.Done(); s.monitor() }()
	go func() { defer s.wg.Done(); s.watchAuth() }()
	go func() { defer s.wg.Done(); s.mediaRefreshLoop() }()
	return s, nil
}

func (s *Server) Close() {
	s.cancel()
	s.stopBotWorker()
	s.profiles.shutdown()
	if s.notifier != nil {
		s.notifier.Close()
	}
	s.hub.disconnect("")
	s.mu.Lock()
	if s.bindCancel != nil {
		s.bindCancel()
	}
	if s.flow != nil {
		s.flow.cancel()
	}
	s.stopWorkers()
	s.mu.Unlock()
	s.wg.Wait()
	if s.ownsProxy && s.proxyMgr != nil {
		_ = s.proxyMgr.Close()
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	w.Header().Set("Cache-Control", "no-store")
	s.frames.Load().(http.Handler).ServeHTTP(w, r)
}

func (s *Server) routes() http.Handler {
	root, private, queue := http.NewServeMux(), http.NewServeMux(), http.NewServeMux()
	root.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		respond(w, M{
			"version":      Version,
			"engine_mode":  s.api.Mode(),
			"engine_ready": s.version != "",
			"components":   s.healthComponents(),
		}, nil)
	})
	if !s.child {
		private.HandleFunc("GET /api/profiles/dedup", s.profileDedup)
		private.HandleFunc("PUT /api/profiles/dedup", s.profileDedup)
		private.HandleFunc("GET /api/profiles", s.listProfiles)
		private.HandleFunc("POST /api/profiles", s.editProfile)
		private.HandleFunc("PUT /api/profiles/{id}", s.editProfile)
		private.HandleFunc("DELETE /api/profiles/{id}", s.deleteProfile)
		root.HandleFunc("GET /api/auth/status", s.status)
		root.HandleFunc("POST /api/auth/setup", s.setup)
		root.HandleFunc("POST /api/auth/login", s.login)
		private.HandleFunc("POST /api/auth/logout", s.logout)
		private.HandleFunc("POST /api/auth/logout-all", s.logout)
		private.HandleFunc("POST /api/auth/password", s.logout)
		s.registerDesktop(root, private)
	}
	private.HandleFunc("GET /api/dashboard", s.dashboard)
	private.HandleFunc("GET /api/settings", s.getSettings)
	private.HandleFunc("PUT /api/settings", s.putSettings)
	private.HandleFunc("POST /api/archive/reorg", s.reorgArchive)
	private.HandleFunc("POST /api/archive/discover-tags", s.discoverArchiveTags)
	private.HandleFunc("GET /api/logs", s.logs)
	private.HandleFunc("GET /api/logs/export", s.logs)
	s.registerTelegram(private)
	s.registerProxy(private)
	s.registerNotifications(private)
	s.registerDrive(private)
	s.registerQueue(queue)
	s.registerQuickDownload(queue)
	s.registerExtRoutes(private, queue)
	private.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		queue.ServeHTTP(w, r)
	}))
	root.Handle("/api/", s.auth.Require(private))
	root.Handle("/api", s.auth.Require(http.NotFoundHandler()))
	root.Handle("/ws", s.auth.Require(http.HandlerFunc(s.socket)))
	root.HandleFunc("/", s.spa)
	csrfProtected := auth.CSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			rec := &writeResult{ResponseWriter: w, status: 200}
			w = rec
			defer func() {
				// 只记录路由名，禁止记录凭据、查询串或请求正文。
				if _, pattern := root.Handler(r); pattern != "" && pattern != "/" {
					if pattern == "/api/" {
						_, pattern = private.Handler(r)
						if pattern == "/" {
							_, pattern = queue.Handler(r)
						}
					}
					if pattern != "" && pattern != "/" {
						if rec.status >= 400 {
							s.audit(pattern, fmt.Errorf("请求失败，HTTP %d", rec.status))
						} else {
							s.audit(pattern, nil)
						}
					}
				}
			}()
		}
		root.ServeHTTP(w, r)
	}))
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 主账号入口覆盖 /a/ 分派，所有账号写入从路径校验到落库均与授权变更互斥。
		if !s.child && s.cfg.IsDesktop() && r.Method != http.MethodGet && r.Method != http.MethodHead &&
			r.URL.Path != "/api/desktop/fs/pick-dir" && r.URL.Path != "/api/desktop/fs/roots" {
			s.rootsMu.RLock()
			defer s.rootsMu.RUnlock()
		}
		if !s.child && strings.HasPrefix(r.URL.Path, "/a/") && s.serveProfile(w, r) {
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/quick-download/webhook" {
			rec := &writeResult{ResponseWriter: w, status: 200}
			s.quickDownloadWebhook(rec, r)
			if rec.status >= 400 {
				s.audit("POST /api/quick-download/webhook", fmt.Errorf("请求失败，HTTP %d", rec.status))
			} else {
				s.audit("POST /api/quick-download/webhook", nil)
			}
			return
		}
		csrfProtected.ServeHTTP(w, r)
	})
	prefix := s.cfg.GatewayPrefix
	if prefix == "" {
		return inner
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == prefix && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			target := prefix + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, prefix+"/") {
			r2 := r.Clone(withMountedPrefix(r.Context()))
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
			if r2.URL.RawPath != "" && strings.HasPrefix(r2.URL.RawPath, prefix+"/") {
				r2.URL.RawPath = strings.TrimPrefix(r2.URL.RawPath, prefix)
			}
			r = r2
		}
		inner.ServeHTTP(w, r)
	})
}

type writeResult struct {
	http.ResponseWriter
	status int
}

func (w *writeResult) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func decode(r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return errors.New("请求正文无效，请检查字段和类型")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("仅允许一个 JSON 对象")
	}
	return nil
}

func failCode(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	payload := M{"error": redact.RedactString(msg)}
	if code != "" {
		payload["code"] = code
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func fail(w http.ResponseWriter, status int, e error) {
	failCode(w, status, "", e.Error())
}

func respond(w http.ResponseWriter, data any, e error) {
	if e != nil {
		fail(w, 400, e)
		return
	}
	if data == nil {
		data = M{"ok": true}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(data)
}

func (s *Server) missing() bool {
	_, e := s.db.Setting("admin_password_hash")
	return errors.Is(e, sql.ErrNoRows)
}

func (s *Server) edition() string {
	if s.proxyMgr != nil && s.proxyMgr.Status().CoreVersion != "" {
		return "standard"
	}
	if _, err := config.DiscoverSingBox(s.cfg.SingBoxBin); err == nil {
		return "standard"
	}
	return "lite"
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	missing := s.missing()
	logged := false
	if cookie, e := r.Cookie(auth.CookieName); e == nil {
		_, e = s.auth.Verify(cookie.Value)
		logged = e == nil
	}
	platform := s.cfg.Platform
	if platform == "" {
		platform = "linux"
	}
	loopback := isLoopbackRequest(r)
	desktop := s.hasDesktopBridge() && loopback
	respond(w, M{
		"authenticated":        logged,
		"setup_required":       missing,
		"setup_allowed":        s.cfg.SetupAllowed(!missing),
		"setup_token_required": s.requiresSetupToken(r),
		"transport_secure":     secure(r),
		"platform":             platform,
		"desktop":              desktop,
		"desktop_auto_login":   desktop && s.isDesktopAutoLoginEnabled(),
		"loopback_local":       loopback,
		"edition":              s.edition(),
		"gateway_active":       s.cfg.GatewaySocket != "",
		"tls_enabled":          s.cfg.TLSAutoSelfSigned || (s.cfg.TLSCertFile != "" && s.cfg.TLSKeyFile != ""),
	}, nil)
}

type credentials struct {
	Password string `json:"password"`
}

type setupCredentials struct {
	Password   string `json:"password"`
	SetupToken string `json:"setup_token"`
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.SetupAllowed(!s.missing()) {
		fail(w, 403, config.ErrSetupRequired)
		return
	}
	var v setupCredentials
	if e := decode(r, &v); e != nil {
		fail(w, 400, e)
		return
	}
	if s.requiresSetupToken(r) && !s.verifySetupToken(v.SetupToken) {
		fail(w, 403, errors.New("初始化令牌无效或缺失"))
		return
	}
	if e := s.auth.Initialize(r.Context(), v.Password); e != nil {
		fail(w, 403, e)
		return
	}
	s.clearSetupToken()
	respond(w, nil, nil)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var v credentials
	if e := decode(r, &v); e != nil {
		fail(w, 400, e)
		return
	}
	token, e := s.auth.Login(v.Password)
	if errors.Is(e, auth.ErrLocked) {
		fail(w, 429, e)
		return
	}
	if e != nil {
		fail(w, 401, auth.ErrCredentials)
		return
	}
	var b [32]byte
	if _, e = rand.Read(b[:]); e == nil {
		e = s.auth.SetCookie(w, r, token)
	}
	if e != nil {
		fail(w, 500, e)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "csrf_token", Path: auth.CookiePath(r.Context()), Value: base64.RawURLEncoding.EncodeToString(b[:]), SameSite: http.SameSiteLaxMode, Secure: secure(r), MaxAge: 7 * 86400})
	respond(w, nil, nil)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	sid := auth.SessionID(r.Context())
	var e error
	switch r.URL.Path {
	case "/api/auth/password":
		var v struct {
			Old string `json:"old_password"`
			New string `json:"new_password"`
		}
		if e = decode(r, &v); e == nil {
			if v.Old == "" && s.hasDesktopBridge() && isLoopbackRequest(r) {
				e = s.auth.SetPasswordFromDesktopAutoLogin(r.Context(), v.New)
			} else {
				e = s.auth.ChangePassword(r.Context(), v.Old, v.New)
			}
		}
		sid = ""
	case "/api/auth/logout-all":
		e = s.auth.LogoutAll(r.Context())
		sid = ""
	case "/api/auth/logout":
		e = s.auth.Logout(r.Context())
	}
	if e != nil {
		fail(w, 400, e)
		return
	}
	s.disconnectAdmin(sid)
	s.profiles.mu.RLock()
	for _, p := range s.profiles.running {
		p.server.disconnectAdmin(sid)
	}
	s.profiles.mu.RUnlock()
	w.Header().Del("Set-Cookie")
	cookiePath := auth.CookiePath(r.Context())
	for _, name := range []string{auth.CookieName, "csrf_token"} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", MaxAge: -1, Path: cookiePath, Secure: secure(r), HttpOnly: name == auth.CookieName, SameSite: http.SameSiteLaxMode})
	}
	respond(w, nil, nil)
}

func (s *Server) audit(category string, e error) {
	v := store.AuditLog{Level: "info", Category: category, Message: "操作成功"}
	if e != nil {
		if errors.Is(e, context.Canceled) || errors.Is(e, store.ErrStale) {
			return
		}
		v.Level = "warn"
		v.Message = e.Error()
	}
	ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
	defer cancel()
	_ = s.db.Write(ctx, func(tx *store.Tx) error { return tx.Audit(v) })
}
