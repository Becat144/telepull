package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const desktopAuthorizedRootsKey = "desktop_authorized_roots_v2"

var (
	errDesktopRootInUse    = errors.New("该授权目录仍被默认下载目录、订阅源、路由规则或存储池引用，请先调整相关配置后再移除")
	errDesktopRootNotFound = errors.New("未找到该动态授权目录")
)

// 只恢复带有原始目录身份的授权。旧版仅含路径的记录须重新选择。
type rootGrant struct {
	Path     string
	Identity string
}

type rootsSnapshot struct {
	PkgVar        string
	Allowed       []string
	Accessible    []string
	Dynamic       []string
	DynamicStates []rootGrant
}

func sameOSPath(a, b string) bool {
	ca := filepath.Clean(strings.TrimSpace(a))
	cb := filepath.Clean(strings.TrimSpace(b))
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func pathEqualOrUnderRoot(target, root string) bool {
	ct := filepath.Clean(strings.TrimSpace(target))
	cr := filepath.Clean(strings.TrimSpace(root))
	if ct == "" || cr == "" {
		return false
	}
	if sameOSPath(ct, cr) {
		return true
	}
	if eval, err := filepath.EvalSymlinks(ct); err == nil {
		ct = filepath.Clean(eval)
		if sameOSPath(ct, cr) {
			return true
		}
	}
	prefix := cr
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return len(ct) > len(prefix) && strings.EqualFold(ct[:len(prefix)], prefix)
	}
	return strings.HasPrefix(ct, prefix)
}

func containsOSPath(list []string, target string) bool {
	for _, item := range list {
		if sameOSPath(item, target) {
			return true
		}
	}
	return false
}

func canonicalizeStaticRoot(raw string) string {
	clean := filepath.Clean(strings.TrimSpace(raw))
	if clean == "" || clean == "." {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(eval)
	}
	return clean
}

func (s *Server) staticBaselineRoots() (allowed []string, accessible []string) {
	for _, raw := range s.cfg.AllowedRoots {
		r := canonicalizeStaticRoot(raw)
		if r != "" && !containsOSPath(allowed, r) {
			allowed = append(allowed, r)
		}
	}
	for _, raw := range s.cfg.AccessibleRoots {
		r := canonicalizeStaticRoot(raw)
		if r != "" && !containsOSPath(accessible, r) {
			accessible = append(accessible, r)
		}
	}
	return allowed, accessible
}

func (s *Server) buildRootsSnapshot(dynamicCandidates []rootGrant) *rootsSnapshot {
	staticAllowed, staticAccessible := s.staticBaselineRoots()
	allowed := slices.Clone(staticAllowed)
	accessible := slices.Clone(staticAccessible)
	dynamic := make([]string, 0, len(dynamicCandidates))
	states := make([]rootGrant, 0, len(dynamicCandidates))

	for _, grant := range dynamicCandidates {
		raw := grant.Path
		real, err := config.ValidateDynamicRoot(raw, s.cfg.PkgVar)
		if err != nil || !sameOSPath(raw, real) {
			// 外置盘离线、目录已被删除或已被替换为符号链接/Junction 时跳过激活，不阻断服务启动。
			continue
		}
		info, err := config.RealDirectory(real)
		if err != nil {
			continue
		}
		identity, err := directoryIdentity(real, info)
		if err != nil || identity == "" || identity != grant.Identity {
			continue
		}
		if !containsOSPath(staticAllowed, real) && !containsOSPath(dynamic, real) {
			dynamic = append(dynamic, real)
			states = append(states, grant)
		}
		if !containsOSPath(allowed, real) {
			allowed = append(allowed, real)
		}
		if !containsOSPath(accessible, real) {
			accessible = append(accessible, real)
		}
	}
	if allowed == nil {
		allowed = []string{}
	}
	if accessible == nil {
		accessible = []string{}
	}
	return &rootsSnapshot{
		PkgVar:        s.cfg.PkgVar,
		Allowed:       allowed,
		Accessible:    accessible,
		Dynamic:       dynamic,
		DynamicStates: states,
	}
}

// filterSnapshotRoots 在每次读取时复核动态授权根目录身份；被替换、重定向或失效后立即从允许列表剔除。
func (s *Server) filterSnapshotRoots(snap *rootsSnapshot) (allowed []string, accessible []string, dynamic []string) {
	if snap == nil {
		return nil, nil, nil
	}

	if len(snap.Dynamic) == 0 && len(snap.DynamicStates) == 0 {
		return slices.Clone(snap.Allowed), slices.Clone(snap.Accessible), []string{}
	}
	validPaths := make([]string, 0, len(snap.DynamicStates))
	for _, st := range snap.DynamicStates {
		if st.Identity == "" || strings.TrimSpace(st.Path) == "" {
			continue
		}
		current, err := config.RealDirectory(st.Path)
		if err != nil {
			continue
		}
		identity, err := directoryIdentity(st.Path, current)
		if err != nil || st.Identity != identity {
			continue
		}
		if err := config.ValidateDynamicRootRuntime(st.Path, snap.PkgVar); err != nil {
			continue
		}

		validPaths = append(validPaths, st.Path)
	}
	var invalid []string
	for _, p := range snap.Dynamic {
		if !containsOSPath(validPaths, p) {
			invalid = append(invalid, p)
		}
	}
	// 快照中记录为动态但缺少身份信息的条目同样按失效处理，采用 Fail-Closed 策略。
	for _, st := range snap.DynamicStates {
		if !containsOSPath(validPaths, st.Path) && !containsOSPath(invalid, st.Path) {
			invalid = append(invalid, st.Path)
		}
	}
	filterList := func(list []string) []string {
		out := make([]string, 0, len(list))
		for _, r := range list {
			if containsOSPath(invalid, r) {
				continue
			}
			out = append(out, r)
		}
		return out
	}
	return filterList(snap.Allowed), filterList(snap.Accessible), append([]string{}, validPaths...)
}

func (s *Server) loadPersistedDesktopRootsList() ([]rootGrant, error) {
	row, err := s.db.Setting(desktopAuthorizedRootsKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(row.Value)
	if trimmed == "" {
		return nil, nil
	}
	var list []rootGrant
	if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Server) savePersistedDesktopRootsList(ctx context.Context, list []rootGrant) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{
			Key:   desktopAuthorizedRootsKey,
			Value: string(b),
		})
	})
}

func (s *Server) initRoots() {
	var persisted []rootGrant
	if !s.child && s.cfg.IsDesktop() && s.db != nil {
		persisted, _ = s.loadPersistedDesktopRootsList()
	}
	s.roots.Store(s.buildRootsSnapshot(persisted))
}

func (s *Server) allowedRoots() []string {
	if snap := s.roots.Load(); snap != nil {
		allowed, _, _ := s.filterSnapshotRoots(snap)
		return allowed
	}
	return slices.Clone(s.cfg.AllowedRoots)
}

func (s *Server) accessibleRoots() []string {
	if snap := s.roots.Load(); snap != nil {
		_, accessible, _ := s.filterSnapshotRoots(snap)
		return accessible
	}
	return slices.Clone(s.cfg.AccessibleRoots)
}

func (s *Server) dynamicRoots() []string {
	if snap := s.roots.Load(); snap != nil {
		_, _, dynamic := s.filterSnapshotRoots(snap)
		return dynamic
	}
	return []string{}
}

func (s *Server) defaultDesktopRoot() string {
	if s.cfg.DefaultTarget != "" {
		return canonicalizeStaticRoot(s.cfg.DefaultTarget)
	}
	staticAllowed, staticAccessible := s.staticBaselineRoots()
	if len(staticAccessible) > 0 {
		return staticAccessible[0]
	}
	if len(staticAllowed) > 0 {
		return staticAllowed[0]
	}
	return ""
}

// propagateRootsSnapshotLocked 在持有 s.mu 时原子更新本账号与全部运行中子账号的根目录快照。
// 统一锁序：s.mu -> s.profiles.mu，子账号注册/注销必须遵循相同顺序。
func (s *Server) propagateRootsSnapshotLocked(snap *rootsSnapshot) {
	s.roots.Store(snap)
	s.profiles.mu.RLock()
	running := make([]*profileRuntime, 0, len(s.profiles.running))
	for _, p := range s.profiles.running {
		if p != nil && p.server != nil {
			running = append(running, p)
		}
	}
	s.profiles.mu.RUnlock()
	for _, p := range running {
		p.server.roots.Store(snap)
	}
}

func (s *Server) propagateRootsSnapshot(snap *rootsSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.propagateRootsSnapshotLocked(snap)
}

// AuthorizeDesktopRoot 校验、持久化并热激活用户在原生目录对话框中选中的新根目录。
func (s *Server) AuthorizeDesktopRoot(ctx context.Context, pickedDir string) (string, error) {
	real, err := config.ValidateDynamicRoot(pickedDir, s.cfg.PkgVar)
	if err != nil {
		return "", err
	}
	s.rootsMu.Lock()
	defer s.rootsMu.Unlock()

	staticAllowed, _ := s.staticBaselineRoots()
	if containsOSPath(staticAllowed, real) {
		return real, nil
	}

	persisted, err := s.loadPersistedDesktopRootsList()
	if err != nil {
		return "", err
	}
	info, err := config.RealDirectory(real)
	if err != nil {
		return "", err
	}
	identity, err := directoryIdentity(real, info)
	if err != nil {
		return "", err
	}
	persisted = slices.DeleteFunc(persisted, func(g rootGrant) bool { return sameOSPath(g.Path, real) })
	persisted = append(persisted, rootGrant{Path: real, Identity: identity})
	snap := s.buildRootsSnapshot(persisted)
	if !containsOSPath(snap.Dynamic, real) {
		return "", errors.New("授权期间目录发生变化，请重新选择")
	}
	if err := s.savePersistedDesktopRootsList(context.WithoutCancel(ctx), persisted); err != nil {
		return "", err
	}
	s.propagateRootsSnapshot(snap)
	return real, nil
}

func pathReferencesRevokedRoot(p, revokedRoot string, currentAllowed, remainingAllowed []string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	if pathEqualOrUnderRoot(p, revokedRoot) {
		return true
	}
	if _, err := config.ValidateAllowedPath(p, currentAllowed); err == nil {
		if _, errAfter := config.ValidateAllowedPath(p, remainingAllowed); errAfter != nil {
			return true
		}
	}
	return false
}

func referencesRootInData(db *store.Store, defaultTarget string, routingRules []ruleengine.RoutingRule, target string, currentAllowed, remainingAllowed []string) (bool, error) {
	if pathReferencesRevokedRoot(defaultTarget, target, currentAllowed, remainingAllowed) {
		return true, nil
	}
	for _, rule := range routingRules {
		if pathReferencesRevokedRoot(rule.Target.TargetDir, target, currentAllowed, remainingAllowed) {
			return true, nil
		}
	}
	sources, err := db.Sources()
	if err != nil {
		return false, err
	}
	for _, src := range sources {
		if src.Deleted {
			continue
		}
		if pathReferencesRevokedRoot(src.TargetDir, target, currentAllowed, remainingAllowed) {
			return true, nil
		}
		if strings.TrimSpace(src.RoutingRulesJSON) != "" {
			rc, err := ruleengine.ParseSourceRouting(src.RoutingRulesJSON)
			if err != nil {
				return false, err
			}
			for _, rule := range rc.Rules {
				if pathReferencesRevokedRoot(rule.Target.TargetDir, target, currentAllowed, remainingAllowed) {
					return true, nil
				}
			}
		}
	}
	bundles, err := db.ListPoolBundles()
	if err != nil {
		return false, err
	}
	for _, b := range bundles {
		for _, m := range b.Members {
			if pathReferencesRevokedRoot(m.RootPath, target, currentAllowed, remainingAllowed) {
				return true, nil
			}
		}
	}
	policy, err := loadRetentionPolicyFromDB(db)
	if err != nil {
		return false, err
	}
	if policy.TrashDir != "" && pathReferencesRevokedRoot(policy.TrashDir, target, currentAllowed, remainingAllowed) {
		return true, nil
	}
	return false, nil
}

func (s *Server) runtimeReferencesRoot(rt *Server, target string, currentAllowed, remainingAllowed []string) (bool, error) {
	rt.mu.RLock()
	defaultTarget := rt.settings.DefaultTarget
	routingRules := slices.Clone(rt.settings.Routing.Rules)
	rt.mu.RUnlock()
	return referencesRootInData(rt.db, defaultTarget, routingRules, target, currentAllowed, remainingAllowed)
}

// disabledProfileReferencesRoot 只读打开未运行（已停用）子账号数据库，检查其持久化配置是否仍引用待撤销目录。
func (s *Server) disabledProfileReferencesRoot(id, target string, currentAllowed, remainingAllowed []string) (bool, error) {
	dbPath := filepath.Join(s.cfg.PkgVar, "accounts", id, "db", "app.db")
	db, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return false, err
	}
	defer db.Close()

	fallbackTarget := ""
	if strings.TrimSpace(s.cfg.DefaultTarget) != "" {
		fallbackTarget = filepath.Join(s.cfg.DefaultTarget, "Telegram-"+id)
	}
	settings := Settings{
		Rule:          ruleengine.DefaultRule(),
		Categories:    ruleengine.DefaultCategoryConfig(),
		Routing:       ruleengine.DefaultRoutingConfig(),
		DefaultTarget: fallbackTarget,
	}
	row, err := db.Setting("web_settings")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if strings.TrimSpace(row.Value) != "" {
			if err := json.Unmarshal([]byte(row.Value), &settings); err != nil {
				return false, err
			}
		}
		settings.Categories = settings.Categories.Normalize()
		settings.Routing = settings.Routing.Normalize()
		if len(settings.Routing.Rules) == 0 && settings.Routing.FallbackMode == "none" &&
			len(settings.Routing.ExcludeTags) == 0 && settings.Routing.TagIngestMode == "all" && settings.Categories.Enabled {
			settings.Routing = ruleengine.RoutingFromCategories(settings.Categories)
		}
	}
	return referencesRootInData(db, settings.DefaultTarget, settings.Routing.Rules, target, currentAllowed, remainingAllowed)
}

// RevokeDesktopRoot 移除不再被引用的一条桌面动态授权根目录并热更新运行时快照。
func (s *Server) RevokeDesktopRoot(ctx context.Context, dir string) (string, error) {
	raw := strings.TrimSpace(dir)
	if raw == "" || !filepath.IsAbs(raw) || config.HasParentSegment(raw) {
		return "", errors.New("授权目录路径无效")
	}
	rawClean := filepath.Clean(raw)
	candidate := rawClean
	if eval, err := filepath.EvalSymlinks(candidate); err == nil {
		candidate = filepath.Clean(eval)
	}

	s.rootsMu.Lock()
	defer s.rootsMu.Unlock()

	// 先获取主服务写锁，使根目录撤销、子账号创建与广播应用严格串行。
	s.mu.Lock()
	defer s.mu.Unlock()

	staticAllowed, _ := s.staticBaselineRoots()
	if containsOSPath(staticAllowed, candidate) || containsOSPath(staticAllowed, rawClean) ||
		sameOSPath(s.defaultDesktopRoot(), candidate) || sameOSPath(s.defaultDesktopRoot(), rawClean) {
		return "", errDesktopRootInUse
	}

	persisted, err := s.loadPersistedDesktopRootsList()
	if err != nil {
		return "", err
	}
	activeDynamic := s.dynamicRoots()

	matched := ""
	for _, p := range activeDynamic {
		if sameOSPath(p, candidate) || sameOSPath(p, rawClean) {
			matched = p
			break
		}
	}
	if matched == "" {
		for _, grant := range persisted {
			p := grant.Path
			if sameOSPath(p, candidate) || sameOSPath(p, rawClean) || sameOSPath(canonicalizeStaticRoot(p), candidate) {
				matched = p
				break
			}
		}
	}
	if matched == "" {
		return "", errDesktopRootNotFound
	}

	currentAllowed := s.allowedRoots()
	remainingAllowed := make([]string, 0, len(currentAllowed))
	for _, r := range currentAllowed {
		if !sameOSPath(r, matched) && !sameOSPath(r, candidate) && !sameOSPath(r, rawClean) {
			remainingAllowed = append(remainingAllowed, r)
		}
	}

	s.profiles.mu.RLock()
	specs := append([]profileSpec(nil), s.profiles.specs...)
	running := make(map[string]*profileRuntime, len(s.profiles.running))
	for id, p := range s.profiles.running {
		if p != nil && p.server != nil {
			running[id] = p
		}
	}
	s.profiles.mu.RUnlock()

	// 主账号直接读取当前设置，避免在持有写锁时重复获取 RLock。
	refs, err := referencesRootInData(s.db, s.settings.DefaultTarget, slices.Clone(s.settings.Routing.Rules), matched, currentAllowed, remainingAllowed)
	if err != nil {
		return "", err
	}
	if refs {
		return "", errDesktopRootInUse
	}
	for _, spec := range specs {
		if spec.ID == "main" {
			continue
		}
		if p := running[spec.ID]; p != nil {
			refs, err = s.runtimeReferencesRoot(p.server, matched, currentAllowed, remainingAllowed)
		} else {
			refs, err = s.disabledProfileReferencesRoot(spec.ID, matched, currentAllowed, remainingAllowed)
		}
		if err != nil {
			return "", err
		}
		if refs {
			return "", errDesktopRootInUse
		}
	}

	nextPersisted := make([]rootGrant, 0, len(persisted))
	for _, grant := range persisted {
		p := grant.Path
		if !sameOSPath(p, matched) && !sameOSPath(p, candidate) && !sameOSPath(p, rawClean) && !sameOSPath(canonicalizeStaticRoot(p), matched) {
			nextPersisted = append(nextPersisted, grant)
		}
	}
	if err := s.savePersistedDesktopRootsList(context.WithoutCancel(ctx), nextPersisted); err != nil {
		return "", err
	}
	nextSnap := s.buildRootsSnapshot(nextPersisted)
	s.propagateRootsSnapshotLocked(nextSnap)
	return matched, nil
}
