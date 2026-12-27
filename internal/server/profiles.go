package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const profileKey = "telegram_profiles_v1"

var profileID = regexp.MustCompile(`^[0-9a-f]{16}$`)

type profileSpec struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

type profileRuntime struct {
	server   *Server
	requests sync.WaitGroup
}

type profileRegistry struct {
	edit    sync.Mutex
	mu      sync.RWMutex
	specs   []profileSpec
	running map[string]*profileRuntime
}

func (s *Server) disconnectAdmin(sid string) {
	s.hub.disconnect(sid)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.flow != nil && (sid == "" || s.flow.owner == sid) {
		s.flow.cancel()
	}
}

// 先停止接收请求，再退出长连接和后台工作组，最后关闭这个账号的数据库。
func (p *profileRuntime) close() {
	p.server.cancel()
	p.requests.Wait()
	p.server.Close()
	_ = p.server.db.Close()
}

func (reg *profileRegistry) shutdown() {
	reg.edit.Lock()
	defer reg.edit.Unlock()
	reg.mu.Lock()
	running := reg.running
	reg.running = nil
	reg.mu.Unlock()
	for _, p := range running {
		p.close()
	}
}

// 账号前缀只用于接口和实时连接，页面和静态文件仍由原入口提供。
func (s *Server) serveProfile(w http.ResponseWriter, r *http.Request) bool {
	id, tail, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/a/"), "/")
	if !ok || (tail != "ws" && !strings.HasPrefix(tail, "api/")) {
		return false
	}
	reg := &s.profiles
	reg.mu.RLock()
	p := reg.running[id]
	if p != nil {
		p.requests.Add(1)
	}
	reg.mu.RUnlock()
	if p == nil {
		fail(w, 404, errors.New("账号不存在或已停用，请返回主账号"))
		return true
	}
	defer p.requests.Done()
	http.StripPrefix("/a/"+id, p.server.handler).ServeHTTP(w, r)
	return true
}

func (s *Server) restoreProfiles() error {
	reg := &s.profiles
	reg.running = make(map[string]*profileRuntime)
	reg.specs = []profileSpec{{ID: "main", Name: "主账号", Enabled: true}}
	row, err := s.db.Setting(profileKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if json.Unmarshal([]byte(row.Value), &reg.specs) != nil || len(reg.specs) == 0 || reg.specs[0].ID != "main" || !reg.specs[0].Enabled {
		return errors.New("Telegram 账号列表损坏")
	}
	seen := map[string]bool{}
	for _, spec := range reg.specs[1:] {
		if !profileID.MatchString(spec.ID) || seen[spec.ID] {
			return errors.New("Telegram 账号标识无效")
		}
		seen[spec.ID] = true
		if !spec.Enabled {
			continue
		}
		p, err := s.openProfile(spec.ID, false)
		if err != nil {
			s.audit("账号启动失败 "+spec.ID, err)
			continue
		}
		reg.running[spec.ID] = p
	}
	return nil
}

func (s *Server) openProfile(id string, create bool) (*profileRuntime, error) {
	c := s.cfg
	c.AllowedRoots = s.allowedRoots()
	c.AccessibleRoots = s.accessibleRoots()
	base := filepath.Join(c.PkgVar, "accounts")
	if err := config.EnsurePrivateDir(base); err != nil {
		return nil, err
	}
	c.PkgVar = filepath.Join(base, id)
	c.GatewayPrefix = ""
	dbPath := filepath.Join(c.PkgVar, "db", "app.db")
	if create {
		if err := os.Mkdir(c.PkgVar, 0700); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	for _, sub := range []string{"", "db", "tdl_home", "tmp", "logs"} {
		if err := config.EnsurePrivateDir(filepath.Join(c.PkgVar, sub)); err != nil {
			return nil, err
		}
	}
	if c.DefaultTarget != "" {
		c.DefaultTarget = filepath.Join(c.DefaultTarget, "Telegram-"+id)
		if create {
			dir, err := config.ValidateAllowedPath(c.DefaultTarget, c.AllowedRoots)
			if err != nil {
				return nil, err
			}
			if err = config.EnsureSharedDir(dir, filepath.Dir(dir)); err != nil {
				return nil, err
			}
		}
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = db.Close()
		}
	}()
	if create {
		state, err := proxy.LoadState(s.db, c.SecretKey)
		if err != nil {
			return nil, err
		}
		if err = proxy.SaveState(s.ctx, db, c.SecretKey, state.Profile, state.Catalog); err != nil {
			return nil, err
		}
	}
	var api engine.TelegramEngine
	switch s.api.Mode() {
	case "tdl":
		api, err = tdl.New(c, "")
	case "mock":
		n, _ := strconv.ParseInt(id[:8], 16, 64)
		api = mock.NewForUser(1000 + n)
	default:
		return nil, errors.New("当前引擎不支持多账号")
	}
	if err != nil {
		return nil, err
	}
	s.db.AddDownloadPeer(db)
	child, err := newRuntime(s.ctx, c, db, api, nil, proxy.Profile{}, proxy.Catalog{}, s.auth)
	if err != nil {
		return nil, err
	}
	if snap := s.roots.Load(); snap != nil {
		child.roots.Store(snap)
	}
	ok = true
	return &profileRuntime{server: child}, nil
}

func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	reg := &s.profiles
	reg.mu.RLock()
	specs := append([]profileSpec(nil), reg.specs...)
	running := make(map[string]*profileRuntime, len(reg.running))
	for id, p := range reg.running {
		running[id] = p
	}
	reg.mu.RUnlock()
	type summary struct {
		profileSpec
		Running     bool  `json:"running"`
		Online      bool  `json:"online"`
		UserID      int64 `json:"user_id"`
		Downloading int   `json:"downloading"`
		Pending     int   `json:"pending"`
	}
	items := make([]summary, 0, len(specs))
	for _, spec := range specs {
		v := summary{profileSpec: spec}
		runtime := s
		if spec.ID != "main" {
			p := running[spec.ID]
			if p == nil || p.server == nil {
				items = append(items, v)
				continue
			}
			runtime = p.server
		}
		v.Running = true
		runtime.mu.RLock()
		if runtime.sessions != nil {
			v.Online = true
			v.UserID = runtime.sessions.UserID()
		}
		runtime.mu.RUnlock()
		counts, _ := runtime.db.TaskCounts()
		v.Downloading, v.Pending = counts["downloading"], counts["pending"]
		items = append(items, v)
	}
	respond(w, items, nil)
}

func (s *Server) editProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    *string `json:"name"`
		Enabled *bool   `json:"enabled"`
	}
	if err := decode(r, &req); err != nil {
		fail(w, 400, err)
		return
	}
	reg := &s.profiles
	reg.edit.Lock()
	defer reg.edit.Unlock()
	if s.ctx.Err() != nil {
		fail(w, 503, errors.New("服务正在关闭"))
		return
	}
	reg.mu.RLock()
	specs := append([]profileSpec(nil), reg.specs...)
	reg.mu.RUnlock()
	id := r.PathValue("id")
	create := r.Method == http.MethodPost
	if create {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			fail(w, 500, err)
			return
		}
		id = hex.EncodeToString(buf[:])
		specs = append(specs, profileSpec{ID: id, Enabled: true})
	}
	idx := -1
	for i, v := range specs {
		if v.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		fail(w, 404, errors.New("账号不存在"))
		return
	}
	spec := &specs[idx]
	if req.Name != nil {
		spec.Name = strings.TrimSpace(*req.Name)
	}
	if spec.Name == "" || utf8.RuneCountInString(spec.Name) > 32 || strings.ContainsAny(spec.Name, "\r\n\t") {
		fail(w, 400, errors.New("请输入 1 到 32 个字符的账号备注"))
		return
	}
	for _, v := range specs {
		if v.ID != id && strings.EqualFold(v.Name, spec.Name) {
			fail(w, 409, errors.New("账号备注已存在"))
			return
		}
	}
	if req.Enabled != nil {
		spec.Enabled = *req.Enabled
	}
	if !spec.Enabled && (create || id == "main") {
		fail(w, 400, errors.New("不能停用主账号或新建账号"))
		return
	}
	// 统一锁序：先持有主服务 s.mu，再更新 s.profiles.mu，保证与桌面根目录撤销/广播严格互斥。
	s.mu.Lock()
	reg.mu.RLock()
	old := reg.running[id]
	reg.mu.RUnlock()
	var started *profileRuntime
	if spec.Enabled && id != "main" && old == nil {
		var err error
		started, err = s.openProfile(id, create)
		if err != nil {
			s.mu.Unlock()
			s.audit("账号启动失败", err)
			fail(w, 500, errors.New("账号启动失败，请检查存储目录和代理配置"))
			return
		}
	}
	data, _ := json.Marshal(specs)
	if err := s.db.Write(context.WithoutCancel(r.Context()), func(tx *store.Tx) error { return tx.SaveSetting(store.Setting{Key: profileKey, Value: string(data)}) }); err != nil {
		s.mu.Unlock()
		if started != nil {
			started.close()
		}
		fail(w, 500, err)
		return
	}
	reg.mu.Lock()
	reg.specs = specs
	if started != nil {
		reg.running[id] = started
	}
	if !spec.Enabled {
		delete(reg.running, id)
	}
	reg.mu.Unlock()
	s.mu.Unlock()
	if !spec.Enabled && old != nil {
		old.close()
	}
	respond(w, *spec, nil)
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	reg := &s.profiles
	reg.edit.Lock()
	defer reg.edit.Unlock()
	if s.ctx.Err() != nil {
		fail(w, 503, errors.New("服务正在关闭"))
		return
	}
	id := r.PathValue("id")
	if id == "main" {
		fail(w, 400, errors.New("不能删除主账号"))
		return
	}
	if !profileID.MatchString(id) {
		fail(w, 404, errors.New("账号不存在"))
		return
	}
	reg.mu.RLock()
	specs := append([]profileSpec(nil), reg.specs...)
	reg.mu.RUnlock()
	idx := -1
	for i, v := range specs {
		if v.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		fail(w, 404, errors.New("账号不存在"))
		return
	}
	nextSpecs := append(specs[:idx], specs[idx+1:]...)
	data, _ := json.Marshal(nextSpecs)
	s.mu.Lock()
	if err := s.db.Write(context.WithoutCancel(r.Context()), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: profileKey, Value: string(data)})
	}); err != nil {
		s.mu.Unlock()
		fail(w, 500, err)
		return
	}
	reg.mu.Lock()
	reg.specs = nextSpecs
	old := reg.running[id]
	delete(reg.running, id)
	reg.mu.Unlock()
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	// 仅清理该账号的私有运行数据目录（会话、数据库、缓存），绝不删除已下载的媒体文件。
	base := filepath.Join(s.cfg.PkgVar, "accounts")
	privateDir := filepath.Join(base, id)
	if info, err := os.Lstat(privateDir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		if cleaned, err := config.ValidateAllowedPath(privateDir, []string{base}); err == nil && cleaned != base {
			if err := os.RemoveAll(cleaned); err != nil {
				s.audit("账号目录清理失败 "+id, err)
			}
		}
	}
	// 若默认分配的媒体子目录完全为空，顺带清理空目录；有任何文件时 os.Remove 会安全保留。
	if s.cfg.DefaultTarget != "" {
		mediaDir := filepath.Join(s.cfg.DefaultTarget, "Telegram-"+id)
		if info, err := os.Lstat(mediaDir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			if cleaned, err := config.ValidateAllowedPath(mediaDir, s.allowedRoots()); err == nil {
				_ = os.Remove(cleaned)
			}
		}
	}
	respond(w, M{"deleted": id}, nil)
}

func (s *Server) profileDedup(w http.ResponseWriter, r *http.Request) {
	if r.Method == "PUT" {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if decode(r, &req) != nil || req.Enabled == nil {
			fail(w, 400, errors.New("请选择是否启用跨账号去重"))
			return
		}
		if err := s.db.SetGroupDedup(r.Context(), *req.Enabled); err != nil {
			fail(w, 500, err)
			return
		}
	}
	respond(w, map[string]bool{"enabled": s.db.GroupDedup()}, nil)
}
