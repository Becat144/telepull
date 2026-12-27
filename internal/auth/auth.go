// Package auth 提供单管理员认证和可即时撤销的会话。
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
	"golang.org/x/crypto/bcrypt"
)

const (
	hashKey    = "admin_password_hash"
	versionKey = "token_version"
	// DesktopAutoLoginKey 记录桌面端首次启动是否允许免密自动登录；任何改密或重置事务都必须原子置为 "0"。
	DesktopAutoLoginKey = "desktop_auto_login"
	idle                = 24 * time.Hour
	absolute            = 7 * idle
)

var (
	ErrLocked      = errors.New("登录已锁定，请稍后再试")
	ErrCredentials = errors.New("管理员密码错误")
	ErrSession     = errors.New("会话无效或已过期")
)

type Claims struct {
	jwt.RegisteredClaims
	SessionID    string `json:"session_id"`
	TokenVersion int64  `json:"token_version"`
}

type Manager struct {
	db  *store.Store
	key []byte
	now func() time.Time
	// 单管理员全局计数，串行检查防止并发请求越过锁定阈值。
	loginMu      sync.Mutex
	failures     int
	lockedUntil  time.Time
	loginVersion int64
}

func New(db *store.Store, secret []byte) (*Manager, error) {
	if db == nil || len(secret) != 32 {
		return nil, errors.New("需要数据库和 32 字节主密钥")
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("tg-fnos-dl/jwt/hs256/v1"))
	return &Manager{db: db, key: mac.Sum(nil), now: time.Now}, nil
}

func HashPassword(password string) (string, error) {
	if password == "" {
		return "", ErrCredentials
	}
	b, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(b), err
}

func CheckPassword(hash, password string) bool {
	return len(password) > 0 && len(password) <= 72 && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

type settings interface {
	Setting(string) (store.Setting, error)
}

func version(s settings) (int64, error) {
	v, err := s.Setting(versionKey)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(v.Value, 10, 64)
	if err != nil || n <= 0 {
		return 0, ErrSession
	}
	return n, nil
}

func bump(tx *store.Tx) error {
	v, err := version(tx)
	if err != nil {
		return err
	}
	return tx.SaveSetting(store.Setting{Key: versionKey, Value: strconv.FormatInt(v+1, 10)})
}

func (m *Manager) Initialize(ctx context.Context, password string) error {
	return m.initialize(ctx, password, false)
}

// InitializeDesktop 将随机口令与免密标记一并提交，避免中断后无人知道初始口令。
func (m *Manager) InitializeDesktop(ctx context.Context, initial string) error {
	return m.initialize(ctx, initial, true)
}

func (m *Manager) initialize(ctx context.Context, password string, desktop bool) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	return m.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.Setting(hashKey); err == nil {
			return errors.New("管理员已初始化")
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.SaveSetting(store.Setting{Key: hashKey, Value: hash}); err != nil {
			return err
		}
		if desktop {
			if err := tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "1"}); err != nil {
				return err
			}
		}
		return tx.SaveSetting(store.Setting{Key: versionKey, Value: "1"})
	})
}

func (m *Manager) ChangePassword(ctx context.Context, old, password string) error {
	before, err := m.db.Setting(hashKey)
	if err != nil {
		return err
	}
	if !CheckPassword(before.Value, old) {
		return ErrCredentials
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	// 耗时的 bcrypt 放在事务外，提交前再次确认旧哈希没有变化。
	return m.db.Write(ctx, func(tx *store.Tx) error {
		current, err := tx.Setting(hashKey)
		if err != nil {
			return err
		}
		if current.Value != before.Value {
			return ErrCredentials
		}
		if err := tx.SaveSetting(store.Setting{Key: hashKey, Value: hash}); err != nil {
			return err
		}
		if err := bump(tx); err != nil {
			return err
		}
		// 改密与关闭桌面免密自动登录必须处于同一事务，避免写库失败后仍保留免密入口。
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "0"})
	})
}

// SetPasswordFromDesktopAutoLogin 仅允许在桌面首次启动且 desktop_auto_login=1 时免旧密码设置新密码，
// 并在同一事务内提升令牌代次、关闭免密自动登录。
func (m *Manager) SetPasswordFromDesktopAutoLogin(ctx context.Context, password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	err = m.db.Write(ctx, func(tx *store.Tx) error {
		row, err := tx.Setting(DesktopAutoLoginKey)
		if err != nil || row.Value != "1" {
			return ErrCredentials
		}
		if err := tx.SaveSetting(store.Setting{Key: hashKey, Value: hash}); err != nil {
			return err
		}
		if err := bump(tx); errors.Is(err, sql.ErrNoRows) {
			if err := tx.SaveSetting(store.Setting{Key: versionKey, Value: "1"}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "0"})
	})
	if err == nil {
		m.loginMu.Lock()
		m.failures, m.lockedUntil = 0, time.Time{}
		m.loginMu.Unlock()
	}
	return err
}

func (m *Manager) LogoutAll(ctx context.Context) error { return m.db.Write(ctx, bump) }

func revocationKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "revoked:" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// 同一会话的滑动续签沿用会话编号，只保存摘要，最长保留到绝对过期时间。
func (m *Manager) Logout(ctx context.Context) error {
	id := SessionID(ctx)
	if id == "" {
		return ErrSession
	}
	return m.db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.PruneRevocations(m.now().Add(-absolute).Unix()); err != nil {
			return err
		}
		return tx.SaveSetting(store.Setting{Key: revocationKey(id)})
	})
}

// ResetPassword 仅用于本机管理员恢复。密码与令牌代次在同一事务内更新。
func (m *Manager) ResetPassword(ctx context.Context, password string) error {
	if strings.TrimSpace(password) == "" {
		return ErrCredentials
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	err = m.db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.SaveSetting(store.Setting{Key: hashKey, Value: hash}); err != nil {
			return err
		}
		if err := bump(tx); errors.Is(err, sql.ErrNoRows) {
			if err := tx.SaveSetting(store.Setting{Key: versionKey, Value: "1"}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		// CLI 重置密码同样必须原子关闭桌面免密自动登录。
		return tx.SaveSetting(store.Setting{Key: DesktopAutoLoginKey, Value: "0"})
	})
	if err == nil {
		m.failures, m.lockedUntil = 0, time.Time{}
	}
	return err
}

func (m *Manager) Login(password string) (string, error) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	// 先读取代次，防止并发改密时旧密码签出新代次令牌。
	v, err := version(m.db)
	if err != nil {
		return "", err
	}
	// CLI 可能在独立进程中重置密码，旧代次的锁定不能延续到新密码。
	if m.loginVersion != v {
		m.loginVersion, m.failures, m.lockedUntil = v, 0, time.Time{}
	}
	if m.now().Before(m.lockedUntil) {
		return "", ErrLocked
	}
	hash, err := m.db.Setting(hashKey)
	if err != nil {
		return "", err
	}
	if !CheckPassword(hash.Value, password) {
		m.failures++
		if m.failures >= 5 {
			m.failures = 0
			m.lockedUntil = m.now().Add(5 * time.Minute)
			return "", ErrLocked
		}
		return "", ErrCredentials
	}
	m.failures = 0
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	c := Claims{SessionID: base64.RawURLEncoding.EncodeToString(id), TokenVersion: v}
	c.IssuedAt = jwt.NewNumericDate(m.now())
	return m.sign(&c)
}

// IssueSession 为已通过本机引导票据核验的桌面会话签发当前代次标准 JWT。
func (m *Manager) IssueSession() (string, error) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	v, err := version(m.db)
	if err != nil {
		return "", err
	}
	if _, err := m.db.Setting(hashKey); err != nil {
		return "", err
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	c := Claims{SessionID: base64.RawURLEncoding.EncodeToString(id), TokenVersion: v}
	c.IssuedAt = jwt.NewNumericDate(m.now())
	return m.sign(&c)
}

func (m *Manager) sign(c *Claims) (string, error) {
	exp := m.now().Add(idle)
	if deadline := c.IssuedAt.Add(absolute); exp.After(deadline) {
		exp = deadline
	}
	c.ExpiresAt = jwt.NewNumericDate(exp)
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(m.key)
}

func (m *Manager) Verify(token string) (*Claims, error) {
	c := new(Claims)
	_, err := jwt.ParseWithClaims(token, c, func(_ *jwt.Token) (any, error) { return m.key, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithTimeFunc(m.now), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || c.SessionID == "" || c.IssuedAt == nil || c.ExpiresAt.After(c.IssuedAt.Add(absolute)) {
		return nil, ErrSession
	}
	v, err := version(m.db)
	if err != nil {
		return nil, err
	}
	if v != c.TokenVersion {
		return nil, ErrSession
	}
	if _, err = m.db.Setting(revocationKey(c.SessionID)); !errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSession
	}
	return c, nil
}
