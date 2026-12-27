package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const (
	// desktopAutoLoginKey 保留局部别名兼容现有包内引用，真实常量由 auth 包导出。
	desktopAutoLoginKey   = auth.DesktopAutoLoginKey
	desktopCloseActionKey = "desktop_close_action"
	defaultBootstrapTTL   = 60 * time.Second
)

// DesktopCloseAction 表示桌面窗口点击关闭按钮时的行为策略。
type DesktopCloseAction string

const (
	DesktopCloseHide DesktopCloseAction = "hide"
	DesktopCloseQuit DesktopCloseAction = "quit"
)

func validDesktopCloseAction(a DesktopCloseAction) bool {
	return a == DesktopCloseHide || a == DesktopCloseQuit
}

// DesktopBridge 抽象桌面原生壳（如 Wails）向本地服务端注入的宿主交互能力（零 GUI 第三方依赖）。
type DesktopBridge interface {
	PickDirectory(ctx context.Context, defaultDir string) (string, error)
	RevealInFileManager(path string) error
	CloseAction() DesktopCloseAction
	SetCloseAction(action DesktopCloseAction) error
	// TrayAvailable 报告宿主系统托盘是否真实可用，不可用时关闭窗口只能退出。
	TrayAvailable() bool
}

// SetDesktopBridge 注入桌面宿主桥接实现，并自动将已持久化的窗口关闭偏好同步给宿主。
func (s *Server) SetDesktopBridge(b DesktopBridge) {
	s.desktopMu.Lock()
	s.desktop = b
	s.desktopMu.Unlock()
	if b == nil || s.db == nil {
		return
	}
	if row, err := s.db.Setting(desktopCloseActionKey); err == nil {
		act := DesktopCloseAction(strings.TrimSpace(row.Value))
		if validDesktopCloseAction(act) {
			_ = b.SetCloseAction(act)
		}
	}
}

// isDesktopAutoLoginEnabled 采用 Fail-Closed 语义：仅当桥接存在且明确持久化为 "1" 时才允许免密自动登录。
func (s *Server) isDesktopAutoLoginEnabled() bool {
	if !s.hasDesktopBridge() || s.db == nil {
		return false
	}
	row, err := s.db.Setting(auth.DesktopAutoLoginKey)
	return err == nil && row.Value == "1"
}

func (s *Server) desktopBridge() DesktopBridge {
	s.desktopMu.RLock()
	defer s.desktopMu.RUnlock()
	return s.desktop
}

func (s *Server) hasDesktopBridge() bool {
	return s.desktopBridge() != nil
}

// IssueDesktopBootstrapTicket 生成并登记一枚 256-bit 单次引导票据，供桌面 WebView 首跳免密换取同源会话。
func (s *Server) IssueDesktopBootstrapTicket(ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = defaultBootstrapTTL
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw[:])
	s.SetDesktopBootstrapTicket(ticket, ttl)
	return ticket, nil
}

// SetDesktopBootstrapTicket 登记指定的单次桌面引导票据及其有效时长。
func (s *Server) SetDesktopBootstrapTicket(ticket string, ttl time.Duration) {
	if ttl <= 0 {
		ttl = defaultBootstrapTTL
	}
	s.bootstrapMu.Lock()
	s.bootstrapTicket = strings.TrimSpace(ticket)
	if s.bootstrapTicket == "" {
		s.bootstrapExpires = time.Time{}
	} else {
		s.bootstrapExpires = time.Now().Add(ttl)
	}
	s.bootstrapMu.Unlock()
}

func (s *Server) consumeBootstrapTicket(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	s.bootstrapMu.Lock()
	defer s.bootstrapMu.Unlock()
	if s.bootstrapTicket == "" || candidate == "" {
		return false
	}
	if !s.bootstrapExpires.IsZero() && time.Now().After(s.bootstrapExpires) {
		s.bootstrapTicket = ""
		s.bootstrapExpires = time.Time{}
		return false
	}
	expectedHash := sha256.Sum256([]byte(s.bootstrapTicket))
	givenHash := sha256.Sum256([]byte(candidate))
	if subtle.ConstantTimeCompare(expectedHash[:], givenHash[:]) != 1 {
		return false
	}
	s.bootstrapTicket = ""
	s.bootstrapExpires = time.Time{}
	return true
}

func isLoopbackRequest(r *http.Request) bool {
	if r == nil || auth.IsGateway(r.Context()) {
		return false
	}
	for _, hdr := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		if strings.TrimSpace(r.Header.Get(hdr)) != "" {
			return false
		}
	}
	addr := strings.TrimSpace(r.RemoteAddr)
	if addr == "" {
		return false
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	} else {
		host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	}
	host, _, _ = strings.Cut(host, "%")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) registerDesktop(root, private *http.ServeMux) {
	root.HandleFunc("GET /api/desktop/bootstrap", s.desktopBootstrap)
	private.HandleFunc("GET /api/desktop/state", s.getDesktopState)
	private.HandleFunc("POST /api/desktop/fs/pick-dir", s.desktopPickDir)
	private.HandleFunc("DELETE /api/desktop/fs/roots", s.desktopRevokeRoot)
	private.HandleFunc("POST /api/desktop/fs/reveal", s.desktopRevealPath)
	private.HandleFunc("PUT /api/desktop/window/close-action", s.desktopPutCloseAction)
}

func (s *Server) requireDesktopBridge(w http.ResponseWriter) DesktopBridge {
	b := s.desktopBridge()
	if b == nil {
		fail(w, http.StatusNotFound, errors.New("当前非桌面窗口模式"))
		return nil
	}
	return b
}

func (s *Server) currentDesktopCloseAction(b DesktopBridge) DesktopCloseAction {
	if b != nil {
		if !b.TrayAvailable() {
			return DesktopCloseQuit
		}
		if act := b.CloseAction(); validDesktopCloseAction(act) {
			return act
		}
	}
	if row, err := s.db.Setting(desktopCloseActionKey); err == nil {
		act := DesktopCloseAction(strings.TrimSpace(row.Value))
		if validDesktopCloseAction(act) {
			return act
		}
	}
	return DesktopCloseHide
}

func (s *Server) desktopStatePayload(b DesktopBridge) M {
	platform := s.cfg.Platform
	if platform == "" {
		platform = "linux"
	}
	dyn := s.dynamicRoots()
	if dyn == nil {
		dyn = []string{}
	}
	return M{
		"desktop":        b != nil,
		"platform":       platform,
		"close_action":   s.currentDesktopCloseAction(b),
		"dynamic_roots":  dyn,
		"default_root":   s.defaultDesktopRoot(),
		"tray_available": b != nil && b.TrayAvailable(),
		"auto_login":     s.isDesktopAutoLoginEnabled(),
	}
}

func (s *Server) desktopBootstrap(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		fail(w, http.StatusForbidden, errors.New("桌面引导仅允许本机回环访问"))
		return
	}
	if s.requireDesktopBridge(w) == nil {
		return
	}
	ticket := r.URL.Query().Get("ticket")
	if !s.consumeBootstrapTicket(ticket) {
		fail(w, http.StatusUnauthorized, errors.New("桌面引导票据无效或已过期"))
		return
	}

	if s.isDesktopAutoLoginEnabled() && !s.missing() {
		token, err := s.auth.IssueSession()
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		// CLI 可能在首次检查与签发之间重置密码，签发后再检查可避免放行新代次会话。
		if !s.isDesktopAutoLoginEnabled() {
			clearDesktopCookies(w, r)
			http.Redirect(w, r, auth.CookiePath(r.Context()), http.StatusFound)
			return
		}
		var csrfBuf [32]byte
		if _, err := rand.Read(csrfBuf[:]); err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		if err := s.auth.SetCookie(w, r, token); err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "csrf_token",
			Path:     auth.CookiePath(r.Context()),
			Value:    base64.RawURLEncoding.EncodeToString(csrfBuf[:]),
			SameSite: http.SameSiteLaxMode,
			Secure:   secure(r),
			MaxAge:   7 * 86400,
		})
	} else {
		// 关闭免密或管理员尚未初始化时，主动清理 WebView 持久化的历史会话与 CSRF Cookie，防止绕过登录页。
		clearDesktopCookies(w, r)
	}
	http.Redirect(w, r, auth.CookiePath(r.Context()), http.StatusFound)
}

func clearDesktopCookies(w http.ResponseWriter, r *http.Request) {
	path := auth.CookiePath(r.Context())
	for _, name := range []string{auth.CookieName, "csrf_token"} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     path,
			MaxAge:   -1,
			Secure:   secure(r),
			HttpOnly: name == auth.CookieName,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func (s *Server) getDesktopState(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		fail(w, http.StatusForbidden, errors.New("桌面原生接口仅允许本机回环访问"))
		return
	}
	b := s.requireDesktopBridge(w)
	if b == nil {
		return
	}
	respond(w, s.desktopStatePayload(b), nil)
}

func (s *Server) desktopPickDir(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		fail(w, http.StatusForbidden, errors.New("桌面原生接口仅允许本机回环访问"))
		return
	}
	b := s.requireDesktopBridge(w)
	if b == nil {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
	}
	startDir := ""
	if raw := strings.TrimSpace(req.Path); raw != "" {
		if real, err := config.ValidateAllowedPath(raw, s.allowedRoots()); err == nil {
			if fi, stErr := os.Stat(real); stErr == nil && fi.IsDir() {
				startDir = real
			} else if parent := filepath.Dir(real); parent != real {
				if pfi, pErr := os.Stat(parent); pErr == nil && pfi.IsDir() {
					startDir = parent
				}
			}
		}
	}
	if startDir == "" {
		if def := s.defaultDesktopRoot(); def != "" {
			if fi, err := os.Stat(def); err == nil && fi.IsDir() {
				startDir = def
			}
		}
	}

	picked, err := b.PickDirectory(r.Context(), startDir)
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if strings.TrimSpace(picked) == "" {
		respond(w, M{"canceled": true}, nil)
		return
	}
	real, err := s.AuthorizeDesktopRoot(r.Context(), picked)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	writable := s.probeWritable(real, s.allowedRoots()) == nil
	respond(w, M{
		"canceled":   false,
		"path":       real,
		"authorized": true,
		"writable":   writable,
	}, nil)
}

func (s *Server) desktopRevokeRoot(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		fail(w, http.StatusForbidden, errors.New("桌面原生接口仅允许本机回环访问"))
		return
	}
	if s.requireDesktopBridge(w) == nil {
		return
	}
	var req struct {
		Root string `json:"root"`
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	target := strings.TrimSpace(req.Root)
	if target == "" {
		target = strings.TrimSpace(req.Path)
	}
	removed, err := s.RevokeDesktopRoot(r.Context(), target)
	switch {
	case errors.Is(err, errDesktopRootInUse):
		fail(w, http.StatusConflict, err)
		return
	case errors.Is(err, errDesktopRootNotFound):
		fail(w, http.StatusNotFound, err)
		return
	case err != nil:
		fail(w, http.StatusBadRequest, err)
		return
	}
	respond(w, M{"ok": true, "removed": removed}, nil)
}

func (s *Server) desktopRevealPath(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		fail(w, http.StatusForbidden, errors.New("桌面原生接口仅允许本机回环访问"))
		return
	}
	b := s.requireDesktopBridge(w)
	if b == nil {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	target := strings.TrimSpace(req.Path)
	if target == "" {
		fail(w, http.StatusBadRequest, errors.New("路径不能为空"))
		return
	}
	real, err := config.ValidateAllowedPath(target, s.allowedRoots())
	if err != nil {
		fail(w, http.StatusForbidden, err)
		return
	}
	if _, err := os.Stat(real); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fail(w, http.StatusNotFound, errors.New("目标路径不存在"))
			return
		}
		fail(w, http.StatusBadRequest, err)
		return
	}
	if err := b.RevealInFileManager(real); err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	respond(w, M{"ok": true}, nil)
}

func (s *Server) desktopPutCloseAction(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		fail(w, http.StatusForbidden, errors.New("桌面原生接口仅允许本机回环访问"))
		return
	}
	b := s.requireDesktopBridge(w)
	if b == nil {
		return
	}
	var req struct {
		CloseAction DesktopCloseAction `json:"close_action"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	if !validDesktopCloseAction(req.CloseAction) {
		fail(w, http.StatusBadRequest, errors.New("窗口关闭策略仅支持 hide 或 quit"))
		return
	}
	if req.CloseAction == DesktopCloseHide && !b.TrayAvailable() {
		fail(w, http.StatusBadRequest, errors.New("当前环境未启用系统托盘，窗口关闭策略不能设为 hide"))
		return
	}
	if err := b.SetCloseAction(req.CloseAction); err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{
			Key:   desktopCloseActionKey,
			Value: string(req.CloseAction),
		})
	}); err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	respond(w, s.desktopStatePayload(b), nil)
}
