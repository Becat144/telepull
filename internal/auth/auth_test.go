package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (*Manager, *time.Time) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	check(t, err)
	t.Cleanup(func() { check(t, db.Close()) })
	m, err := New(db, make([]byte, 32))
	check(t, err)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	check(t, m.Initialize(context.Background(), "initial"))
	return m, &now
}

func TestLockAndPassword(t *testing.T) {
	m, now := setup(t)
	if err := m.Initialize(context.Background(), "overwrite"); err == nil {
		t.Fatal("重复初始化覆盖密码")
	}
	a, err := m.db.Setting("admin_password_hash")
	check(t, err)
	if a.Value == "initial" || !CheckPassword(a.Value, "initial") || CheckPassword(a.Value, "bad") {
		t.Fatal("哈希校验失败")
	}
	for i := 0; i < 5; i++ {
		if _, err := m.Login("wrong"); err == nil {
			t.Fatal("错误密码登录")
		}
	}
	*now = now.Add(5*time.Minute - time.Second)
	if _, err := m.Login("initial"); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
	*now = now.Add(time.Second)
	_, err = m.Login("initial")
	check(t, err)
}

func TestResetPassword(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	check(t, err)
	defer db.Close()
	m, err := New(db, make([]byte, 32))
	check(t, err)
	check(t, m.ResetPassword(ctx, "initial"))
	token, err := m.Login("initial")
	check(t, err)
	for range 5 {
		_, err = m.Login("wrong")
	}
	if !errors.Is(err, ErrLocked) {
		t.Fatal("未锁定")
	}
	if m.ResetPassword(ctx, " ") == nil {
		t.Fatal("接受了空白密码")
	}
	check(t, m.ResetPassword(ctx, "next"))
	if _, err = m.Verify(token); !errors.Is(err, ErrSession) {
		t.Fatal("旧令牌仍有效")
	}
	if _, err = m.Login("initial"); !errors.Is(err, ErrCredentials) {
		t.Fatal("旧密码仍有效或未解除锁定", err)
	}
	_, err = m.Login("next")
	check(t, err)
	if v, err := version(db); err != nil || v != 2 {
		t.Fatal(v, err)
	}
}

func TestVersionAndForgery(t *testing.T) {
	m, _ := setup(t)
	token, err := m.Login("initial")
	check(t, err)
	c, err := m.Verify(token)
	check(t, err)
	if c.SessionID == "" || c.TokenVersion <= 0 {
		t.Fatal(c)
	}
	for _, method := range []jwt.SigningMethod{jwt.SigningMethodHS384, jwt.SigningMethodHS256} {
		key := m.key
		if method == jwt.SigningMethodHS256 {
			key = make([]byte, 32)
		}
		forged, err := jwt.NewWithClaims(method, c).SignedString(key)
		check(t, err)
		if _, err = m.Verify(forged); err == nil {
			t.Fatal("接受错误算法或密钥")
		}
	}
	if err = m.ChangePassword(context.Background(), "wrong", "second"); err == nil {
		t.Fatal("错误旧密码")
	}
	check(t, m.ChangePassword(context.Background(), "initial", "second"))
	if _, err = m.Verify(token); err == nil {
		t.Fatal("旧会话未失效")
	}
	newToken, err := m.Login("second")
	check(t, err)
	check(t, m.LogoutAll(context.Background()))
	if _, err = m.Verify(newToken); err == nil {
		t.Fatal("退出全部设备失败")
	}
	v, err := m.db.Setting("token_version")
	check(t, err)
	if v.Value != "3" {
		t.Fatal(v)
	}
}

func TestCookieAndSliding(t *testing.T) {
	m, now := setup(t)
	start := *now
	token, err := m.Login("initial")
	check(t, err)
	c, err := m.Verify(token)
	check(t, err)
	for _, tc := range []struct {
		url, proto string
		secure     bool
	}{
		{"http://nas/", "", false}, {"https://nas/", "", true}, {"http://nas/", "https", true},
	} {
		r := httptest.NewRequest("GET", tc.url, nil)
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		w := httptest.NewRecorder()
		check(t, m.SetCookie(w, r, token))
		cookie := w.Result().Cookies()[0]
		if cookie.Secure != tc.secure || cookie.SameSite != http.SameSiteLaxMode || !cookie.HttpOnly || !cookie.Expires.Equal(start.Add(24*time.Hour)) {
			t.Fatal(cookie)
		}
	}
	h := m.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if SessionID(r.Context()) != c.SessionID {
			t.Fatal("滑动续期改变了会话标识")
		}
		w.WriteHeader(204)
	}))
	request := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://nas/api", nil)
		r.AddCookie(&http.Cookie{Name: CookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if request("invalid").Code != 401 {
		t.Fatal("接受无效 Cookie")
	}
	original := token
	for i := 0; i < 7; i++ {
		*now = now.Add(23 * time.Hour)
		w := request(token)
		if w.Code != 204 {
			t.Fatal(i, w.Code)
		}
		cookie := w.Result().Cookies()[0]
		if cookie.Expires.After(start.Add(7 * 24 * time.Hour)) {
			t.Fatal("超过绝对上限")
		}
		token = cookie.Value
	}
	if request(original).Code != 401 {
		t.Fatal("过期未拦截")
	}
	*now = start.Add(7 * 24 * time.Hour)
	if request(token).Code != 401 {
		t.Fatal("绝对过期未拦截")
	}
}

func TestCSRFAndCSP(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h, err := FrameAncestors([]string{"https://fnos.test:5666"}, CSRF(next))
	check(t, err)
	for _, bad := range []string{"*", "https://*.example.org", "https://nas;script-src", "https://nas/path", "https://user@nas"} {
		if _, err := FrameAncestors([]string{bad}, next); err == nil {
			t.Fatal(bad)
		}
	}
	for _, tc := range []struct {
		method, origin, ref, header string
		want                        int
	}{
		{"GET", "", "", "", 204}, {"POST", "https://nas", "", "", 403}, {"DELETE", "", "", "xhr", 403},
		{"POST", "https://nas.evil", "https://nas/", "xhr", 403}, {"PUT", "http://nas", "", "xhr", 403},
		{"PATCH", "https://nas", "", "xhr", 204}, {"POST", "", "https://nas/x?q=1", "xhr", 204},
		{"POST", "https://nas", "", "csrf", 204}, {"POST", "https://nas", "", "mismatch", 403},
	} {
		r := httptest.NewRequest(tc.method, "https://nas/path", nil)
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Referer", tc.ref)
		if tc.header == "xhr" {
			r.Header.Set("X-Requested-With", "XMLHttpRequest")
		}
		if tc.header == "csrf" || tc.header == "mismatch" {
			r.AddCookie(&http.Cookie{Name: "csrf_token", Value: "csrf"})
			r.Header.Set("X-CSRF-Token", tc.header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'self' https://fnos.test:5666") {
			t.Fatal(tc, w.Code, w.Header())
		}
	}
}

func TestGatewayOriginAndCookiePath(t *testing.T) {
	next := CSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, tc := range []struct {
		name, host, origin string
		gateway            bool
		want               int
		wantWS             bool
	}{
		{"gateway-http-port", "192.168.1.4", "http://192.168.1.4:8499", true, 204, true},
		{"gateway-https-port", "192.168.1.4", "https://192.168.1.4:8599", true, 204, true},
		{"gateway-fnconnect-https", "nas.fnos.net", "https://nas.fnos.net", true, 204, true},
		{"gateway-ipv6", "[::1]", "https://[::1]:8599", true, 204, true},
		{"gateway-host-with-port-mismatch", "192.168.1.4:8499", "http://192.168.1.4:9999", true, 403, false},
		{"gateway-evil-host", "192.168.1.4", "https://192.168.1.4.evil.test", true, 403, false},
		{"direct-no-port-rejected", "192.168.1.4", "http://192.168.1.4:8499", false, 403, false},
		{"direct-https-on-http-rejected", "192.168.1.4:18880", "https://192.168.1.4:18880", false, 403, false},
		{"direct-exact-ok", "192.168.1.4:18880", "http://192.168.1.4:18880", false, 204, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://"+tc.host+"/api/auth/login", nil)
			r.Host = tc.host
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("X-Requested-With", "XMLHttpRequest")
			if tc.gateway {
				r = r.WithContext(WithGateway(r.Context(), "/app/tg-fnos-dl"))
			}
			w := httptest.NewRecorder()
			next.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("CSRF = %d，期望 %d", w.Code, tc.want)
			}
			if got := CheckOrigin(r); got != tc.wantWS {
				t.Fatalf("CheckOrigin = %v，期望 %v", got, tc.wantWS)
			}
		})
	}
	if CookiePath(context.Background()) != "/" {
		t.Fatal("直连默认 CookiePath 应为 /")
	}
	if got := CookiePath(WithGateway(context.Background(), "/app/tg-fnos-dl")); got != "/app/tg-fnos-dl/" {
		t.Fatalf("网关 CookiePath = %q", got)
	}
}

func TestIssueSession(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	check(t, err)
	defer db.Close()
	m, err := New(db, make([]byte, 32))
	check(t, err)

	// 未初始化管理员前拒绝签发会话
	if _, err := m.IssueSession(); err == nil {
		t.Fatal("未初始化管理员前不应签发会话")
	}
	check(t, m.Initialize(context.Background(), "desktop-random-secret"))
	tok, err := m.IssueSession()
	check(t, err)
	claims, err := m.Verify(tok)
	check(t, err)
	if claims.SessionID == "" || claims.TokenVersion != 1 {
		t.Fatalf("签发会话声明不符: %+v", claims)
	}
	// 改密提升代次后旧会话立即失效，新签发会话携带新代次
	check(t, m.ChangePassword(context.Background(), "desktop-random-secret", "user-new-pass"))
	if _, err := m.Verify(tok); !errors.Is(err, ErrSession) {
		t.Fatalf("改密后旧会话应失效: %v", err)
	}
	tok2, err := m.IssueSession()
	check(t, err)
	claims2, err := m.Verify(tok2)
	check(t, err)
	if claims2.TokenVersion != 2 {
		t.Fatalf("新签发会话代次应为 2，实际 %d", claims2.TokenVersion)
	}
}

func TestDesktopAutoLoginPasswordFlows(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "desktop-auth.db"))
	check(t, err)
	defer db.Close()
	m, err := New(db, make([]byte, 32))
	check(t, err)

	// 未显式开启桌面免密前不得免旧密码设密
	if err := m.SetPasswordFromDesktopAutoLogin(ctx, "first"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("未开启桌面免密时应拒绝 SetPasswordFromDesktopAutoLogin: %v", err)
	}
	check(t, m.InitializeDesktop(ctx, "initial"))
	row, err := db.Setting(DesktopAutoLoginKey)
	check(t, err)
	if row.Value != "1" {
		t.Fatalf("桌面初始化应同事务开启免密: %+v", row)
	}
	// 只接受精确的免密标记
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: " 1 "})
	}))
	if err := m.SetPasswordFromDesktopAutoLogin(ctx, "desktop-new"); !errors.Is(err, ErrCredentials) {
		t.Fatal("错误接受异常免密标记")
	}
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "1"})
	}))
	check(t, m.SetPasswordFromDesktopAutoLogin(ctx, "desktop-new"))
	row, err = db.Setting(DesktopAutoLoginKey)
	check(t, err)
	if strings.TrimSpace(row.Value) != "0" {
		t.Fatalf("免密设密后必须关闭桌面免密: %+v", row)
	}
	if _, err := m.Login("desktop-new"); err != nil {
		t.Fatalf("免密设置的新密码无法登录: %v", err)
	}
	if err := m.SetPasswordFromDesktopAutoLogin(ctx, "again"); !errors.Is(err, ErrCredentials) {
		t.Fatalf("免密关闭后再次调用应拒绝: %v", err)
	}

	// 主动改密与 ResetPassword 均须在同一事务内关闭桌面免密
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "1"})
	}))
	check(t, m.ChangePassword(ctx, "desktop-new", "changed"))
	row, err = db.Setting(DesktopAutoLoginKey)
	check(t, err)
	if strings.TrimSpace(row.Value) != "0" {
		t.Fatalf("改密后桌面免密必须关闭: %+v", row)
	}
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "1"})
	}))
	check(t, m.ResetPassword(ctx, "reset-pw"))
	row, err = db.Setting(DesktopAutoLoginKey)
	check(t, err)
	if strings.TrimSpace(row.Value) != "0" {
		t.Fatalf("重置密码后桌面免密必须关闭: %+v", row)
	}
}
