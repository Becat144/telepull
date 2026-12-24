package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type fixture struct {
	*testing.T
	*Server
	base   string
	client *http.Client
	mock   *mock.Engine
}

func client() *http.Client {
	j, _ := cookiejar.New(nil)
	return &http.Client{Jar: j, Timeout: 10 * time.Second}
}

func newFixture(t *testing.T, env string) *fixture {
	t.Setenv("TRIM_PKGVAR", t.TempDir())
	t.Setenv("TRIM_DATA_SHARE_PATHS", t.TempDir())
	t.Setenv("ENGINE_MODE", "mock")
	t.Setenv("APP_ENV", env)
	c, e := config.Load()
	if e != nil {
		t.Fatal(e)
	}
	db, e := store.Open(filepath.Join(c.PkgVar, "db", "app.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	m := mock.New()
	s, e := New(context.Background(), c, db, m)
	if e != nil {
		t.Fatal(e)
	}
	h := httptest.NewServer(s)
	t.Cleanup(func() { h.Close(); s.Close() })
	return &fixture{t, s, h.URL, client(), m}
}

func (f *fixture) request(method, path, body string, status int) string {
	f.Helper()
	r, e := http.NewRequest(method, f.base+"/api/"+path, strings.NewReader(body))
	if e != nil {
		f.Fatal(e)
	}
	r.Header.Set("Origin", f.base)
	r.Header.Set("Content-Type", "application/json")
	if body != "csrf" {
		r.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	res, e := f.client.Do(r)
	if e != nil {
		f.Fatal(e)
	}
	defer res.Body.Close()
	b, e := io.ReadAll(res.Body)
	if e != nil || res.StatusCode != status || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		f.Fatalf("%s %s: %d %s %v", method, path, res.StatusCode, b, e)
	}
	return string(b)
}

const creds = `{"password":"test-12345"}`

func (f *fixture) login() { f.Helper(); f.request("POST", "auth/login", creds, 200) }
func (f *fixture) setup() { f.Helper(); f.request("POST", "auth/setup", creds, 200); f.login() }
func TestSetupBoundary(t *testing.T) {
	f := newFixture(t, "production")
	b := f.request("GET", "auth/status", "", 200)
	for _, v := range []string{`"setup_allowed":false`, `"setup_required":true`, `"transport_secure":false`} {
		if !strings.Contains(b, v) {
			t.Fatal(b)
		}
	}
	f.request("POST", "auth/setup", creds, 403)
	for _, path := range []string{"tasks", "dashboard", "logs/export", "unknown", "settings", "telegram/status"} {
		f.request("GET", path, "", 401)
	}
}

func TestCurrentLogoutAndLogoutAll(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	u, _ := url.Parse(f.base)
	replay := client()
	replay.Jar.SetCookies(u, f.client.Jar.Cookies(u))
	f.request("POST", "auth/logout", "{}", 200)
	f.client = replay
	f.request("GET", "dashboard", "", 401)
	f.login()
	first := f.client
	f.client = client()
	f.login()
	f.request("POST", "auth/logout-all", "{}", 200)
	f.client = first
	f.request("GET", "dashboard", "", 401)
}

func TestLoginPromptsAndDualBinding(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	owner := f.socket(f.base, 101)
	original := f.client
	f.client = client()
	f.login()
	other := f.client
	f.client = original
	f.request("POST", "telegram/login/code", "{}", 200)
	f.client = other
	f.request("POST", "telegram/login/input", `{"input":"ignored"}`, 403)
	f.request("POST", "telegram/login/cancel", "{}", 403)
	f.client = original
	owner.SetReadDeadline(time.Now().Add(6 * time.Second))
	for _, kind := range []string{"login_code_prompt", "login_code_prompt", "login_need_2fa", "login_done"} {
		for {
			var raw M
			if err := owner.ReadJSON(&raw); err != nil {
				t.Fatal(err)
			}
			eventType, _ := raw["type"].(string)
			if !strings.HasPrefix(eventType, "login_") {
				continue
			}
			if eventType != kind {
				t.Fatalf("提示顺序错误 %s", eventType)
			}
			break
		}
		if kind != "login_done" {
			f.request("POST", "telegram/login/input", `{"input":"local-input"}`, 200)
		}
	}
	f.mock.Accounts["download"] = 43
	f.request("PUT", "telegram/dual-session", `{"enabled":true}`, 400)
	if b := f.request("GET", "telegram/status", "", 200); !strings.Contains(b, `"dual_session":false`) || !strings.Contains(b, `"online":true`) {
		t.Fatal(b)
	}
	f.mock.Accounts["download"] = 42
	f.request("PUT", "telegram/dual-session", `{"enabled":true}`, 200)
	f.request("PUT", "telegram/dual-session", `{"enabled":false}`, 200)
	if b := f.request("GET", "telegram/status", "", 200); !strings.Contains(b, `"download_online":true`) {
		t.Fatal("关闭双会话不应注销下载账号", b)
	}
}

func TestConfigurationAndSecurityHeaders(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	f.request("PUT", "settings", `{"frame_ancestors":["https://nas.local; *"]}`, 400)
	f.request("PUT", "settings", `{"ffmpeg_path":"relative"}`, 400)
	f.request("PUT", "settings", `{"rule":{"exclude_regex":"["}}`, 400)
	f.request("PUT", "settings", `{"categories":{"enabled":true,"rules":[{"name":"../bad","tags":["a"]}]}}`, 400)
	f.request("PUT", "settings", `{"limit":5,"frame_ancestors":["https://nas.local:8000"],"categories":{"enabled":true,"fallback_mode":"uncategorized","uncategorized":"其他","rules":[{"name":"风光","tags":["#风景"]}]}}`, 200)
	if b := f.request("POST", "archive/reorg", `{"dry_run":true}`, 200); !strings.Contains(b, `"renamed":0`) {
		t.Fatal("整理接口返回异常", b)
	}
	if b := f.request("POST", "archive/discover-tags", `{"source_id":0}`, 200); !strings.Contains(b, `"scanned":0`) || !strings.Contains(b, `"tags":[]`) {
		t.Fatal("已下载标签提取接口返回异常", b)
	}
	f.request("PUT", "telegram/proxy", `{"proxy_url":"socks5://demo:hidden@127.0.0.1:1080"}`, 200)
	f.request("PUT", "telegram/proxy", `{"proxy_url":"file:///tmp"}`, 400)
	if b := f.request("GET", "telegram/status", "", 200); strings.Contains(b, "hidden") || strings.Contains(b, "demo") || !strings.Contains(b, "127.0.0.1:1080") || !strings.Contains(b, `"proxy_has_auth":true`) {
		t.Fatal("代理脱敏失败", b)
	}
	f.request("PUT", "telegram/proxy", `{"proxy_url":"socks5://127.0.0.1:7890","keep_auth":true}`, 200)
	if b := f.request("POST", "telegram/proxy/speed", `{}`, 200); !strings.Contains(b, `"speed_bps":`) || !strings.Contains(b, `"rtt_ms":`) {
		t.Fatal("代理测速接口异常", b)
	}
	restored := Server{cfg: f.cfg, db: f.db, api: mock.New()}
	if err := restored.loadSettings(); err != nil || restored.settings.Limit != 5 || !strings.Contains(restored.proxy, "demo:hidden@127.0.0.1:7890") {
		t.Fatal("配置还原或凭据保留失败", err, restored.proxy)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "https://localhost/api/auth/status", nil)
	f.Server.ServeHTTP(w, r)
	if w.Header().Get("Content-Security-Policy") != "frame-ancestors 'self' https://nas.local:8000" || w.Header().Get("X-Frame-Options") != "" || !strings.Contains(w.Body.String(), `"transport_secure":true`) {
		t.Fatal(w.Header(), w.Body)
	}
	f.request("POST", "telegram/login/desktop", `{"path":"../bad"}`, 400)
	f.request("POST", "telegram/login/desktop", `{"encrypted":true}`, 400)
}

func TestSessionRevocation(t *testing.T) {
	f := newFixture(t, "development")
	f.request("POST", "auth/setup", "csrf", 403)
	f.setup()
	f.request("POST", "auth/setup", creds, 403)
	first := f.client
	f.client = client()
	f.login()
	f.request("POST", "auth/logout-all", "csrf", 403)
	f.request("POST", "auth/password", `{"old_password":"test-12345","new_password":"changed-test-12345"}`, 200)
	f.client = first
	f.request("GET", "dashboard", "", 401)
	f.request("POST", "auth/login", creds, 401)
}

func (f *fixture) socket(origin string, status int) *websocket.Conn {
	f.Helper()
	u, _ := url.Parse(f.base)
	d := websocket.Dialer{Jar: f.client.Jar, HandshakeTimeout: 3 * time.Second}
	c, res, e := d.Dial("ws://"+u.Host+"/ws", http.Header{"Origin": {origin}})
	if res == nil || res.StatusCode != status {
		f.Fatalf("WS: %v %v", res, e)
	}
	if c != nil {
		f.Cleanup(func() { c.Close() })
	}
	return c
}

func TestPrivateLogin(t *testing.T) {
	f := newFixture(t, "development")
	f.socket(f.base, 401)
	f.setup()
	f.socket("https://other.example", 403)
	f.socket("", 403)
	other := f.socket(f.base, 101)
	f.client = client()
	f.login()
	owner := f.socket(f.base, 101)
	f.request("POST", "telegram/login/qr", "{}", 200)
	owner.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		var ev M
		if e := owner.ReadJSON(&ev); e != nil {
			t.Fatal(e)
		}
		if ev["type"] == "login_qr" {
			break
		}
	}
	other.SetReadDeadline(time.Now().Add(1200 * time.Millisecond))
	for {
		var ev M
		if e := other.ReadJSON(&ev); e != nil {
			if !os.IsTimeout(e) {
				t.Fatal(e)
			}
			break
		}
		if strings.HasPrefix(ev["type"].(string), "login_") {
			t.Fatal("跨会话泄露")
		}
	}
}

func TestPollToArchive(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	f.request("PUT", "telegram/proxy", `{"proxy_url":"socks5://manager:private-secret@localhost:1080"}`, 200)
	setting, e := f.db.Setting("proxy_url")
	if e != nil || !setting.Encrypted || strings.Contains(setting.Value, "private-secret") {
		t.Fatal("代理未加密")
	}
	f.request("POST", "telegram/dialogs/refresh", "{}", 200)
	f.request("POST", "sources", `{"peer_key":"channel:1","auto_watch":false}`, 200)
	f.request("POST", "sources/1/poll", "{}", 200)
	msgs := f.mock.Messages["channel:1"]
	m := msgs[1]
	m.MsgID = 5
	m.GroupedID = 0
	m.DocumentID = 600
	f.mock.Messages["channel:1"] = append(msgs, m)
	f.request("POST", "sources/1/poll", "{}", 200)
	end := time.Now().Add(15 * time.Second)
	for {
		var result struct{ Items []store.Task }
		b := f.request("GET", "tasks?source_id=1&status=completed", "", 200)
		if e := json.Unmarshal([]byte(b), &result); e != nil {
			t.Fatal(e)
		}
		if len(result.Items) == 1 {
			a := result.Items[0]
			if a.MsgID != 5 || !a.NFOGenerated {
				t.Fatal(b)
			}
			for _, p := range []string{a.FinalPath, strings.TrimSuffix(a.FinalPath, filepath.Ext(a.FinalPath)) + ".nfo"} {
				if _, e := os.Stat(p); e != nil {
					t.Fatal(e)
				}
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal(f.request("GET", "tasks", "", 200))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if b := f.request("GET", "dashboard", "", 200); !strings.Contains(b, `"completed":1`) {
		t.Fatal(b)
	}
	u, _ := url.Parse(f.base)
	for _, c := range f.client.Jar.Cookies(u) {
		if c.Name == auth.CookieName {
			e = f.db.Write(context.Background(), func(tx *store.Tx) error {
				return tx.Audit(store.AuditLog{Category: "test", Message: "socks5://manager:private-secret@localhost:1080 Cookie: leaked-cookie " + c.Value})
			})
			if e != nil {
				t.Fatal(e)
			}
			b := f.request("GET", "logs/export", "", 200)
			if !json.Valid([]byte(b)) || !strings.Contains(b, "REDACTED") || strings.Contains(b, "leaked-cookie") || strings.Contains(b, c.Value) || strings.Contains(b, "private-secret") {
				t.Fatal("诊断包无效或泄密")
			}
			return
		}
	}
	t.Fatal("未设置会话")
}

func TestGatewayPrefixAndWS(t *testing.T) {
	t.Setenv("TRIM_GATEWAY_PREFIX", "/app/tg-fnos-dl")
	f := newFixture(t, "development")
	f.setup()

	// 1. 不带尾斜杠的前缀应重定向到带尾斜杠的基础路径。
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "http://192.168.1.4/app/tg-fnos-dl?tab=1", nil)
	f.Server.ServeHTTP(w, r)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/app/tg-fnos-dl/?tab=1" {
		t.Fatalf("前缀重定向异常 %d %q", w.Code, w.Header().Get("Location"))
	}

	// 2. 直连 / 注入根 base，网关路径或网关上下文注入 /app/tg-fnos-dl/ base。
	for _, tc := range []struct {
		name, path string
		gateway    bool
		wantBase   string
	}{
		{"direct-root", "/", false, `<base href="/">`},
		{"prefix-root", "/app/tg-fnos-dl/", false, `<base href="/app/tg-fnos-dl/">`},
		{"gateway-stripped-root", "/", true, `<base href="/app/tg-fnos-dl/">`},
		{"gateway-prefixed-deep", "/app/tg-fnos-dl/settings", true, `<base href="/app/tg-fnos-dl/">`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "http://192.168.1.4"+tc.path, nil)
			if tc.gateway {
				req = req.WithContext(auth.WithGateway(req.Context(), "/app/tg-fnos-dl"))
			}
			f.Server.ServeHTTP(rec, req)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), tc.wantBase) || rec.Header().Get("Content-Security-Policy") != "frame-ancestors 'self'" {
				t.Fatalf("SPA 响应异常 %d %q %v", rec.Code, rec.Body.String(), rec.Header())
			}
		})
	}

	// 3. 模拟飞牛 nginx /app/ 网关剥离 Host 端口且不透传 X-Forwarded-Proto，登录、Cookie 作用域、WS 与登出均正常工作。
	gwLogin := httptest.NewRequest("POST", "http://192.168.1.4/app/tg-fnos-dl/api/auth/login", strings.NewReader(creds))
	gwLogin.Host = "192.168.1.4"
	gwLogin.Header.Set("Origin", "https://192.168.1.4:8599")
	gwLogin.Header.Set("X-Requested-With", "XMLHttpRequest")
	gwLogin = gwLogin.WithContext(auth.WithGateway(gwLogin.Context(), "/app/tg-fnos-dl"))
	rec := httptest.NewRecorder()
	f.Server.ServeHTTP(rec, gwLogin)
	if rec.Code != 200 {
		t.Fatalf("网关登录失败 %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Path != "/app/tg-fnos-dl/" {
			t.Fatalf("网关 Cookie Path 应限定在前缀下，实际 %q (%s)", c.Path, c.Name)
		}
		if c.Name == auth.CookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("缺少网关会话 Cookie")
	}

	// 4. 网关 WebSocket：合法同主机 HTTPS 来源成功升级，伪造外部来源被拒绝。
	gwServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "192.168.1.4"
		f.Server.ServeHTTP(w, r.WithContext(auth.WithGateway(r.Context(), "/app/tg-fnos-dl")))
	}))
	t.Cleanup(gwServer.Close)
	wsURL := "ws" + strings.TrimPrefix(gwServer.URL, "http") + "/app/tg-fnos-dl/ws"
	d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	badConn, badRes, _ := d.Dial(wsURL, http.Header{"Origin": {"https://evil.example"}, "Cookie": {sessionCookie.Name + "=" + sessionCookie.Value}})
	if badConn != nil {
		badConn.Close()
	}
	if badRes == nil || badRes.StatusCode != 403 {
		t.Fatalf("网关伪造 WS Origin 未拦截 %v", badRes)
	}
	okConn, okRes, err := d.Dial(wsURL, http.Header{"Origin": {"https://192.168.1.4:8599"}, "Cookie": {sessionCookie.Name + "=" + sessionCookie.Value}})
	if err != nil || okRes == nil || okRes.StatusCode != 101 {
		t.Fatalf("网关合法 WS 连接失败 %v %v", okRes, err)
	}
	okConn.Close()

	// 5. 网关登出使用相同前缀 Path 清除 Cookie。
	gwLogout := httptest.NewRequest("POST", "http://192.168.1.4/app/tg-fnos-dl/api/auth/logout", nil)
	gwLogout.Host = "192.168.1.4"
	gwLogout.Header.Set("Origin", "https://192.168.1.4:8599")
	gwLogout.Header.Set("X-Requested-With", "XMLHttpRequest")
	gwLogout.AddCookie(sessionCookie)
	gwLogout = gwLogout.WithContext(auth.WithGateway(gwLogout.Context(), "/app/tg-fnos-dl"))
	recLogout := httptest.NewRecorder()
	f.Server.ServeHTTP(recLogout, gwLogout)
	if recLogout.Code != 200 {
		t.Fatalf("网关登出失败 %d %s", recLogout.Code, recLogout.Body.String())
	}
	for _, c := range recLogout.Result().Cookies() {
		if c.Path != "/app/tg-fnos-dl/" || c.MaxAge >= 0 {
			t.Fatalf("网关登出未正确清理 Cookie %+v", c)
		}
	}
}
