package redact

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestString(t *testing.T) {
	for _, tc := range [][2]string{
		{"socks5://alice:p%40ss@host:8888", "alice"},
		{"https://bob:xyz@localhost/", "xyz"},
		{"tel +86 138-1234-9876", "9876"},
		{"手机 13812349876", "9876"},
		{"验证码：72634", "72634"},
		{"login code is 82619", "82619"},
		{"2FA password: secret phrase", "phrase"},
		{"Desktop 锁屏密码=xyz", "xyz"},
		{"Cookie: a=alpha; b=beta", "beta"},
		{"Authorization: Bearer xyz", "xyz"},
		{"eyJhbGciOiJIUzI1NiJ9.e30.signature", "signature"},
		{"tg://login?token=abcd", "abcd"},
		{"tdl_session_token=abcd", "abcd"},
		{"telegram session: abcd", "abcd"},
		{"auth_key: abcd", "abcd"},
		{"phone_code=83292", "83292"},
		{"login_code: 83292", "83292"},
		{"TG_SESSION_STRING=abcd", "abcd"},
		{"{\"cookie\":\"a=secret; b=secret\"}", "secret"},
		{"admin_password_hash=opaque", "opaque"},
		{"云密码为：secret", "secret"},
		{"TDL_SESSION=secret;session_key=secret", "secret"},
		{"{\"secret_key\":\"one two\",\"ok\":true}", "two"},
		{"vless://11111111-2222-3333-4444-555555555555@example.com:443?pbk=REALITY_PUB_KEY&sid=deadbeef#HK", "11111111-2222"},
		{"vmess://eyJhZGQiOiJleGFtcGxlLmNvbSIsImlkIjoic2VjcmV0LXV1aWQifQ==", "eyJhZGQi"},
		{"trojan://my-trojan-pass@example.com:443?sni=example.com#SG", "my-trojan-pass"},
		{"ss://YWVzLTI1Ni1nY206c3MtcGFzcw==@example.com:8388#JP", "YWVzLTI1Ni1nY20"},
		{"hysteria2://hy2-secret-pwd@example.com:443?sni=example.com#US", "hy2-secret-pwd"},
		{"hy2://hy2-short-pwd@example.com:443#US", "hy2-short-pwd"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"},
		{"{\"proxy_url\":\"socks5://user:pass@127.0.0.1:1080\",\"ok\":true}", "pass"},
		{"{\"subscription_url\":\"https://sub.example.com/?token=abc123\",\"uuid\":\"1111-2222\"}", "abc123"},
		{"reality_key=super_reality_public_key", "super_reality_public_key"},
	} {
		if got := RedactString(tc[0]); strings.Contains(got, tc[1]) {
			t.Errorf("未脱敏 %q", got)
		}
	}
	if got := RedactString("msg_id=12345 status=ok"); got != "msg_id=12345 status=ok" {
		t.Error(got)
	}
}

func TestSensitiveKeys(t *testing.T) {
	for _, key := range []string{"2FA", "2faPassword", "JWTToken", "authKey", "tg_session", "tdl_session_string", "sessionID", "phoneCode", "admin_password_hash", "privateKey", "apiHash", "Desktop 锁屏密码", "云密码", "验证码", "密钥", "Cookie", "secret.key", "TelegramSessionToken"} {
		if got := RedactMap(map[string]any{key: "opaque"})[key]; got != mask {
			t.Errorf("%q 未正确脱敏 %v", key, got)
		}
	}
	var b bytes.Buffer
	slog.New(NewHandler(slog.NewJSONHandler(&b, nil))).WithGroup("cookie").Info("记录", "sid", "opaque")
	if strings.Contains(b.String(), "opaque") {
		t.Fatal(b.String())
	}
}

func TestMapAndHandler(t *testing.T) {
	m := map[string]any{"nested": []any{map[string]any{"two_factor_password": "sensitive"}}, "DesktopPassword": "sensitive", "code": 12345, "authKey": []byte("key"), "value": int64(42)}
	clean := RedactMap(m)
	if m["DesktopPassword"] != "sensitive" || clean["value"] != int64(42) || clean["code"] == 12345 || clean["authKey"] != "[REDACTED]" {
		t.Fatal(clean)
	}
	for _, jsonLog := range []bool{false, true} {
		var b bytes.Buffer
		var h slog.Handler = slog.NewTextHandler(&b, nil)
		if jsonLog {
			h = slog.NewJSONHandler(&b, nil)
		}
		logger := slog.New(NewHandler(h)).With("cookie", "sensitive").WithGroup("request")
		logger.Info("proxy http://sensitive:xyz@localhost", "fields", m, "info", struct{ SessionID string }{"sensitive"}, "err", errors.New("password=sensitive"), slog.Group("inner", "otp", "sensitive", "state", "ready"))
		if s := b.String(); strings.Contains(s, "sensitive") || !strings.Contains(s, "ready") || !strings.Contains(s, "localhost") {
			t.Error(s)
		}
	}
}

func TestSettingPairs(t *testing.T) {
	in := map[string]any{"key": "admin_password_hash", "value": "opaque"}
	if RedactMap(in)["value"] != mask {
		t.Error("键值配置泄露")
	}
	var b bytes.Buffer
	l := slog.New(NewHandler(slog.NewJSONHandler(&b, nil)))
	l.Info("配置", "setting", struct{ Key, Value string }{"jwt_token", "opaque"})
	l.Info("配置", "key", "proxy_password", "value", "opaque")
	l.With("key", "auth_key").Info("配置", "value", "opaque")
	l.Info("配置", slog.Group("entry", "key", "session_string", "value", "opaque"))
	if strings.Contains(b.String(), "opaque") {
		t.Fatal(b.String())
	}
}
