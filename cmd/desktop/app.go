package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/server"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	appName               = "TelePull"
	desktopCloseActionKey = "desktop_close_action"
	bootstrapTicketTTL    = 30 * time.Second
	bootstrapTicketBytes  = 32
	desktopLogLimit       = 20 << 20
	directoryDialogTitle  = "选择 TelePull 下载目录"
)

// ErrUnsupported 表示当前平台缺少系统文件管理器定位能力。
var ErrUnsupported = errors.New("当前平台不支持在文件管理器中显示")

// DesktopApp 是 TelePull 桌面端（Windows / macOS Wails 窗口）的核心宿主对象：
// 它在进程内启动现有 HTTP 管理服务，并实现 server.DesktopBridge 暴露原生交互能力。
type DesktopApp struct {
	baseCtx context.Context
	cancel  context.CancelFunc

	cfg        config.Config
	db         *store.Store
	auth       *auth.Manager
	proxyMgr   *proxy.Manager
	srv        *server.Server
	httpSrv    *http.Server
	ln         net.Listener
	host       string
	port       int
	lockFile   *os.File
	logFile    *desktopRotatingLog
	prevLogger *slog.Logger

	stateMu      sync.RWMutex
	wailsCtx     context.Context
	startupErr   error
	closeAction  server.DesktopCloseAction
	serveStopped bool

	ready     chan struct{}
	readyOnce sync.Once

	// 一次性引导票据状态：由本机回环 WebView 首次跳转时原子消费。
	ticketMu         sync.Mutex
	bootstrapTicket  string
	bootstrapExpires time.Time
	bootstrapUsed    atomic.Bool

	quitting    atomic.Bool
	pendingShow atomic.Bool
	trayReady   atomic.Bool

	lifecycleMu       sync.Mutex
	shutdownRequested bool
	started           atomic.Bool

	shutdownOnce sync.Once
	shutdownErr  error
}

// newDesktopApp 创建尚未启动后端的桌面宿主壳，等待 Wails OnStartup 或测试调用 start。
func newDesktopApp() *DesktopApp {
	ctx, cancel := context.WithCancel(context.Background())
	return &DesktopApp{
		baseCtx: ctx,
		cancel:  cancel,
		ready:   make(chan struct{}),
	}
}

// start 启动本地配置目录、数据库、引擎、代理、HTTP 服务和一次性引导票据。
// 与 Shutdown 通过 lifecycleMu/started/ready 同步，避免启动中途关闭发生竞态或死锁。
func (a *DesktopApp) start(ctx context.Context) error {
	a.lifecycleMu.Lock()
	if a.shutdownRequested {
		a.lifecycleMu.Unlock()
		err := context.Canceled
		a.stateMu.Lock()
		a.startupErr = err
		a.stateMu.Unlock()
		a.readyOnce.Do(func() { close(a.ready) })
		return err
	}
	a.started.Store(true)
	a.lifecycleMu.Unlock()

	err := a.initBackend(ctx)
	a.lifecycleMu.Lock()
	aborted := a.shutdownRequested
	a.lifecycleMu.Unlock()
	if err == nil && aborted {
		err = context.Canceled
	}
	a.stateMu.Lock()
	a.startupErr = err
	a.stateMu.Unlock()
	a.readyOnce.Do(func() { close(a.ready) })
	if err != nil {
		// ready 已关闭，此处调用 Shutdown 会与并发的 Shutdown 通过 shutdownOnce 安全合并清理。
		_ = a.Shutdown()
	}
	return err
}

func (a *DesktopApp) initBackend(ctx context.Context) error {
	initOK := false
	defer func() {
		// 启动中途失败且尚未创建 HTTP 服务时，单独回收已绑定的本地监听器。
		if !initOK && a.httpSrv == nil && a.ln != nil {
			_ = a.ln.Close()
			a.ln = nil
		}
	}()
	// 1. 桌面零配置目录（Windows/macOS 默认用户配置目录 + 下载目录）。
	cfg, err := config.LoadDesktop()
	if err != nil {
		return fmt.Errorf("加载桌面配置失败: %w", err)
	}
	a.cfg = cfg

	// 2. 单实例文件锁：防止多个后端同时操作同一份 SQLite 与 tdl 会话目录。
	lockFile, err := acquireOwnerLock(cfg.PkgVar)
	if err != nil {
		return err
	}
	a.lockFile = lockFile

	// 3. 滚动日志：filepath.Join(cfg.PkgVar, "logs", "desktop.log")。
	logFile, err := openDesktopLog(filepath.Join(cfg.PkgVar, "logs", "desktop.log"), desktopLogLimit)
	if err != nil {
		return fmt.Errorf("打开桌面日志失败: %w", err)
	}
	a.logFile = logFile
	a.prevLogger = slog.Default()
	slog.SetDefault(slog.New(redact.NewHandler(slog.NewJSONHandler(logFile, nil))))

	// 4. 打开数据库并创建认证管理器。
	db, err := store.Open(filepath.Join(cfg.PkgVar, "db", "app.db"))
	if err != nil {
		return fmt.Errorf("打开本地数据库失败: %w", err)
	}
	a.db = db
	authMgr, err := auth.New(db, cfg.SecretKey)
	if err != nil {
		return fmt.Errorf("初始化认证模块失败: %w", err)
	}
	a.auth = authMgr

	// 5. 首次启动生成 32 字节高熵随机管理员口令并初始化，同时开启桌面免密自动登录。
	if err := a.initAdminIfNeeded(ctx, authMgr, db); err != nil {
		return err
	}

	// 6. 绑定本机回环端口：未显式设置 TRIM_SERVICE_PORT 时使用 127.0.0.1:0 由内核分配空闲端口。
	host := strings.TrimSpace(cfg.ListenAddr)
	if host == "" {
		host = "127.0.0.1"
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return errors.New("桌面模式仅允许监听本机回环地址")
		}
	}
	listenPort := 0
	if strings.TrimSpace(os.Getenv("TRIM_SERVICE_PORT")) != "" {
		listenPort = cfg.ServicePort
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(listenPort)))
	if err != nil {
		return fmt.Errorf("绑定本机回环端口失败: %w", err)
	}
	a.ln = ln
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return errors.New("无法识别本地监听地址")
	}
	a.port = tcpAddr.Port
	bindHost := host
	if tcpAddr.IP != nil {
		if tcpAddr.IP.IsUnspecified() {
			bindHost = "127.0.0.1"
		} else {
			bindHost = tcpAddr.IP.String()
		}
	}
	if bindHost == "localhost" {
		bindHost = "127.0.0.1"
	}
	a.host = bindHost

	// 7. 代理管理器：自动探测捆绑/系统 sing-box，并使用实际监听端口作为禁止占用端口。
	proxyState, err := proxy.LoadState(db, cfg.SecretKey)
	if err != nil {
		return fmt.Errorf("加载代理配置失败: %w", err)
	}
	singBoxBin, singBoxErr := config.DiscoverSingBox(cfg.SingBoxBin)
	if singBoxErr != nil {
		singBoxBin = ""
	}
	blockedPorts := []uint16{uint16(a.port)}
	if cfg.ServicePort > 0 && cfg.ServicePort != a.port && cfg.ServicePort <= 65535 {
		blockedPorts = append(blockedPorts, uint16(cfg.ServicePort))
	}
	proxyMgr := proxy.NewManager(proxyState.Profile, proxyState.Catalog, proxy.ManagerConfig{
		Core: &proxy.SingBoxCore{
			BinPath: singBoxBin,
			WorkDir: filepath.Join(cfg.PkgVar, "tmp"),
		},
		BlockedPorts: blockedPorts,
	})
	a.proxyMgr = proxyMgr
	if proxyState.Profile.Mode == proxy.ModeBuiltin {
		startDone := make(chan error, 1)
		go func() { startDone <- proxyMgr.Start(ctx) }()
		select {
		case pErr := <-startDone:
			if pErr != nil {
				slog.Warn("内置代理核心启动失败，桌面端保持可用并拒绝静默直连", "error", pErr, "code", proxy.ErrorCode(pErr))
			}
		case <-time.After(10 * time.Second):
			slog.Warn("内置代理核心启动超时，将继续在后台等待")
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		_ = proxyMgr.Start(ctx)
	}

	// 8. 初始化 Telegram 引擎（mock 或 tdl）。
	api, err := makeEngine(cfg)
	if err != nil {
		return fmt.Errorf("初始化下载引擎失败: %w", err)
	}
	if setter, ok := api.(interface{ SetProxyProvider(proxy.Provider) }); ok {
		setter.SetProxyProvider(proxyMgr)
	}

	// 9. 创建内嵌完整前端与 API 的服务，并注入桌面桥接能力。
	srv, err := server.NewWithProxy(ctx, cfg, db, api, proxyMgr, proxyState.Profile, proxyState.Catalog)
	if err != nil {
		return fmt.Errorf("初始化本地服务失败: %w", err)
	}
	a.srv = srv
	srv.SetDesktopBridge(a)

	// 10. 生成 32 字节一次性引导票据（30s TTL），再启动内嵌 HTTP 服务。
	if _, err := a.issueBootstrapTicket(bootstrapTicketTTL); err != nil {
		return err
	}
	httpSrv := &http.Server{
		Handler:           a.serviceHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    32 << 10,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	a.httpSrv = httpSrv
	go func() {
		serveErr := httpSrv.Serve(ln)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			slog.Error("本地服务监听异常退出", "error", serveErr)
		}
		a.stateMu.Lock()
		a.serveStopped = true
		a.stateMu.Unlock()
	}()

	initOK = true
	slog.Info("TelePull 桌面后端已启动", "addr", a.baseURL(), "platform", cfg.Platform)
	return nil
}

func (a *DesktopApp) initAdminIfNeeded(ctx context.Context, authMgr *auth.Manager, db *store.Store) error {
	_, err := db.Setting("admin_password_hash")
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("读取管理员状态失败: %w", err)
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("生成随机初始口令失败: %w", err)
	}
	initialPassword := hex.EncodeToString(raw[:])
	if err := authMgr.InitializeDesktop(ctx, initialPassword); err != nil {
		return fmt.Errorf("初始化桌面管理员失败: %w", err)
	}
	slog.Info("已完成桌面端首次管理员初始化", "auto_login", true)
	return nil
}

// acquireOwnerLock 在 cfg.PkgVar 下创建并独占 .owner.lock。
func acquireOwnerLock(pkgVar string) (*os.File, error) {
	path := filepath.Join(pkgVar, ".owner.lock")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("应用会话锁文件无效")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, fmt.Errorf("打开应用会话锁失败: %w", err)
	}
	if err := tryLockFile(f); err != nil {
		_ = f.Close()
		return nil, errors.New("TelePull 已在运行中，请切换到已打开的窗口")
	}
	return f, nil
}

func makeEngine(c config.Config) (engine.TelegramEngine, error) {
	if c.EngineMode == "tdl" {
		return tdl.New(c, "")
	}
	path := os.Getenv("MOCK_VIDEO_PATH")
	if path == "" {
		return mock.New(), nil
	}
	duration := 12.0
	if value := os.Getenv("MOCK_VIDEO_DURATION_SEC"); value != "" {
		seconds, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, errors.New("MOCK_VIDEO_DURATION_SEC 必须为正数")
		}
		duration = seconds
	}
	return mock.NewWithVideo(path, duration)
}

// baseURL 返回本机主服务的同源 Origin，如 http://127.0.0.1:54321。
func (a *DesktopApp) baseURL() string {
	return "http://" + net.JoinHostPort(a.host, strconv.Itoa(a.port))
}

// serviceHandler 在转发给内部 Server 前完成一次性引导票据的原子消费校验。
func (a *DesktopApp) serviceHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/desktop/bootstrap" && isLoopbackHTTPRequest(r) {
			if !a.ConsumeBootstrapTicket(r.URL.Query().Get("ticket")) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"桌面引导票据无效或已过期"}`))
				return
			}
		}
		a.srv.ServeHTTP(w, r)
	})
}

// isLoopbackHTTPRequest 与 internal/server 的判定保持一致：仅接受无反向代理头的本机回环连接。
func isLoopbackHTTPRequest(r *http.Request) bool {
	for _, hdr := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		if strings.TrimSpace(r.Header.Get(hdr)) != "" {
			return false
		}
	}
	addr := strings.TrimSpace(r.RemoteAddr)
	if addr == "" {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.TrimPrefix(strings.TrimSuffix(addr, "]"), "[")
	}
	host, _, _ = strings.Cut(host, "%")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// issueBootstrapTicket 生成 32 字节随机票据并同步登记给内部 Server。
func (a *DesktopApp) issueBootstrapTicket(ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = bootstrapTicketTTL
	}
	var raw [bootstrapTicketBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("生成桌面引导票据失败: %w", err)
	}
	ticket := hex.EncodeToString(raw[:])
	a.ticketMu.Lock()
	defer a.ticketMu.Unlock()
	a.bootstrapTicket = ticket
	a.bootstrapExpires = time.Now().Add(ttl)
	a.bootstrapUsed.Store(false)
	if a.srv != nil {
		a.srv.SetDesktopBootstrapTicket(ticket, ttl)
	}
	return ticket, nil
}

// ensureBootstrapTicket 保证存在未过期且未消费的引导票据。
func (a *DesktopApp) ensureBootstrapTicket() (string, error) {
	a.ticketMu.Lock()
	valid := a.bootstrapTicket != "" && !a.bootstrapUsed.Load() && time.Now().Before(a.bootstrapExpires)
	current := a.bootstrapTicket
	a.ticketMu.Unlock()
	if valid {
		return current, nil
	}
	return a.issueBootstrapTicket(bootstrapTicketTTL)
}

// ConsumeBootstrapTicket 以恒定时间比较校验并原子消费一次性引导票据。
func (a *DesktopApp) ConsumeBootstrapTicket(ticket string) bool {
	ticket = strings.TrimSpace(ticket)
	if ticket == "" {
		return false
	}
	a.ticketMu.Lock()
	defer a.ticketMu.Unlock()
	if a.bootstrapTicket == "" || a.bootstrapUsed.Load() || time.Now().After(a.bootstrapExpires) {
		a.bootstrapTicket = ""
		a.bootstrapExpires = time.Time{}
		return false
	}
	expected := sha256.Sum256([]byte(a.bootstrapTicket))
	given := sha256.Sum256([]byte(ticket))
	if subtle.ConstantTimeCompare(expected[:], given[:]) != 1 {
		return false
	}
	if !a.bootstrapUsed.CompareAndSwap(false, true) {
		return false
	}
	a.bootstrapTicket = ""
	a.bootstrapExpires = time.Time{}
	return true
}

// bootstrapURL 返回 Wails 引导页要跳转的同源 bootstrap 地址。
func (a *DesktopApp) bootstrapURL() (string, error) {
	ticket, err := a.ensureBootstrapTicket()
	if err != nil {
		return "", err
	}
	if ticket == "" {
		return "", errors.New("桌面引导票据尚未生成")
	}
	return a.baseURL() + "/api/desktop/bootstrap?ticket=" + ticket, nil
}

// assetHandler 是 Wails WebView 首屏引导页处理器：返回深色极简页面并自动跳转到同源主服务。
func (a *DesktopApp) assetHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-a.ready:
		case <-r.Context().Done():
			return
		}
		a.stateMu.RLock()
		startErr := a.startupErr
		a.stateMu.RUnlock()
		if startErr != nil {
			writeHTMLPage(w, http.StatusServiceUnavailable, errorPageTemplate, pageData{
				Title:   appName + " 启动失败",
				Message: startErr.Error(),
			})
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		target, err := a.bootstrapURL()
		if err != nil {
			writeHTMLPage(w, http.StatusInternalServerError, errorPageTemplate, pageData{
				Title:   appName + " 启动失败",
				Message: err.Error(),
			})
			return
		}
		writeHTMLPage(w, http.StatusOK, bootstrapPageTemplate, pageData{URL: target})
	})
}

// PickDirectory 调用 Wails 原生目录选择框（实现 server.DesktopBridge）。
func (a *DesktopApp) PickDirectory(_ context.Context, defaultDir string) (string, error) {
	ctx := a.wailsContext()
	if ctx == nil {
		return "", errors.New("桌面窗口尚未就绪，无法打开系统文件夹选择器")
	}
	opts := wailsruntime.OpenDialogOptions{
		Title:                directoryDialogTitle,
		CanCreateDirectories: true,
	}
	if defaultDir != "" {
		if info, err := os.Stat(defaultDir); err == nil && info.IsDir() {
			opts.DefaultDirectory = defaultDir
		}
	}
	picked, err := wailsruntime.OpenDirectoryDialog(ctx, opts)
	if err != nil {
		return "", fmt.Errorf("打开系统文件夹选择器失败: %w", err)
	}
	return picked, nil
}

// RevealInFileManager 在系统文件管理器中定位或打开目标路径（实现 server.DesktopBridge）。
func (a *DesktopApp) RevealInFileManager(targetPath string) error {
	return revealInFileManager(targetPath)
}

// CloseAction 返回当前窗口关闭行为（实现 server.DesktopBridge）。
func (a *DesktopApp) CloseAction() server.DesktopCloseAction {
	a.stateMu.RLock()
	action := a.closeAction
	a.stateMu.RUnlock()
	if action != server.DesktopCloseHide && action != server.DesktopCloseQuit {
		return server.DesktopCloseHide
	}
	return action
}

// SetCloseAction 更新并持久化窗口关闭行为（实现 server.DesktopBridge）。
func (a *DesktopApp) SetCloseAction(action server.DesktopCloseAction) error {
	if action != server.DesktopCloseHide && action != server.DesktopCloseQuit {
		return errors.New("窗口关闭策略仅支持 hide 或 quit")
	}
	a.stateMu.Lock()
	a.closeAction = action
	a.stateMu.Unlock()
	if a.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := a.db.Write(ctx, func(tx *store.Tx) error {
			return tx.SaveSetting(store.Setting{Key: desktopCloseActionKey, Value: string(action)})
		}); err != nil {
			return fmt.Errorf("保存窗口关闭行为失败: %w", err)
		}
	}
	return nil
}

// ShowMainWindow 还原并激活主窗口（托盘左键/二次启动/菜单共用）。
func (a *DesktopApp) ShowMainWindow() {
	ctx := a.wailsContext()
	if ctx == nil {
		a.pendingShow.Store(true)
		return
	}
	wailsruntime.WindowUnminimise(ctx)
	wailsruntime.WindowShow(ctx)
}

// HideMainWindow 隐藏主窗口到系统托盘。
func (a *DesktopApp) HideMainWindow() {
	ctx := a.wailsContext()
	if ctx == nil {
		return
	}
	wailsruntime.WindowHide(ctx)
}

// QuitApp 标记用户主动退出并请求 Wails 结束应用生命周期。
func (a *DesktopApp) QuitApp() {
	a.quitting.Store(true)
	ctx := a.wailsContext()
	if ctx == nil {
		return
	}
	wailsruntime.Quit(ctx)
}

// TrayAvailable 返回当前宿主系统托盘是否已真实启动成功（实现 server.DesktopBridge）。
func (a *DesktopApp) TrayAvailable() bool {
	return a.trayReady.Load() && trayAvailable()
}

func (a *DesktopApp) onStartup(ctx context.Context) {
	a.setWailsContext(ctx)
	if err := a.start(a.baseCtx); err != nil {
		slog.Error("桌面端启动失败", "error", err)
		a.trayReady.Store(false)
		return
	}
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.shutdownRequested || a.quitting.Load() {
		return
	}
	if err := startTray(a); err != nil {
		a.trayReady.Store(false)
		slog.Warn("系统托盘初始化失败，关闭窗口将直接退出", "error", err)
		return
	}
	a.trayReady.Store(trayAvailable())
}

func (a *DesktopApp) onBeforeClose(_ context.Context) bool {
	if a.quitting.Load() {
		return false
	}
	if a.CloseAction() != server.DesktopCloseHide || !a.TrayAvailable() {
		a.quitting.Store(true)
		return false
	}
	a.HideMainWindow()
	return true
}

func (a *DesktopApp) onShutdown(_ context.Context) {
	_ = a.Shutdown()
}

func (a *DesktopApp) setWailsContext(ctx context.Context) {
	a.stateMu.Lock()
	a.wailsCtx = ctx
	a.stateMu.Unlock()
	if a.pendingShow.Swap(false) {
		go a.ShowMainWindow()
	}
}

func (a *DesktopApp) wailsContext() context.Context {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.wailsCtx
}

// defaultDownloadDir 返回托盘菜单「打开默认下载目录」使用的目录。
func (a *DesktopApp) defaultDownloadDir() string {
	if a.cfg.DefaultTarget != "" {
		return a.cfg.DefaultTarget
	}
	if len(a.cfg.AccessibleRoots) > 0 {
		return a.cfg.AccessibleRoots[0]
	}
	if len(a.cfg.AllowedRoots) > 0 {
		return a.cfg.AllowedRoots[0]
	}
	return ""
}

// Shutdown 按序优雅停机：取消上下文并等待启动流程收尾，再依次关闭 HTTP 服务 -> 内部 Server -> 代理 -> 数据库 -> 文件锁与托盘 -> 日志。
func (a *DesktopApp) Shutdown() error {
	a.lifecycleMu.Lock()
	a.shutdownRequested = true
	started := a.started.Load()
	a.lifecycleMu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
	if started {
		<-a.ready
	}
	a.shutdownOnce.Do(func() {
		a.shutdownErr = a.doShutdown()
	})
	return a.shutdownErr
}

func (a *DesktopApp) doShutdown() error {
	a.quitting.Store(true)
	var errs []error

	if a.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := a.httpSrv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, fmt.Errorf("关闭本地 HTTP 服务失败: %w", err))
			// Shutdown 超时或失败时必须强制关闭连接兜底，避免进程残留监听端口。
			if closeErr := a.httpSrv.Close(); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
				errs = append(errs, fmt.Errorf("强制关闭本地 HTTP 服务失败: %w", closeErr))
			}
		}
		cancel()
	} else if a.ln != nil {
		if err := a.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, fmt.Errorf("关闭本地监听器失败: %w", err))
		}
		a.ln = nil
	}
	if a.srv != nil {
		a.srv.Close()
	}
	if a.proxyMgr != nil {
		if err := a.proxyMgr.Close(); err != nil {
			errs = append(errs, fmt.Errorf("关闭代理管理器失败: %w", err))
		}
	}
	if a.db != nil {
		if err := a.db.Checkpoint(); err != nil {
			errs = append(errs, fmt.Errorf("数据库检查点失败: %w", err))
		}
		if err := a.db.Close(); err != nil {
			errs = append(errs, fmt.Errorf("关闭数据库失败: %w", err))
		}
	}
	if a.lockFile != nil {
		if err := a.lockFile.Close(); err != nil {
			errs = append(errs, fmt.Errorf("释放应用会话锁失败: %w", err))
		}
		a.lockFile = nil
	}
	a.trayReady.Store(false)
	stopTray()
	if a.logFile != nil {
		if a.prevLogger != nil {
			slog.SetDefault(a.prevLogger)
			a.prevLogger = nil
		}
		if err := a.logFile.Close(); err != nil {
			errs = append(errs, fmt.Errorf("关闭桌面日志失败: %w", err))
		}
		a.logFile = nil
	}
	return errors.Join(errs...)
}

type pageData struct {
	URL     string
	Title   string
	Message string
}

var bootstrapPageTemplate = template.Must(template.New("bootstrap").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>TelePull</title>
<style>
:root { color-scheme: dark; }
html, body { height: 100%; margin: 0; background: #0b0d12; color: #e6e9ef; }
body { display: flex; align-items: center; justify-content: center;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif; }
.card { text-align: center; padding: 32px 40px; }
.spinner { width: 28px; height: 28px; margin: 0 auto 18px; border-radius: 50%;
  border: 2px solid #263042; border-top-color: #4f8cff; animation: spin .8s linear infinite; }
.title { font-size: 15px; font-weight: 600; letter-spacing: .02em; }
.desc { margin-top: 8px; font-size: 12px; color: #8b93a7; }
.link { display: inline-block; margin-top: 16px; font-size: 12px; color: #7aa7ff; text-decoration: none; }
@keyframes spin { to { transform: rotate(360deg); } }
</style>
</head>
<body data-target="{{.URL}}">
<main class="card" role="status" aria-live="polite">
<div class="spinner" aria-hidden="true"></div>
<div class="title">TelePull 正在启动</div>
<div class="desc">正在建立本机安全会话…</div>
<a class="link" href="{{.URL}}">若未自动跳转请点击此处</a>
</main>
<script>window.location.replace(document.body.dataset.target);</script>
</body>
</html>`))

var errorPageTemplate = template.Must(template.New("error").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>TelePull</title>
<style>
:root { color-scheme: dark; }
html, body { height: 100%; margin: 0; background: #0b0d12; color: #e6e9ef; }
body { display: flex; align-items: center; justify-content: center;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif; }
.card { max-width: 560px; padding: 32px 40px; text-align: center; }
.title { font-size: 18px; font-weight: 600; margin: 0 0 12px; }
.message { font-size: 13px; line-height: 1.7; color: #a1a9ba; word-break: break-word; }
</style>
</head>
<body>
<main class="card" role="alert">
<h1 class="title">{{.Title}}</h1>
<p class="message">{{.Message}}</p>
</main>
</body>
</html>`))

func writeHTMLPage(w http.ResponseWriter, status int, tmpl *template.Template, data pageData) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		http.Error(w, "页面渲染失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
