package auth

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const CookieName = "tg_fnos_session"

type gatewayKey struct{}
type cookiePathKey struct{}

// WithGateway 标记经由飞牛原生 Unix 网关转发的请求及其基础路径。
func WithGateway(ctx context.Context, prefix string) context.Context {
	ctx = context.WithValue(ctx, gatewayKey{}, true)
	if prefix != "" {
		ctx = context.WithValue(ctx, cookiePathKey{}, prefix+"/")
	}
	return ctx
}

// IsGateway 报告请求是否来自本机私有 Unix 网关监听。
func IsGateway(ctx context.Context) bool {
	ok, _ := ctx.Value(gatewayKey{}).(bool)
	return ok
}

// CookiePath 返回会话与 CSRF Cookie 的作用路径；经由飞牛网关时限定在应用前缀下。
func CookiePath(ctx context.Context) string {
	if p, _ := ctx.Value(cookiePathKey{}).(string); p != "" {
		return p
	}
	return "/"
}

func secure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func writeCookie(w http.ResponseWriter, r *http.Request, token string, c *Claims) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Path: CookiePath(r.Context()), Value: token, Expires: c.ExpiresAt.Time,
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

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.TrimPrefix(strings.TrimSuffix(hostport, "]"), "[")
}

func hostMatches(originURL *url.URL, reqHost string, gateway bool) bool {
	if strings.EqualFold(originURL.Host, reqHost) {
		return true
	}
	if !gateway || reqHost == "" {
		return false
	}
	// 飞牛 nginx /app/ 网关使用 Host $host，会剥离非默认端口；仅对本机私有 Unix 网关的无端口 Host 按主机名核验。
	if _, _, err := net.SplitHostPort(reqHost); err == nil {
		return false
	}
	return strings.EqualFold(originURL.Hostname(), hostOnly(reqHost))
}

func schemeMatches(originScheme string, r *http.Request, gateway bool) bool {
	if secure(r) {
		return originScheme == "https"
	}
	if gateway {
		// 飞牛 nginx /app/ 网关在 HTTPS 端口和 FN Connect 下不会透传 X-Forwarded-Proto。
		return originScheme == "http" || originScheme == "https"
	}
	return originScheme == "http"
}

// CheckOrigin 严格校验 WebSocket 握手请求的 Origin 头。
func CheckOrigin(r *http.Request) bool {
	vals := r.Header.Values("Origin")
	if len(vals) != 1 || vals[0] == "" {
		return false
	}
	u, err := url.Parse(vals[0])
	if err != nil || u.User != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	gw := IsGateway(r.Context())
	return hostMatches(u, r.Host, gw) && schemeMatches(u.Scheme, r, gw)
}

func sameOrigin(r *http.Request) bool {
	raw := r.Header.Get("Origin")
	fromReferer := raw == ""
	if fromReferer {
		raw = r.Referer()
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" {
		return false
	}
	if !fromReferer && (u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
		return false
	}
	gw := IsGateway(r.Context())
	return hostMatches(u, r.Host, gw) && schemeMatches(u.Scheme, r, gw)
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
