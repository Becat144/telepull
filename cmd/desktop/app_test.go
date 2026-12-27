package main

import (
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/server"
)

func setupDesktopTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TRIM_PKGVAR", filepath.Join(t.TempDir(), "state"))
	downloads := filepath.Join(t.TempDir(), "downloads")
	if err := os.MkdirAll(downloads, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRIM_DATA_SHARE_PATHS", downloads)
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", downloads)
	t.Setenv("APP_PLATFORM", config.PlatformWindows)
	t.Setenv("ENGINE_MODE", "mock")
	t.Setenv("APP_ENV", "production")
	t.Setenv("LISTEN_ADDR", "127.0.0.1")
	t.Setenv("TRIM_SERVICE_PORT", "")
	t.Setenv("MOCK_VIDEO_PATH", "")
	t.Setenv("MOCK_VIDEO_DURATION_SEC", "")
}

func startTestDesktopApp(t *testing.T) *DesktopApp {
	t.Helper()
	app := newDesktopApp()
	if err := app.start(app.baseCtx); err != nil {
		_ = app.Shutdown()
		t.Fatalf("启动桌面后端失败: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown() })
	return app
}

func TestDesktopBackendBootstrapSingleUseAndShutdown(t *testing.T) {
	setupDesktopTestEnv(t)
	app := startTestDesktopApp(t)

	base := app.baseURL()
	if !strings.HasPrefix(base, "http://127.0.0.1:") || app.port <= 0 {
		t.Fatalf("桌面后端应绑定内核随机分配的回环端口，实际 %q", base)
	}
	ticket := app.bootstrapTicket
	if len(ticket) != 64 {
		t.Fatalf("引导票据应为 32 字节随机数的十六进制串，长度=%d", len(ticket))
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 错误票据必须被拒绝，且不能消耗合法票据。
	respWrong, err := client.Get(base + "/api/desktop/bootstrap?ticket=deadbeef")
	if err != nil {
		t.Fatal(err)
	}
	_ = respWrong.Body.Close()
	if respWrong.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误票据应返回 401，实际 %d", respWrong.StatusCode)
	}

	// 首次合法票据应返回 302 跳转并签发同源会话与 CSRF Cookie。
	resp, err := client.Get(base + "/api/desktop/bootstrap?ticket=" + ticket)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("首次消费票据应 302 到 /，实际 status=%d location=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var hasSession, hasCSRF bool
	for _, cookie := range resp.Cookies() {
		if cookie.Name == auth.CookieName && cookie.Value != "" {
			hasSession = true
		}
		if cookie.Name == "csrf_token" && cookie.Value != "" {
			hasCSRF = true
		}
	}
	if !hasSession || !hasCSRF {
		t.Fatalf("未完整签发会话与 CSRF Cookie: %+v", resp.Cookies())
	}

	// 重放同一票据必须被拒绝。
	respReplay, err := client.Get(base + "/api/desktop/bootstrap?ticket=" + ticket)
	if err != nil {
		t.Fatal(err)
	}
	_ = respReplay.Body.Close()
	if respReplay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("重放票据应返回 401，实际 %d", respReplay.StatusCode)
	}

	// 引导页：旧票据已消费时应自动刷新一枚新票据并输出可跳转的同源地址。
	req := httptest.NewRequest(http.MethodGet, "http://wails.localhost/", nil)
	rec := httptest.NewRecorder()
	app.assetHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("引导页应返回 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "window.location.replace") || !strings.Contains(body, base+"/api/desktop/bootstrap?ticket=") {
		t.Fatalf("引导页缺少自动跳转脚本或同源地址: %s", body)
	}
	const attrPrefix = `data-target="`
	start := strings.Index(body, attrPrefix)
	if start < 0 {
		t.Fatalf("引导页缺少 data-target 跳转地址: %s", body)
	}
	rest := body[start+len(attrPrefix):]
	end := strings.Index(rest, `"`)
	if end < 0 {
		t.Fatalf("引导页跳转地址格式异常: %s", body)
	}
	target := html.UnescapeString(rest[:end])

	respFresh, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	_ = respFresh.Body.Close()
	if respFresh.StatusCode != http.StatusFound {
		t.Fatalf("刷新后的新票据应可成功引导，实际 %d", respFresh.StatusCode)
	}

	// 优雅停机后端口应拒绝连接，重复调用停机保持幂等。
	if err := app.Shutdown(); err != nil {
		t.Fatalf("优雅停机失败: %v", err)
	}
	if err := app.Shutdown(); err != nil {
		t.Fatalf("重复停机应保持幂等: %v", err)
	}
	closedClient := &http.Client{Timeout: 2 * time.Second}
	if respClosed, err := closedClient.Get(base + "/api/health"); err == nil {
		_ = respClosed.Body.Close()
		t.Fatalf("停机后本地端口仍可连接")
	}
}

func TestDesktopCloseActionPersistence(t *testing.T) {
	setupDesktopTestEnv(t)
	app := startTestDesktopApp(t)
	if app.CloseAction() != server.DesktopCloseHide {
		t.Fatalf("默认关闭行为应为 hide，实际 %s", app.CloseAction())
	}
	if err := app.SetCloseAction(server.DesktopCloseAction("invalid")); err == nil {
		t.Fatal("非法关闭策略必须被拒绝")
	}
	if err := app.SetCloseAction(server.DesktopCloseQuit); err != nil {
		t.Fatal(err)
	}
	if app.CloseAction() != server.DesktopCloseQuit {
		t.Fatalf("关闭行为切换未生效: %s", app.CloseAction())
	}
	row, err := app.db.Setting(desktopCloseActionKey)
	if err != nil || row.Value != string(server.DesktopCloseQuit) {
		t.Fatalf("关闭行为未持久化: row=%+v err=%v", row, err)
	}
	if err := app.Shutdown(); err != nil {
		t.Fatal(err)
	}

	// 重启后由内部 Server 的 SetDesktopBridge 自动回灌持久化关闭策略。
	app2 := newDesktopApp()
	if err := app2.start(app2.baseCtx); err != nil {
		_ = app2.Shutdown()
		t.Fatalf("重启桌面后端失败: %v", err)
	}
	t.Cleanup(func() { _ = app2.Shutdown() })
	if app2.CloseAction() != server.DesktopCloseQuit {
		t.Fatalf("重启后应恢复已持久化的关闭行为 quit，实际 %s", app2.CloseAction())
	}
}

func TestDesktopTicketAtomicConsumeAndExpiry(t *testing.T) {
	setupDesktopTestEnv(t)
	app := startTestDesktopApp(t)

	if app.ConsumeBootstrapTicket("") {
		t.Fatal("空票据应被拒绝")
	}
	if app.ConsumeBootstrapTicket("not-the-ticket") {
		t.Fatal("错误票据应被拒绝")
	}
	ticket, err := app.issueBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !app.ConsumeBootstrapTicket(ticket) {
		t.Fatal("合法票据应首次消费成功")
	}
	if app.ConsumeBootstrapTicket(ticket) {
		t.Fatal("同一票据二次消费必须失败")
	}
	expired, err := app.issueBootstrapTicket(10 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if app.ConsumeBootstrapTicket(expired) {
		t.Fatal("过期票据必须被拒绝")
	}
}

func TestDesktopOwnerLockRejectsSecondInstance(t *testing.T) {
	setupDesktopTestEnv(t)
	first := startTestDesktopApp(t)

	second := newDesktopApp()
	err := second.start(second.baseCtx)
	if err == nil {
		_ = second.Shutdown()
		t.Fatal("同一数据目录不应允许启动第二个桌面后端")
	}
	if !strings.Contains(err.Error(), "已在运行中") {
		t.Fatalf("锁冲突应返回友好提示，实际: %v", err)
	}
	// 失败启动不得影响已运行实例。
	req := httptest.NewRequest(http.MethodGet, "http://wails.localhost/", nil)
	rec := httptest.NewRecorder()
	first.assetHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("第二个实例启动失败后不应影响第一个实例，实际引导页 status=%d", rec.Code)
	}
}

func TestDesktopVersionAndTrayDefaults(t *testing.T) {
	if version != "2.5.6" || server.Version != version {
		t.Fatalf("桌面端与服务默认版本必须统一为 2.5.6: desktop=%q server=%q", version, server.Version)
	}
	setupDesktopTestEnv(t)
	app := startTestDesktopApp(t)
	if app.TrayAvailable() {
		t.Fatal("托盘尚未在 onStartup 启动成功前不应报告可用")
	}
}

func TestDesktopShutdownBeforeStartAndPartialListenerCleanup(t *testing.T) {
	app := newDesktopApp()
	if err := app.Shutdown(); err != nil {
		t.Fatalf("启动前停机应保持幂等且无错误: %v", err)
	}
	if err := app.start(app.baseCtx); err == nil {
		t.Fatal("已请求停机的应用不应继续启动成功")
	}

	// 启动中途失败且仅绑定了监听器时，doShutdown 必须独立关闭监听器。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	partial := newDesktopApp()
	partial.ln = ln
	if err := partial.Shutdown(); err != nil {
		t.Fatalf("部分初始化停机返回错误: %v", err)
	}
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), 300*time.Millisecond); err == nil {
		_ = c.Close()
		t.Fatal("中途失败后监听端口仍可连接")
	}
}

func TestDesktopShutdownCancelDuringStart(t *testing.T) {
	setupDesktopTestEnv(t)
	app := newDesktopApp()
	done := make(chan error, 1)
	go func() { done <- app.start(app.baseCtx) }()
	_ = app.Shutdown()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("启动与停机并发时发生死锁")
	}
}
