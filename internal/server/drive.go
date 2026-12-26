package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

const (
	driveStatusPending = "pending"
	driveStatusDone    = "done"
	driveStatusError   = "error"
	// 登录完成或失败后保留一段时间供前端查询结果，过期后自动回收内存。
	driveFinishedKeep = 10 * time.Minute
	// 未完成的设备登录在登录码过期后保留短暂宽限期即回收。
	driveExpiredGrace = 2 * time.Minute
)

type driveAuthorization struct {
	sync.Mutex
	devices map[string]*driveDeviceSession
}

type driveDeviceSession struct {
	loginID   string
	provider  string
	session   string
	url       string
	code      string
	expiresAt time.Time
	status    string
	errMsg    string
	accountID string
	finished  time.Time
	cancel    context.CancelFunc
}

// cleanupLocked 回收已完成较久或已过期未完成的设备登录会话，调用方须持有写锁。
func (a *driveAuthorization) cleanupLocked(now time.Time) {
	for id, s := range a.devices {
		if !s.finished.IsZero() {
			if now.Sub(s.finished) > driveFinishedKeep {
				s.cancel()
				delete(a.devices, id)
			}
			continue
		}
		if now.After(s.expiresAt.Add(driveExpiredGrace)) {
			s.cancel()
			delete(a.devices, id)
		}
	}
}

func newDriveLoginID() (string, error) {
	var b [18]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func (s *Server) driveService() *drive.Service {
	return &drive.Service{DB: s.db, Key: s.cfg.SecretKey, Proxy: s.proxyMgr}
}

func (s *Server) registerDrive(m *http.ServeMux) {
	m.HandleFunc("GET /api/drive", s.getDrive)
	m.HandleFunc("GET /api/drive/quotas", s.getDriveQuotas)
	m.HandleFunc("POST /api/drive/device/start", s.startDriveDevice)
	m.HandleFunc("GET /api/drive/device/{id}", s.getDriveDevice)
	m.HandleFunc("DELETE /api/drive/device/{id}", s.deleteDriveDevice)
	m.HandleFunc("PUT /api/drive/cache", s.putDriveCache)
	m.HandleFunc("PUT /api/drive/accounts/{id}", s.putDriveAccount)
	m.HandleFunc("DELETE /api/drive/accounts/{id}", s.deleteDriveAccount)
}

func (s *Server) getDrive(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.driveService().Load()
	if err != nil {
		fail(w, 400, err)
		return
	}
	sources, err := s.db.AllSources()
	if err != nil {
		fail(w, 500, err)
		return
	}
	// 仅返回公开展示字段，绝不回显 client secret、refresh token、password 与 secret_key。
	accounts := make([]M, 0, len(cfg.Accounts))
	for _, acc := range cfg.Accounts {
		accounts = append(accounts, driveStorageAccountView(acc))
	}
	srcItems := make([]M, 0, len(sources))
	for _, src := range sources {
		srcItems = append(srcItems, M{"id": src.ID, "title": src.Title, "peer": src.PeerKey})
	}
	respond(w, M{
		"cache":     cfg.Cache,
		"accounts":  accounts,
		"providers": drive.Providers(),
		"sources":   srcItems,
	}, nil)
}

func (s *Server) startDriveDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Provider  string `json:"provider"`
		ClientID  string `json:"client_id"`
		Secret    string `json:"secret"`
		AccountID string `json:"account_id"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	svc := s.driveService()
	acc := drive.Account{
		Provider: req.Provider,
		ClientID: req.ClientID,
		Secret:   req.Secret,
	}
	if req.AccountID != "" {
		cfg, err := svc.Load()
		if err != nil {
			fail(w, 400, err)
			return
		}
		idx := slices.IndexFunc(cfg.Accounts, func(a drive.Account) bool { return a.ID == req.AccountID })
		if idx < 0 {
			fail(w, http.StatusNotFound, errors.New("未找到指定的网盘账号"))
			return
		}
		existing := cfg.Accounts[idx]
		acc.ID = existing.ID
		acc.Provider = existing.Provider
		acc.RemoteID = existing.RemoteID
		acc.Folder = existing.Folder
		acc.Sources = append([]int64(nil), existing.Sources...)
		if acc.ClientID == "" {
			acc.ClientID = existing.ClientID
		}
		if acc.Secret == "" {
			acc.Secret = existing.Secret
		}
	}
	if acc.Provider != drive.ProviderGoogle && acc.Provider != drive.ProviderOneDrive {
		fail(w, 400, errors.New("不支持的网盘类型，仅支持 google 或 onedrive"))
		return
	}
	dev, err := svc.StartDevice(r.Context(), acc)
	if err != nil {
		fail(w, 400, err)
		return
	}
	loginID, err := newDriveLoginID()
	if err != nil {
		fail(w, 500, err)
		return
	}
	bgCtx, cancel := context.WithCancel(context.Background())
	sess := &driveDeviceSession{
		loginID:   loginID,
		provider:  acc.Provider,
		session:   auth.SessionID(r.Context()),
		url:       dev.URL,
		code:      dev.Code,
		expiresAt: dev.Expires,
		status:    driveStatusPending,
		cancel:    cancel,
	}
	s.driveAuth.Lock()
	if s.driveAuth.devices == nil {
		s.driveAuth.devices = make(map[string]*driveDeviceSession)
	}
	s.driveAuth.cleanupLocked(time.Now())
	s.driveAuth.devices[loginID] = sess
	s.driveAuth.Unlock()

	go s.waitDriveDevice(bgCtx, cancel, loginID, svc, dev, acc)

	respond(w, M{
		"login_id":   loginID,
		"provider":   sess.provider,
		"url":        sess.url,
		"code":       sess.code,
		"expires_at": sess.expiresAt,
	}, nil)
}

func (s *Server) waitDriveDevice(bgCtx context.Context, cancel context.CancelFunc, loginID string, svc *drive.Service, dev *drive.Device, startAcc drive.Account) {
	defer cancel()
	saved, err := dev.Wait(bgCtx)
	var savedAcc drive.Account
	if err == nil {
		s.driveAuth.Lock()
		active := s.driveAuth.devices[loginID] != nil && bgCtx.Err() == nil
		s.driveAuth.Unlock()
		if !active {
			return
		}
		// 若设备流未带回绑定信息，则回退沿用发起登录时的绑定设置。
		if saved.ID == "" {
			saved.ID = startAcc.ID
		}
		if len(saved.Sources) == 0 && len(startAcc.Sources) > 0 {
			saved.Sources = startAcc.Sources
		}
		savedAcc, err = svc.UpsertAccount(bgCtx, saved)
	}
	s.driveAuth.Lock()
	defer s.driveAuth.Unlock()
	sess := s.driveAuth.devices[loginID]
	if sess == nil {
		// 用户已取消并删除会话，不更新已移除对象的状态。
		return
	}
	sess.finished = time.Now()
	if err != nil {
		sess.status = driveStatusError
		if errors.Is(err, context.Canceled) {
			sess.errMsg = "登录已取消"
		} else {
			sess.errMsg = err.Error()
		}
		return
	}
	sess.status = driveStatusDone
	sess.accountID = savedAcc.ID
}

func (s *Server) getDriveDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.driveAuth.Lock()
	s.driveAuth.cleanupLocked(time.Now())
	sess := s.driveAuth.devices[id]
	if sess == nil || sess.session != auth.SessionID(r.Context()) {
		s.driveAuth.Unlock()
		fail(w, http.StatusNotFound, errors.New("登录会话不存在或已过期"))
		return
	}
	// 拷贝快照后再释放锁，避免读取过程中被后台 goroutine 并发修改。
	snapshot := *sess
	s.driveAuth.Unlock()

	respond(w, M{
		"login_id":   snapshot.loginID,
		"provider":   snapshot.provider,
		"status":     snapshot.status,
		"url":        snapshot.url,
		"code":       snapshot.code,
		"expires_at": snapshot.expiresAt,
		"error":      snapshot.errMsg,
		"account_id": snapshot.accountID,
	}, nil)
}

func (s *Server) deleteDriveDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.driveAuth.Lock()
	sess := s.driveAuth.devices[id]
	if sess == nil || sess.session != auth.SessionID(r.Context()) {
		s.driveAuth.Unlock()
		fail(w, http.StatusNotFound, errors.New("登录会话不存在或已过期"))
		return
	}
	sess.cancel()
	delete(s.driveAuth.devices, id)
	s.driveAuth.Unlock()
	respond(w, M{}, nil)
}

func (s *Server) putDriveCache(w http.ResponseWriter, r *http.Request) {
	var cache engine.StreamCache
	if err := decode(r, &cache); err != nil {
		fail(w, 400, err)
		return
	}
	if err := cache.Validate(); err != nil {
		fail(w, 400, err)
		return
	}
	err := s.driveService().Update(r.Context(), func(cfg *drive.Config) error {
		cfg.Cache = cache
		return nil
	})
	respond(w, M{}, err)
}

func (s *Server) putDriveAccount(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, 400, err)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) == nil {
		for _, k := range []string{"provider", "endpoint", "bucket", "username", "password", "access_key", "secret_key", "keep_secret", "folder", "region", "path_style", "email"} {
			if _, ok := raw[k]; ok {
				s.putDriveStorageAccount(w, r)
				return
			}
		}
	}
	id := r.PathValue("id")
	var req struct {
		Sources []int64 `json:"sources"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	allSources, err := s.db.AllSources()
	if err != nil {
		fail(w, 500, err)
		return
	}
	valid := make(map[int64]bool, len(allSources))
	for _, src := range allSources {
		valid[src.ID] = true
	}
	seen := make(map[int64]bool, len(req.Sources))
	for _, sid := range req.Sources {
		if seen[sid] {
			fail(w, 400, errors.New("订阅分配存在重复项，请刷新后重试"))
			return
		}
		seen[sid] = true
		if !valid[sid] {
			fail(w, 400, errors.New("所选订阅不存在或已删除，请刷新订阅列表"))
			return
		}
	}
	status := http.StatusBadRequest
	err = s.driveService().Update(r.Context(), func(cfg *drive.Config) error {
		idx := slices.IndexFunc(cfg.Accounts, func(a drive.Account) bool { return a.ID == id })
		if idx < 0 {
			status = http.StatusNotFound
			return errors.New("未找到指定的网盘账号")
		}
		usedByOther := make(map[int64]bool)
		for i, other := range cfg.Accounts {
			if i == idx {
				continue
			}
			for _, sid := range other.Sources {
				usedByOther[sid] = true
			}
		}
		for _, sid := range req.Sources {
			if usedByOther[sid] {
				return fmt.Errorf("订阅（ID: %d）已绑定到其他网盘账号，请先解绑后再分配", sid)
			}
		}
		selected := req.Sources
		if selected == nil {
			selected = []int64{}
		}
		cfg.Accounts[idx].Sources = selected
		return nil
	})
	if err != nil {
		fail(w, status, err)
		return
	}
	respond(w, M{}, nil)
}

func (s *Server) deleteDriveAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	status := http.StatusBadRequest
	err := s.driveService().Update(r.Context(), func(cfg *drive.Config) error {
		idx := slices.IndexFunc(cfg.Accounts, func(a drive.Account) bool { return a.ID == id })
		if idx < 0 {
			status = http.StatusNotFound
			return errors.New("未找到指定的网盘账号")
		}
		cfg.Accounts = append(cfg.Accounts[:idx], cfg.Accounts[idx+1:]...)
		return nil
	})
	if err != nil {
		fail(w, status, err)
		return
	}
	respond(w, M{}, nil)
}
