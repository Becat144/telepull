package auth

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const CookieName = "tg_fnos_session"

func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func writeCookie(w http.ResponseWriter, r *http.Request, token string, c *Claims) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Path: "/", Value: token, Expires: c.ExpiresAt.Time,
		Secure: secure(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (m *Manager) SetCookie(w http.ResponseWriter, r *http.Request, token string) error {
	c, err := m.Verify(token)
	if err != nil {
		return err
	}
	writeCookie(w, r, token, c)
	return nil
}

type sessionKey struct{}

func SessionID(ctx context.Context) string {
	s, _ := ctx.Value(sessionKey{}).(string)
	return s
}

func (m *Manager) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(CookieName)
		if err != nil {
			http.Error(w, "需要登录", http.StatusUnauthorized)
			return
		}
		c, err := m.Verify(cookie.Value)
		if err != nil {
			http.Error(w, "需要登录", http.StatusUnauthorized)
			return
		}
		token, err := m.sign(c)
		if err != nil {
			http.Error(w, "无法续期", http.StatusInternalServerError)
			return
		}
		writeCookie(w, r, token, c)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, c.SessionID)))
	})
}

func sameOrigin(r *http.Request) bool {
	raw := r.Header.Get("Origin")
	fromReferer := raw == ""
	if fromReferer {
		raw = r.Referer()
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	if !fromReferer && (u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
		return false
	}
	if secure(r) {
		return u.Scheme == "https"
	}
	return u.Scheme == "http"
}

func csrfHeader(r *http.Request) bool {
	if r.Header.Get("X-Requested-With") == "XMLHttpRequest" {
		return true
	}
	cookie, err := r.Cookie("csrf_token")
	return err == nil && cookie.Value != "" && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(r.Header.Get("X-CSRF-Token"))) == 1
}

func CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if !sameOrigin(r) || !csrfHeader(r) {
				http.Error(w, "请求来源或验证头无效", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// 仅允许显式 HTTP(S) 主机和端口，阻止通配符、额外指令及路径注入。
var hostPattern = regexp.MustCompile(`^(?:[a-zA-Z0-9.-]+|\[[0-9a-fA-F:]+\])(?::[0-9]{1,5})?$`)

func FrameAncestors(trusted []string, next http.Handler) (http.Handler, error) {
	policy := "frame-ancestors 'self'"
	for _, origin := range trusted {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !hostPattern.MatchString(u.Host) || origin != u.Scheme+"://"+u.Host {
			return nil, &url.Error{Op: "校验嵌入来源", URL: "", Err: url.InvalidHostError("无效来源")}
		}
		policy += " " + origin
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		next.ServeHTTP(w, r)
	}), nil
}
