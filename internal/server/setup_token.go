package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

const (
	setupTokenFileName = "setup.token"
	setupTokenBytes    = 32
)

// setupTokenNeeded 仅在非桥接生产模式且无管理员时启用一次性初始化令牌保护。
func (s *Server) setupTokenNeeded() bool {
	return !s.child && !s.cfg.Desktop && s.missing() && s.cfg.AppEnv == "production" &&
		!s.hasDesktopBridge() && s.cfg.SetupAllowed(false)
}

func (s *Server) setupTokenPath() string {
	return filepath.Join(s.cfg.PkgVar, setupTokenFileName)
}

func generateSetupToken() (string, error) {
	var raw [setupTokenBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func validSetupToken(token string) bool {
	if token == "" {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(raw) == setupTokenBytes
}

// readExistingSetupToken 读取仍合法的持久化令牌；权限过宽、链接或内容非法时返回空串以重新生成。
func readExistingSetupToken(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("初始化令牌文件类型无效")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		return "", nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if !validSetupToken(token) {
		return "", nil
	}
	return token, nil
}

func writeSetupTokenFile(path, token string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("初始化令牌文件类型无效")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".setup-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, werr := io.WriteString(f, token)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s *Server) initSetupTokenIfNeeded() error {
	if !s.setupTokenNeeded() {
		return nil
	}
	path := s.setupTokenPath()
	token, err := readExistingSetupToken(path)
	if err != nil {
		return err
	}
	if token == "" {
		token, err = generateSetupToken()
		if err != nil {
			return err
		}
		if err := writeSetupTokenFile(path, token); err != nil {
			return err
		}
	}
	s.setupTokenMu.Lock()
	s.setupToken = token
	s.setupTokenMu.Unlock()
	// 容器可能经本机反向代理转发，所有 Docker 首次初始化都需要令牌，终端输出是运维用户获取令牌的唯一可信本地渠道。
	fmt.Fprintf(os.Stderr, "[TelePull] 首次启动尚未初始化管理员，请按页面提示输入初始化令牌 (文件: %s): %s\n", path, token)
	return nil
}

func (s *Server) requiresSetupToken(r *http.Request) bool {
	return !s.child && !s.cfg.Desktop && s.missing() && s.cfg.AppEnv == "production" &&
		!s.hasDesktopBridge() && (s.cfg.Platform == config.PlatformDocker || !isLoopbackRequest(r)) && s.cfg.SetupAllowed(false)
}

func (s *Server) verifySetupToken(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	s.setupTokenMu.Lock()
	expected := s.setupToken
	s.setupTokenMu.Unlock()
	if expected == "" || candidate == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(candidate)) == 1
}

// clearSetupToken 在管理员初始化成功后清除内存令牌并销毁令牌文件。
func (s *Server) clearSetupToken() {
	s.setupTokenMu.Lock()
	s.setupToken = ""
	s.setupTokenMu.Unlock()
	if err := os.Remove(s.setupTokenPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.audit("setup_token", err)
	}
}
