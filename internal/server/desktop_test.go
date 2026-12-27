package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type fakeDesktopBridge struct {
	mu            sync.Mutex
	nextPick      string
	pickErr       error
	lastStart     string
	revealed      []string
	closeAction   DesktopCloseAction
	trayAvailable bool
}

func (b *fakeDesktopBridge) PickDirectory(_ context.Context, defaultDir string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastStart = defaultDir
	return b.nextPick, b.pickErr
}

func (b *fakeDesktopBridge) RevealInFileManager(path string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revealed = append(b.revealed, path)
	return nil
}

func (b *fakeDesktopBridge) CloseAction() DesktopCloseAction {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closeAction == "" {
		return DesktopCloseHide
	}
	return b.closeAction
}

func (b *fakeDesktopBridge) SetCloseAction(action DesktopCloseAction) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closeAction = action
	return nil
}

func (b *fakeDesktopBridge) TrayAvailable() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.trayAvailable
}

type desktopFixture struct {
	*testing.T
	srv    *Server
	db     *store.Store
	cfg    config.Config
	bridge *fakeDesktopBridge
	http   *httptest.Server
	client *http.Client
}

func newDesktopFixture(t *testing.T) *desktopFixture {
	t.Helper()
	pkgVar := filepath.Join(t.TempDir(), "state")
	defaultDL := filepath.Join(t.TempDir(), "default_dl")
	if err := os.MkdirAll(defaultDL, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRIM_PKGVAR", pkgVar)
	t.Setenv("TRIM_DATA_SHARE_PATHS", defaultDL)
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", defaultDL)
	t.Setenv("APP_PLATFORM", config.PlatformWindows)
	t.Setenv("ENGINE_MODE", "mock")
	t.Setenv("APP_ENV", "production")

	cfg, err := config.LoadDesktop()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(cfg.PkgVar, "db", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := New(context.Background(), cfg, db, mock.New())
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.auth.Initialize(context.Background(), "init-desktop-pass"); err != nil {
		srv.Close()
		t.Fatal(err)
	}
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: auth.DesktopAutoLoginKey, Value: "1"})
	}); err != nil {
		srv.Close()
		t.Fatal(err)
	}
	bridge := &fakeDesktopBridge{closeAction: DesktopCloseHide, trayAvailable: true}
	srv.SetDesktopBridge(bridge)

	hs := httptest.NewServer(srv)
	t.Cleanup(func() {
		hs.Close()
		srv.Close()
	})
	jar, _ := cookiejar.New(nil)
	cli := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	return &desktopFixture{
		T:      t,
		srv:    srv,
		db:     db,
		cfg:    cfg,
		bridge: bridge,
		http:   hs,
		client: cli,
	}
}

func (f *desktopFixture) apiJSON(method, relPath, body string, wantStatus int) M {
	f.Helper()
	fullURL := f.http.URL + "/api/" + relPath
	if strings.HasPrefix(relPath, "/") {
		fullURL = f.http.URL + relPath
	}
	req, err := http.NewRequest(method, fullURL, strings.NewReader(body))
	if err != nil {
		f.Fatal(err)
	}
	req.Header.Set("Origin", f.http.URL)
	if method != http.MethodGet {
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	resp, err := f.client.Do(req)
	if err != nil {
		f.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		f.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		f.Fatalf("%s /api/%s 期望 HTTP %d，实际 %d: %s", method, relPath, wantStatus, resp.StatusCode, raw)
	}
	var out M
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			f.Fatalf("解析 JSON 响应失败 (%s): %v", raw, err)
		}
	}
	return out
}

func TestDesktopBootstrapSingleUseExpiryAndPasswordDisablesAutoLogin(t *testing.T) {
	f := newDesktopFixture(t)

	// 1. 未认证时校验 auth/status 中的 desktop 与 loopback_local 标识
	st := f.apiJSON(http.MethodGet, "auth/status", "", http.StatusOK)
	if st["desktop"] != true || st["loopback_local"] != true || st["authenticated"] != false {
		t.Fatalf("桌面 auth/status 标识不符: %+v", st)
	}

	// 2. 错误票据与过期票据必须被拒绝
	noRedirect := &http.Client{
		Jar:     f.client.Jar,
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	expiredTicket, err := f.srv.IssueDesktopBootstrapTicket(10 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	res, err := noRedirect.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + expiredTicket)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("过期票据应返回 401，实际 %d", res.StatusCode)
	}

	// 3. 合法一次性票据：首次消费 302 跳转 / 并签发会话 + CSRF Cookie；重放立即 401
	ticket, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resWrong, err := noRedirect.Get(f.http.URL + "/api/desktop/bootstrap?ticket=wrong-ticket")
	if err != nil {
		t.Fatal(err)
	}
	resWrong.Body.Close()
	if resWrong.StatusCode != http.StatusUnauthorized {
		t.Fatalf("错误票据应返回 401，实际 %d", resWrong.StatusCode)
	}

	// 携带伪造转发头（模拟反向代理转发外部请求）时拒绝引导
	forgedReq, _ := http.NewRequest(http.MethodGet, f.http.URL+"/api/desktop/bootstrap?ticket="+ticket, nil)
	forgedReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	resForged, err := noRedirect.Do(forgedReq)
	if err != nil {
		t.Fatal(err)
	}
	resForged.Body.Close()
	if resForged.StatusCode != http.StatusForbidden {
		t.Fatalf("非纯本机回环请求应返回 403，实际 %d", resForged.StatusCode)
	}

	resOK, err := noRedirect.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket)
	if err != nil {
		t.Fatal(err)
	}
	resOK.Body.Close()
	if resOK.StatusCode != http.StatusFound || resOK.Header.Get("Location") != "/" {
		t.Fatalf("首次消费票据应 302 到 /，实际 status=%d loc=%q", resOK.StatusCode, resOK.Header.Get("Location"))
	}
	var hasSession, hasCSRF bool
	for _, c := range resOK.Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			hasSession = true
		}
		if c.Name == "csrf_token" && c.Value != "" {
			hasCSRF = true
		}
	}
	if !hasSession || !hasCSRF {
		t.Fatalf("未完整签发会话与 CSRF Cookie: cookies=%+v", resOK.Cookies())
	}

	// 重放同一枚票据必须拒绝
	resReplay, err := noRedirect.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket)
	if err != nil {
		t.Fatal(err)
	}
	resReplay.Body.Close()
	if resReplay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("重放票据应返回 401，实际 %d", resReplay.StatusCode)
	}

	// 验证会话已生效
	stAfter := f.apiJSON(http.MethodGet, "auth/status", "", http.StatusOK)
	if stAfter["authenticated"] != true {
		t.Fatalf("引导后应处于已认证状态: %+v", stAfter)
	}

	// 4. 用户主动修改管理员密码后，desktop_auto_login 自动置为 "0"，下次 bootstrap 跳转 / 但不再免密签发 Cookie
	f.apiJSON(http.MethodPost, "auth/password", `{"old_password":"","new_password":"user-explicit-pass"}`, http.StatusOK)
	row, err := f.db.Setting(desktopAutoLoginKey)
	if err != nil || row.Value != "0" {
		t.Fatalf("改密后 desktop_auto_login 应为 0，实际 row=%+v err=%v", row, err)
	}

	freshJar, _ := cookiejar.New(nil)
	freshClient := &http.Client{
		Jar:     freshJar,
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	ticket2, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resNoAuto, err := freshClient.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket2)
	if err != nil {
		t.Fatal(err)
	}
	resNoAuto.Body.Close()
	if resNoAuto.StatusCode != http.StatusFound {
		t.Fatalf("关闭自动登录后 bootstrap 仍应 302 到首页，实际 %d", resNoAuto.StatusCode)
	}
	cleared := map[string]bool{}
	for _, c := range resNoAuto.Cookies() {
		if c.Name == auth.CookieName && c.Value != "" {
			t.Fatal("desktop_auto_login=0 时不应自动签发会话 Cookie")
		}
		if (c.Name == auth.CookieName || c.Name == "csrf_token") && c.Value == "" && c.MaxAge < 0 {
			cleared[c.Name] = true
		}
	}
	if !cleared[auth.CookieName] || !cleared["csrf_token"] {
		t.Fatalf("关闭自动登录后必须主动清除历史会话与 CSRF Cookie: %+v", resNoAuto.Cookies())
	}

	// desktop_auto_login 记录缺失或异常时必须 Fail-Closed，auth/status 不得声明自动登录开启
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.DeleteSetting(auth.DesktopAutoLoginKey)
	}); err != nil {
		t.Fatalf("删除自动登录标记失败: %v", err)
	}
	statusClosed := f.apiJSON(http.MethodGet, "auth/status", "", http.StatusOK)
	if statusClosed["desktop_auto_login"] != false {
		t.Fatalf("免密标记缺失时 desktop_auto_login 应为 false: %+v", statusClosed)
	}
}

func TestDesktopDynamicRootsConflictRevealAndPersistence(t *testing.T) {
	f := newDesktopFixture(t)
	ticket, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := f.client.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}

	// 1. 查询初始桌面状态并切换关闭窗口策略（hide -> quit）
	state := f.apiJSON(http.MethodGet, "desktop/state", "", http.StatusOK)
	if state["desktop"] != true || state["close_action"] != "hide" {
		t.Fatalf("初始桌面状态不符: %+v", state)
	}
	updatedState := f.apiJSON(http.MethodPut, "desktop/window/close-action", `{"close_action":"quit"}`, http.StatusOK)
	if updatedState["close_action"] != "quit" || f.bridge.CloseAction() != DesktopCloseQuit {
		t.Fatalf("更新关闭策略未生效: %+v", updatedState)
	}
	f.apiJSON(http.MethodPut, "desktop/window/close-action", `{"close_action":"invalid"}`, http.StatusBadRequest)

	// 2. 用户在原生选择器中取消选择 -> canceled: true
	f.bridge.nextPick = ""
	canceledRes := f.apiJSON(http.MethodPost, "desktop/fs/pick-dir", `{}`, http.StatusOK)
	if canceledRes["canceled"] != true {
		t.Fatalf("取消目录选择应返回 canceled=true: %+v", canceledRes)
	}

	// 3. 原生选择器返回敏感目录（PkgVar）时必须被 ValidateDynamicRoot 拒绝
	f.bridge.nextPick = f.cfg.PkgVar
	f.apiJSON(http.MethodPost, "desktop/fs/pick-dir", `{}`, http.StatusBadRequest)

	// 4. 原生选择器选中合法新目录 -> 热授权成功，立即可通过 fs/browse、fs/probe 与订阅源校验
	pickedRaw := filepath.Join(t.TempDir(), "ExternalMedia")
	if err := os.MkdirAll(pickedRaw, 0755); err != nil {
		t.Fatal(err)
	}
	f.bridge.nextPick = pickedRaw
	pickRes := f.apiJSON(http.MethodPost, "desktop/fs/pick-dir", `{}`, http.StatusOK)
	if pickRes["canceled"] != false || pickRes["authorized"] != true || pickRes["writable"] != true {
		t.Fatalf("动态授权目录响应异常: %+v", pickRes)
	}
	authorizedDir, _ := pickRes["path"].(string)
	if authorizedDir == "" {
		t.Fatal("动态授权返回空路径")
	}

	// 验证 fs/probe 与 fs/browse 热生效
	f.apiJSON(http.MethodPost, "fs/probe", mustMarshalJSON(t, M{"path": authorizedDir}), http.StatusOK)
	browseRes := f.apiJSON(http.MethodGet, "fs/browse", "", http.StatusOK)
	foundInBrowse := false
	for _, rawItem := range browseRes["items"].([]any) {
		it := rawItem.(M)
		if it["path"] == authorizedDir && it["authorized"] == true {
			foundInBrowse = true
			break
		}
	}
	if !foundInBrowse {
		t.Fatalf("fs/browse 未包含新授权目录 %q: %+v", authorizedDir, browseRes)
	}

	// 5. 创建多账号子实例，验证动态目录同步到运行中多账号且引用受 409 保护
	f.apiJSON(http.MethodPost, "telegram/dialogs/refresh", `{}`, http.StatusOK)
	srcTarget := filepath.Join(authorizedDir, "Channel1")
	if err := os.MkdirAll(srcTarget, 0755); err != nil {
		t.Fatal(err)
	}
	srcCreate := f.apiJSON(http.MethodPost, "sources", mustMarshalJSON(t, M{
		"peer_key":   "channel:1",
		"target_dir": srcTarget,
	}), http.StatusOK)
	srcID := int64(srcCreate["id"].(float64))

	// 被订阅源引用时移除必须返回 409 Conflict
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusConflict)

	// 删除订阅源后，再将其设为全局 DefaultTarget，依然受 409 保护
	f.apiJSON(http.MethodDelete, "sources/"+itoa64(srcID), "", http.StatusOK)
	curSettings := f.apiJSON(http.MethodGet, "settings", "", http.StatusOK)
	curSettings["default_target"] = authorizedDir
	f.apiJSON(http.MethodPut, "settings", mustMarshalJSON(t, curSettings), http.StatusOK)
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusConflict)

	// 切回默认下载目录，验证存储池引用同样受 409 保护
	defaultRoot := f.srv.defaultDesktopRoot()
	curSettings["default_target"] = defaultRoot
	f.apiJSON(http.MethodPut, "settings", mustMarshalJSON(t, curSettings), http.StatusOK)
	f.apiJSON(http.MethodPut, "storage/pools", mustMarshalJSON(t, M{
		"pools": []M{{
			"name":     "桌面存储池",
			"enabled":  true,
			"strategy": "ordered",
			"members":  []M{{"path": authorizedDir}},
		}},
	}), http.StatusOK)
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusConflict)
	// 清空存储池引用
	f.apiJSON(http.MethodPut, "storage/pools", `{"pools":[]}`, http.StatusOK)

	// 验证全局路由规则 TargetDir 引用同样受 409 保护
	curSettings = f.apiJSON(http.MethodGet, "settings", "", http.StatusOK)
	curSettings["routing"] = M{
		"routing_mode":    "custom_only",
		"tag_ingest_mode": "all",
		"rules": []M{{
			"name":   "外置盘4K",
			"action": "download",
			"match":  M{"tags": []string{"4K"}, "tag_match": "any"},
			"target": M{"target_dir": authorizedDir},
		}},
	}
	f.apiJSON(http.MethodPut, "settings", mustMarshalJSON(t, curSettings), http.StatusOK)
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusConflict)
	curSettings["routing"] = M{
		"routing_mode":    "custom_only",
		"tag_ingest_mode": "all",
		"rules":           []M{},
	}
	f.apiJSON(http.MethodPut, "settings", mustMarshalJSON(t, curSettings), http.StatusOK)

	// 验证在线多账号 profileRuntime 热同步动态目录且子账号引用同样触发 409 保护
	createdProf := f.apiJSON(http.MethodPost, "profiles", `{"name":"副号"}`, http.StatusOK)
	profID, _ := createdProf["id"].(string)
	if profID == "" {
		t.Fatal("创建副账号失败")
	}
	f.apiJSON(http.MethodPost, "/a/"+profID+"/api/fs/probe", mustMarshalJSON(t, M{"path": authorizedDir}), http.StatusOK)
	profSettings := f.apiJSON(http.MethodGet, "/a/"+profID+"/api/settings", "", http.StatusOK)
	profSettings["default_target"] = authorizedDir
	f.apiJSON(http.MethodPut, "/a/"+profID+"/api/settings", mustMarshalJSON(t, profSettings), http.StatusOK)
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusConflict)
	f.apiJSON(http.MethodDelete, "profiles/"+profID, "", http.StatusOK)

	// 默认根目录本身不允许移除
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": defaultRoot}), http.StatusConflict)

	// 6. POST /api/desktop/fs/reveal 沙箱校验：授权目录内放行，沙箱外与 PkgVar 严格 403 拒绝
	subFile := filepath.Join(authorizedDir, "episode01.mp4")
	if err := os.WriteFile(subFile, []byte("demo"), 0644); err != nil {
		t.Fatal(err)
	}
	f.apiJSON(http.MethodPost, "desktop/fs/reveal", mustMarshalJSON(t, M{"path": subFile}), http.StatusOK)
	if len(f.bridge.revealed) != 1 || f.bridge.revealed[0] != subFile {
		t.Fatalf("RevealInFileManager 调用参数不符: %v", f.bridge.revealed)
	}

	outsideDir := t.TempDir()
	f.apiJSON(http.MethodPost, "desktop/fs/reveal", mustMarshalJSON(t, M{"path": outsideDir}), http.StatusForbidden)
	f.apiJSON(http.MethodPost, "desktop/fs/reveal", mustMarshalJSON(t, M{"path": f.cfg.PkgVar}), http.StatusForbidden)
	if len(f.bridge.revealed) != 1 {
		t.Fatalf("沙箱外路径不应触发宿主 RevealInFileManager: %v", f.bridge.revealed)
	}

	// 7. 重启恢复验证：授权第二个目录（模拟离线外置盘被拔出），重启 Server 后在线目录自动恢复、离线盘跳过不阻断启动
	offlineDrive := filepath.Join(t.TempDir(), "RemovableSSD")
	if err := os.MkdirAll(offlineDrive, 0755); err != nil {
		t.Fatal(err)
	}
	f.bridge.nextPick = offlineDrive
	offPick := f.apiJSON(http.MethodPost, "desktop/fs/pick-dir", `{}`, http.StatusOK)
	offlineCanonical, _ := offPick["path"].(string)
	if err := os.RemoveAll(offlineCanonical); err != nil {
		t.Fatal(err)
	}

	f.http.Close()
	f.srv.Close()

	srv2, err := New(context.Background(), f.cfg, f.db, mock.New())
	if err != nil {
		t.Fatalf("存在离线动态目录时重启不应失败: %v", err)
	}
	defer srv2.Close()
	bridge2 := &fakeDesktopBridge{closeAction: DesktopCloseHide, trayAvailable: true}
	srv2.SetDesktopBridge(bridge2)
	if bridge2.CloseAction() != DesktopCloseQuit {
		t.Fatalf("重启后应同步已持久化的窗口关闭行为 quit，实际 %s", bridge2.CloseAction())
	}
	if !slices.Contains(srv2.allowedRoots(), authorizedDir) {
		t.Fatalf("重启后应自动恢复在线动态目录 %q，实际=%v", authorizedDir, srv2.allowedRoots())
	}
	if slices.Contains(srv2.allowedRoots(), offlineCanonical) {
		t.Fatalf("离线不存在的外置目录不应被激活进 allowedRoots: %v", srv2.allowedRoots())
	}

	// 8. 解除全部引用后可正常移除动态目录，移除后立即无法 probe 或 reveal
	hs2 := httptest.NewServer(srv2)
	defer hs2.Close()
	f.http = hs2
	f.srv = srv2
	t3, err := srv2.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := f.client.Get(hs2.URL + "/api/desktop/bootstrap?ticket=" + t3); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}

	revokeRes := f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusOK)
	if revokeRes["ok"] != true || revokeRes["removed"] != authorizedDir {
		t.Fatalf("移除动态目录响应不符: %+v", revokeRes)
	}
	f.apiJSON(http.MethodPost, "fs/probe", mustMarshalJSON(t, M{"path": authorizedDir}), http.StatusBadRequest)
	f.apiJSON(http.MethodPost, "desktop/fs/reveal", mustMarshalJSON(t, M{"path": subFile}), http.StatusForbidden)
}

func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestDesktopInterfacesRequireLoopback(t *testing.T) {
	f := newDesktopFixture(t)
	req := func(method, target string) *http.Request {
		r := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
		r.RemoteAddr = "203.0.113.20:43210"
		return r
	}
	cases := []struct {
		name string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"bootstrap", f.srv.desktopBootstrap},
		{"state", f.srv.getDesktopState},
		{"pick", f.srv.desktopPickDir},
		{"revoke", f.srv.desktopRevokeRoot},
		{"reveal", f.srv.desktopRevealPath},
		{"close", f.srv.desktopPutCloseAction},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		tc.fn(rec, req(http.MethodPost, "/api/desktop/test"))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("非回环访问 %s 应返回 403，实际 %d: %s", tc.name, rec.Code, rec.Body.String())
		}
	}
	// 伪造代理头同样不能绕过本机回环判定
	r := req(http.MethodGet, "/api/desktop/state")
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	rec := httptest.NewRecorder()
	f.srv.getDesktopState(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("携带转发头访问桌面接口应返回 403，实际 %d", rec.Code)
	}
}

func TestDesktopTrayUnavailableForcesQuitCloseAction(t *testing.T) {
	f := newDesktopFixture(t)
	ticket, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := f.client.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	f.bridge.mu.Lock()
	f.bridge.trayAvailable = false
	f.bridge.mu.Unlock()

	state := f.apiJSON(http.MethodGet, "desktop/state", "", http.StatusOK)
	if state["tray_available"] != false || state["close_action"] != "quit" {
		t.Fatalf("托盘不可用时状态应为 tray_available=false, close_action=quit: %+v", state)
	}
	f.apiJSON(http.MethodPut, "desktop/window/close-action", `{"close_action":"hide"}`, http.StatusBadRequest)
	f.apiJSON(http.MethodPut, "desktop/window/close-action", `{"close_action":"quit"}`, http.StatusOK)
	state2 := f.apiJSON(http.MethodGet, "desktop/state", "", http.StatusOK)
	if state2["close_action"] != "quit" {
		t.Fatalf("托盘不可用时关闭行为必须保持 quit: %+v", state2)
	}
}

func TestDesktopDynamicRootInvalidatedOnRuntimeReplacement(t *testing.T) {
	f := newDesktopFixture(t)
	ticket, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := f.client.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	pickedRaw := filepath.Join(t.TempDir(), "DynamicRoot")
	if err := os.MkdirAll(pickedRaw, 0755); err != nil {
		t.Fatal(err)
	}
	f.bridge.nextPick = pickedRaw
	pickRes := f.apiJSON(http.MethodPost, "desktop/fs/pick-dir", `{}`, http.StatusOK)
	authorizedDir, _ := pickRes["path"].(string)
	if authorizedDir == "" || !slices.Contains(f.srv.allowedRoots(), authorizedDir) {
		t.Fatalf("动态授权失败: %+v allowed=%v", pickRes, f.srv.allowedRoots())
	}
	f.apiJSON(http.MethodPost, "fs/probe", mustMarshalJSON(t, M{"path": authorizedDir}), http.StatusOK)

	// 运行期将已授权目录替换为指向其他目录的符号链接/目录联接
	evilDir := filepath.Join(t.TempDir(), "Evil")
	if err := os.MkdirAll(evilDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(authorizedDir); err != nil {
		t.Fatal(err)
	}
	if err := createTestDirLink(authorizedDir, evilDir); err != nil {
		t.Skipf("当前环境无法创建符号链接/目录联接: %v", err)
	}
	if slices.Contains(f.srv.allowedRoots(), authorizedDir) || len(f.srv.dynamicRoots()) != 0 {
		t.Fatalf("运行期替换为链接后动态根目录必须立即失效: allowed=%v dynamic=%v", f.srv.allowedRoots(), f.srv.dynamicRoots())
	}
	f.apiJSON(http.MethodPost, "fs/probe", mustMarshalJSON(t, M{"path": authorizedDir}), http.StatusBadRequest)
	state := f.apiJSON(http.MethodGet, "desktop/state", "", http.StatusOK)
	if dyn, _ := state["dynamic_roots"].([]any); len(dyn) != 0 {
		t.Fatalf("替换后桌面状态不应继续暴露失效动态根目录: %+v", state)
	}
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusOK)
}

func TestDesktopRevokeChecksDisabledProfileReferences(t *testing.T) {
	f := newDesktopFixture(t)
	ticket, err := f.srv.IssueDesktopBootstrapTicket(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := f.client.Get(f.http.URL + "/api/desktop/bootstrap?ticket=" + ticket); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	pickedRaw := filepath.Join(t.TempDir(), "DisabledRefRoot")
	if err := os.MkdirAll(pickedRaw, 0755); err != nil {
		t.Fatal(err)
	}
	f.bridge.nextPick = pickedRaw
	pickRes := f.apiJSON(http.MethodPost, "desktop/fs/pick-dir", `{}`, http.StatusOK)
	authorizedDir, _ := pickRes["path"].(string)
	if authorizedDir == "" {
		t.Fatalf("动态授权失败: %+v", pickRes)
	}

	created := f.apiJSON(http.MethodPost, "profiles", `{"name":"停用副号"}`, http.StatusOK)
	profID, _ := created["id"].(string)
	if profID == "" {
		t.Fatal("创建副账号失败")
	}
	profSettings := f.apiJSON(http.MethodGet, "/a/"+profID+"/api/settings", "", http.StatusOK)
	profSettings["default_target"] = authorizedDir
	f.apiJSON(http.MethodPut, "/a/"+profID+"/api/settings", mustMarshalJSON(t, profSettings), http.StatusOK)
	f.apiJSON(http.MethodPut, "profiles/"+profID, `{"enabled":false}`, http.StatusOK)
	// 已停用账号的持久化配置仍引用该目录，必须拒绝撤销并返回 409 Conflict。
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusConflict)

	// 删除该账号后可正常撤销。
	f.apiJSON(http.MethodDelete, "profiles/"+profID, "", http.StatusOK)
	f.apiJSON(http.MethodDelete, "desktop/fs/roots", mustMarshalJSON(t, M{"root": authorizedDir}), http.StatusOK)
}

func TestDesktopGrantIdentitySurvivesSnapshotRebuild(t *testing.T) {
	f := newDesktopFixture(t)
	ctx := context.Background()
	parent := t.TempDir()
	dir := filepath.Join(parent, "媒体..归档")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	original, err := f.srv.AuthorizeDesktopRoot(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	stale := f.srv.allowedRoots()
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.probeWritable(dir, stale); err == nil {
		t.Fatal("旧路径列表放行了同名替换目录")
	}
	other, err := f.srv.AuthorizeDesktopRoot(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.srv.allowedRoots(), original) {
		t.Fatal("新增授权重新激活了被替换的目录")
	}
	if _, err := f.srv.RevokeDesktopRoot(ctx, other); err != nil {
		t.Fatal(err)
	}
	f.srv.initRoots()
	if slices.Contains(f.srv.allowedRoots(), original) {
		t.Fatal("重载授权重新激活了被替换的目录")
	}
	if _, err := f.srv.AuthorizeDesktopRoot(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.RevokeDesktopRoot(ctx, dir); err != nil {
		t.Fatal(err)
	}
}
