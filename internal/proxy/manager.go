package proxy

import (
	"context"
	"math/rand"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultDrainTimeout  = 15 * time.Second
	defaultMaxPortTries  = 5
	defaultMaxCrashes    = 5
	defaultCrashWindow   = 10 * time.Minute
	defaultStableReset   = 5 * time.Minute
)

var backoffSchedule = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	16 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

// ManagerConfig 配置代理生命周期管理器的可选参数与测试注入钩子。
type ManagerConfig struct {
	Core               Core
	DrainTimeout       time.Duration // 旧实例等待 Lease 释放超时，默认 15s
	GracefulStop       time.Duration // SIGTERM 优雅退出等待，默认 3s
	ReadyTimeout       time.Duration // 新实例就绪等待，默认 8s
	ReadyInterval      time.Duration // 就绪探测轮询间隔，默认 150ms
	MaxPortTries       int           // 随机端口冲突重试次数，默认 5
	MaxCrashes         int           // 窗口内最大崩溃次数，默认 5
	CrashWindow        time.Duration // 崩溃计数窗口，默认 10m
	StableReset        time.Duration // 稳定运行重置计数时间，默认 5m
	BlockedPorts       []uint16      // 禁止节点连接的本机受保护端口（如 Web 管理端口）
	BackoffSchedule    []time.Duration
	Resolver           Resolver // 可选：启动时校验并锁定节点解析后的公网 IP
	DisablePublicCheck bool     // 默认 false；仅本地 mock 节点测试使用
	OnStateChange      func(prev, next State)

	// 内部测试可替换的运行时钩子：
	runner     processRunner
	readyProbe func(ctx context.Context, ep Endpoint, done <-chan struct{}, procErr func() error, interval time.Duration) error
	now        func() time.Time
}

// Manager 管理直连/外部代理/内置代理三模式切换、双实例平滑切换、Lease 引用计数和崩溃退避恢复。
type Manager struct {
	cfg    ManagerConfig
	runner processRunner

	// switchMu 串行化 Apply / Start / Retry / Close 等配置变更操作。
	switchMu sync.Mutex

	mu          sync.RWMutex
	serviceCtx  context.Context
	serviceStop context.CancelFunc
	closed      bool

	profile     Profile
	catalog     Catalog
	state       State
	coreVersion string
	active      *runtimeInstance
	retiring    map[uint64]*runtimeInstance
	nextGen     atomic.Uint64

	lastErrCode string
	lastErrMsg  string

	crashTimes  []time.Time
	restartCnt  int
	retryTimer  *time.Timer
	nextRetryAt int64

	wg sync.WaitGroup
}

// SetOnStateChange 注册代理状态迁移回调（在释放 m.mu 后非阻塞调用）。
func (m *Manager) SetOnStateChange(fn func(prev, next State)) {
	m.mu.Lock()
	m.cfg.OnStateChange = fn
	m.mu.Unlock()
}

func (m *Manager) notifyState(prev, next State) {
	if prev == next {
		return
	}
	m.mu.RLock()
	fn := m.cfg.OnStateChange
	m.mu.RUnlock()
	if fn != nil {
		fn(prev, next)
	}
}

// NewManager 创建代理生命周期管理器。
func NewManager(profile Profile, catalog Catalog, cfg ManagerConfig) *Manager {
	if cfg.Core == nil {
		cfg.Core = &SingBoxCore{}
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = defaultDrainTimeout
	}
	if cfg.GracefulStop <= 0 {
		cfg.GracefulStop = defaultGracefulStopTimeout
	}
	if cfg.ReadyTimeout <= 0 {
		cfg.ReadyTimeout = defaultReadyTimeout
	}
	if cfg.ReadyInterval <= 0 {
		cfg.ReadyInterval = defaultReadyInterval
	}
	if cfg.MaxPortTries <= 0 {
		cfg.MaxPortTries = defaultMaxPortTries
	}
	if cfg.MaxCrashes <= 0 {
		cfg.MaxCrashes = defaultMaxCrashes
	}
	if cfg.CrashWindow <= 0 {
		cfg.CrashWindow = defaultCrashWindow
	}
	if cfg.StableReset <= 0 {
		cfg.StableReset = defaultStableReset
	}
	if len(cfg.BackoffSchedule) == 0 {
		cfg.BackoffSchedule = backoffSchedule
	}
	if cfg.runner == nil {
		cfg.runner = execProcessRunner{}
	}
	if cfg.readyProbe == nil {
		cfg.readyProbe = WaitReady
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if profile.Core == "" {
		profile.Core = DefaultCoreName
	}
	if catalog.Nodes == nil {
		catalog.Nodes = []Node{}
	}
	if catalog.Subscriptions == nil {
		catalog.Subscriptions = []Subscription{}
	}
	return &Manager{
		cfg:      cfg,
		runner:   cfg.runner,
		profile:  profile,
		catalog:  catalog,
		state:    StateDisabled,
		retiring: make(map[uint64]*runtimeInstance),
	}
}

// Start 使用服务级生命周期 Context 启动管理器。
// 若当前为 direct/external 模式则立即返回；若为 builtin 模式则校验核心并启动当前活动节点。
func (m *Manager) Start(ctx context.Context) error {
	m.switchMu.Lock()
	defer m.switchMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return newError(CodeProxyUnavailable, "代理管理器已关闭")
	}
	if m.serviceCtx == nil {
		m.serviceCtx, m.serviceStop = context.WithCancel(ctx)
	}
	profile := m.profile
	catalog := m.catalog
	m.mu.Unlock()

	if profile.Mode != ModeBuiltin {
		m.mu.Lock()
		m.state = StateDisabled
		m.lastErrCode = ""
		m.lastErrMsg = ""
		m.mu.Unlock()
		return nil
	}

	if err := ValidateProfile(profile, catalog); err != nil {
		m.setFailure(err, true)
		return err
	}
	node, _ := catalog.FindNode(profile.ActiveNodeID)

	if ver, err := m.cfg.Core.Version(ctx); err == nil {
		m.mu.Lock()
		m.coreVersion = ver
		m.mu.Unlock()
	} else if IsPermanent(err) {
		m.setFailure(err, true)
		return err
	}

	m.mu.Lock()
	m.state = StateStarting
	m.mu.Unlock()

	inst, err := m.startInstance(m.serviceCtx, node, profile.ListenPort)
	if err != nil {
		m.setFailure(err, IsPermanent(err))
		return err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = inst.proc.Stop(m.cfg.GracefulStop)
		inst.clearEndpoint()
		return newError(CodeProxyUnavailable, "代理管理器已关闭")
	}
	prevRunning := m.state
	m.active = inst
	m.state = StateRunning
	m.lastErrCode = ""
	m.lastErrMsg = ""
	m.nextRetryAt = 0
	m.mu.Unlock()

	m.notifyState(prevRunning, StateRunning)
	m.watchInstance(inst)
	return nil
}

// Apply 切换代理模式、节点或外部代理地址（内置模式采用双实例平滑切换）。
// 若 persist 不为 nil，会在新候选核心就绪后、原子切换前调用（不持有 m.mu）。
// 切换失败时清理候选实例并保留旧实例与原有配置，绝不静默回退直连。
func (m *Manager) Apply(ctx context.Context, profile Profile, catalog Catalog, persist func(Profile, Catalog) error) error {
	m.switchMu.Lock()
	defer m.switchMu.Unlock()

	if profile.Core == "" {
		profile.Core = DefaultCoreName
	}
	if err := ValidateProfile(profile, catalog); err != nil {
		return err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return newError(CodeProxyUnavailable, "代理管理器已关闭")
	}
	if m.serviceCtx == nil {
		m.serviceCtx, m.serviceStop = context.WithCancel(context.Background())
	}
	if len(m.retiring) > 0 && profile.Mode == ModeBuiltin {
		m.mu.Unlock()
		return ErrSwitchBusy
	}
	svcCtx := m.serviceCtx
	oldActive := m.active
	prevState := m.state
	m.mu.Unlock()

	// 切换到直连或外部代理：先持久化，再原子切换并退休旧内置实例。
	if profile.Mode != ModeBuiltin {
		if persist != nil {
			if err := persist(profile, catalog); err != nil {
				return err
			}
		}
		m.mu.Lock()
		m.stopRetryTimerLocked()
		m.profile = profile
		m.catalog = catalog
		m.active = nil
		m.state = StateDisabled
		m.lastErrCode = ""
		m.lastErrMsg = ""
		m.nextRetryAt = 0
		m.crashTimes = nil
		m.restartCnt = 0
		if oldActive != nil {
			m.retireLocked(oldActive)
		}
		m.mu.Unlock()
		return nil
	}

	node, ok := catalog.FindNode(profile.ActiveNodeID)
	if !ok {
		return ErrNodeNotFound
	}

	// 固定端口模式不能同时启动两个监听同一端口的实例。
	if profile.ListenPort != 0 && oldActive != nil && oldActive.endpoint.Port == profile.ListenPort {
		return ErrSwitchBusy
	}

	// 检查核心版本（仅首次或未缓存时）。
	m.mu.RLock()
	cachedVer := m.coreVersion
	m.mu.RUnlock()
	if cachedVer == "" {
		if ver, err := m.cfg.Core.Version(ctx); err == nil {
			m.mu.Lock()
			m.coreVersion = ver
			m.mu.Unlock()
		} else if IsPermanent(err) {
			return err
		}
	}

	m.mu.Lock()
	if oldActive != nil {
		m.state = StateSwitching
	} else {
		m.state = StateStarting
	}
	m.mu.Unlock()

	// 使用服务级 Context 启动新实例，避免 HTTP 请求取消导致常驻核心退出。
	// 但把调用方 ctx 的取消监听用于候选启动阶段（尚未发布前）。
	cand, err := m.startInstance(svcCtx, node, profile.ListenPort)
	if err != nil {
		m.mu.Lock()
		if oldActive != nil {
			m.state = prevState
		} else {
			m.state = StateFailed
		}
		m.lastErrCode = ErrorCode(err)
		m.lastErrMsg = err.Error()
		m.mu.Unlock()
		return err
	}

	if persist != nil {
		if err := persist(profile, catalog); err != nil {
			_ = cand.proc.Stop(m.cfg.GracefulStop)
			cand.clearEndpoint()
			m.mu.Lock()
			if oldActive != nil {
				m.state = prevState
			} else {
				m.state = StateDisabled
			}
			m.mu.Unlock()
			return err
		}
	}

	// 原子切换当前活动实例，退休旧实例等待 Lease 释放。
	m.mu.Lock()
	prevApply := m.state
	m.stopRetryTimerLocked()
	m.profile = profile
	m.catalog = catalog
	m.active = cand
	m.state = StateRunning
	m.lastErrCode = ""
	m.lastErrMsg = ""
	m.nextRetryAt = 0
	m.crashTimes = nil
	m.restartCnt = 0
	if oldActive != nil {
		m.retireLocked(oldActive)
	}
	m.mu.Unlock()

	m.notifyState(prevApply, StateRunning)
	m.watchInstance(cand)
	return nil
}

// UpdateCatalog 仅更新内存中的节点与订阅目录，不重启当前运行中的代理核心。
func (m *Manager) UpdateCatalog(catalog Catalog) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if catalog.Nodes == nil {
		catalog.Nodes = []Node{}
	}
	if catalog.Subscriptions == nil {
		catalog.Subscriptions = []Subscription{}
	}
	m.catalog = catalog
}

// Acquire 获取当前有效代理的 Lease。
// - direct：返回空 URL 的正常 Lease
// - external：返回外部代理 URL 的正常 Lease
// - builtin：返回当前活动核心的临时认证 URL 并持有引用计数；核心不可用时明确报错，绝不静默回退直连
func (m *Manager) Acquire(ctx context.Context) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.closed {
		return nil, ErrProxyUnavailable
	}
	switch m.profile.Mode {
	case ModeDirect:
		return newStaticLease(ModeDirect, "", m.nextGen.Load()), nil
	case ModeExternal:
		if m.profile.ExternalURL == "" {
			return nil, ErrProxyUnavailable
		}
		return newStaticLease(ModeExternal, m.profile.ExternalURL, m.nextGen.Load()), nil
	case ModeBuiltin:
		if m.active == nil || (m.state != StateRunning && m.state != StateSwitching) {
			return nil, ErrProxyUnavailable
		}
		return m.active.acquireLease(ModeBuiltin), nil
	default:
		return nil, ErrProxyUnavailable
	}
}

// Status 返回安全的脱敏运行时状态快照（不包含任何凭据或本地临时端口）。
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()

	st := Status{
		Mode:              m.profile.Mode,
		State:             m.state,
		CoreName:          m.cfg.Core.Name(),
		CoreVersion:       m.coreVersion,
		ActiveNodeID:      m.profile.ActiveNodeID,
		Revision:          m.profile.Revision,
		RetiringInstances: len(m.retiring),
		RestartCount:      m.restartCnt,
		LastErrorCode:     m.lastErrCode,
		LastErrorMessage:  m.lastErrMsg,
		NextRetryAt:       m.nextRetryAt,
	}
	if m.active != nil {
		st.Generation = m.active.generation
		st.ActiveLeases = m.active.leases.Load()
		st.ActiveNodeName = m.active.nodeName
		st.StartedAt = m.active.startedAt
		if m.state == StateRunning && m.active.proc != nil {
			st.MemoryBytes = readProcessRSSBytes(m.active.proc.PID())
		}
	} else if n, ok := m.catalog.FindNode(m.profile.ActiveNodeID); ok {
		st.ActiveNodeName = n.Name
	}
	if m.profile.ExternalURL != "" {
		if u, err := url.Parse(m.profile.ExternalURL); err == nil {
			st.ExternalHost = u.Host
			st.ExternalHasAuth = u.User != nil
		}
	}
	return st
}

// Retry 重置退避/失败计数并尝试重新启动当前内置代理节点。
func (m *Manager) Retry(ctx context.Context) error {
	m.switchMu.Lock()
	defer m.switchMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return newError(CodeProxyUnavailable, "代理管理器已关闭")
	}
	if m.profile.Mode != ModeBuiltin {
		m.mu.Unlock()
		return nil
	}
	m.stopRetryTimerLocked()
	m.crashTimes = nil
	m.restartCnt = 0
	m.nextRetryAt = 0
	node, ok := m.catalog.FindNode(m.profile.ActiveNodeID)
	if !ok {
		m.mu.Unlock()
		return ErrNodeNotFound
	}
	if m.serviceCtx == nil {
		m.serviceCtx, m.serviceStop = context.WithCancel(context.Background())
	}
	svcCtx := m.serviceCtx
	listenPort := m.profile.ListenPort
	oldActive := m.active
	m.state = StateStarting
	m.mu.Unlock()

	inst, err := m.startInstance(svcCtx, node, listenPort)
	if err != nil {
		m.setFailure(err, IsPermanent(err))
		return err
	}

	m.mu.Lock()
	prevRetry := m.state
	m.active = inst
	m.state = StateRunning
	m.lastErrCode = ""
	m.lastErrMsg = ""
	if oldActive != nil {
		m.retireLocked(oldActive)
	}
	m.mu.Unlock()

	m.notifyState(prevRetry, StateRunning)
	m.watchInstance(inst)
	return nil
}

// TestNode 对指定节点执行 L1–L4 连通性测活：
// - 若为当前运行中的活动节点，直接复用已有端点并持有 Lease
// - 否则启动受限临时实例，探测完成后立即销毁，不影响当前业务出口
func (m *Manager) TestNode(ctx context.Context, node Node, opts ProbeOptions) NodeTestResult {
	m.mu.RLock()
	active := m.active
	var lease *Lease
	var ep Endpoint
	if active != nil && m.profile.Mode == ModeBuiltin && active.nodeID == node.ID &&
		(m.state == StateRunning || m.state == StateSwitching) {
		lease = active.acquireLease(ModeBuiltin)
		ep = active.endpoint
	}
	m.mu.RUnlock()

	if lease != nil {
		defer lease.Release()
		return ProbeEndpoint(ctx, node.ID, ep, opts)
	}

	inst, err := m.startInstance(ctx, node, 0)
	if err != nil {
		return NodeTestResult{
			NodeID:       node.ID,
			ErrorCode:    ErrorCode(err),
			ErrorMessage: err.Error(),
			CheckedAt:    m.cfg.now().Unix(),
		}
	}
	defer func() {
		_ = inst.proc.Stop(m.cfg.GracefulStop)
		inst.clearEndpoint()
	}()
	return ProbeEndpoint(ctx, node.ID, inst.endpoint, opts)
}

// Close 取消所有自动重启计时器，优雅停止当前及排空中的全部实例，并等待监管协程退出。
func (m *Manager) Close() error {
	m.switchMu.Lock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.switchMu.Unlock()
		return nil
	}
	m.closed = true
	m.state = StateStopping
	m.stopRetryTimerLocked()
	if m.serviceStop != nil {
		m.serviceStop()
	}
	active := m.active
	m.active = nil
	retiring := make([]*runtimeInstance, 0, len(m.retiring))
	for id, ri := range m.retiring {
		retiring = append(retiring, ri)
		delete(m.retiring, id)
	}
	m.mu.Unlock()
	m.switchMu.Unlock()

	var firstErr error
	stopOne := func(ri *runtimeInstance) {
		if err := ri.proc.Stop(m.cfg.GracefulStop); err != nil && firstErr == nil {
			firstErr = err
		}
		ri.clearEndpoint()
	}
	if active != nil {
		active.markRetired()
		stopOne(active)
	}
	for _, ri := range retiring {
		ri.markRetired()
		stopOne(ri)
	}

	m.wg.Wait()

	m.mu.Lock()
	m.state = StateDisabled
	m.mu.Unlock()
	return firstErr
}

func (m *Manager) startInstance(ctx context.Context, node Node, fixedPort uint16) (*runtimeInstance, error) {
	nodeOpts := NodeValidationOptions{
		RequirePublicHost: !m.cfg.DisablePublicCheck,
		BlockedPorts:      m.cfg.BlockedPorts,
	}
	if err := ValidateNode(node, nodeOpts); err != nil {
		return nil, wrapPermanentError(ErrorCode(err), err.Error(), err)
	}

	// 启动前解析并校验所有目标 IP 为公网地址（如未显式禁用）。
	coreToUse := m.cfg.Core
	if !m.cfg.DisablePublicCheck {
		ips, err := ResolvePublicIPs(ctx, m.cfg.Resolver, node.Server)
		if err != nil {
			return nil, wrapPermanentError(ErrorCode(err), err.Error(), err)
		}
		if sb, ok := coreToUse.(*SingBoxCore); ok {
			copied := *sb
			copied.ServerIPOverride = ips[0].String()
			coreToUse = &copied
		}
	}

	tries := m.cfg.MaxPortTries
	if fixedPort != 0 {
		tries = 1
	}

	var lastErr error
	for attempt := 0; attempt < tries; attempt++ {
		port := fixedPort
		if port == 0 {
			p, err := AllocatePort()
			if err != nil {
				lastErr = err
				continue
			}
			port = p
		}
		ep, err := GenerateEndpoint(port)
		if err != nil {
			return nil, err
		}
		cfgBytes, err := coreToUse.BuildConfig(node, ep)
		if err != nil {
			ep.Clear()
			return nil, err
		}
		if err := coreToUse.Check(ctx, cfgBytes); err != nil {
			clear(cfgBytes)
			ep.Clear()
			return nil, err
		}
		proc, err := m.runner.Start(ctx, coreToUse, cfgBytes)
		clear(cfgBytes)
		if err != nil {
			ep.Clear()
			lastErr = err
			if IsPermanent(err) {
				return nil, err
			}
			continue
		}

		rctx, rcancel := context.WithTimeout(ctx, m.cfg.ReadyTimeout)
		err = m.cfg.readyProbe(rctx, ep, proc.Done(), proc.Err, m.cfg.ReadyInterval)
		rcancel()
		if err == nil {
			gen := m.nextGen.Add(1)
			return newRuntimeInstance(gen, node, ep, proc, m.cfg.now().Unix()), nil
		}

		_ = proc.Stop(m.cfg.GracefulStop)
		ep.Clear()
		lastErr = err
		if ctx.Err() != nil {
			return nil, wrapError(CodeCoreNotReady, "代理核心启动被取消", ctx.Err())
		}
	}
	if lastErr == nil {
		lastErr = newError(CodeCoreStartFailed, "代理核心启动失败")
	}
	return nil, lastErr
}

// retireLocked 将旧实例移入 retiring 队列并启动排空退出协程。
func (m *Manager) retireLocked(ri *runtimeInstance) {
	ri.markRetired()
	m.retiring[ri.generation] = ri
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		timer := time.NewTimer(m.cfg.DrainTimeout)
		defer timer.Stop()
		select {
		case <-ri.zeroCh:
		case <-timer.C:
		case <-m.serviceCtx.Done():
		}
		_ = ri.proc.Stop(m.cfg.GracefulStop)
		ri.clearEndpoint()
		m.mu.Lock()
		delete(m.retiring, ri.generation)
		m.mu.Unlock()
	}()
}

// watchInstance 监听活动实例的异常退出并按退避策略自动恢复。
// 已退休实例、主动停止的实例以及确定性错误绝不会触发自动重启。
func (m *Manager) watchInstance(inst *runtimeInstance) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		<-inst.proc.Done()

		if inst.retired.Load() {
			return
		}

		now := m.cfg.now()
		m.mu.Lock()
		if m.closed || m.active != inst || m.profile.Mode != ModeBuiltin {
			m.mu.Unlock()
			return
		}
		m.active = nil
		// 在释放 m.mu 后清理凭据，避免与并发 Acquire 产生锁序冲突。
		defer inst.clearEndpoint()

		// 稳定运行超过阈值则重置崩溃计数。
		if inst.startedAt > 0 && now.Sub(time.Unix(inst.startedAt, 0)) >= m.cfg.StableReset {
			m.crashTimes = nil
			m.restartCnt = 0
		}
		cutoff := now.Add(-m.cfg.CrashWindow)
		kept := m.crashTimes[:0]
		for _, ts := range m.crashTimes {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		m.crashTimes = append(kept, now)
		m.restartCnt++

		m.lastErrCode = CodeCoreCrashed
		m.lastErrMsg = inst.proc.StderrSummary()

		if len(m.crashTimes) >= m.cfg.MaxCrashes {
			m.state = StateFailed
			m.nextRetryAt = 0
			m.mu.Unlock()
			return
		}

		delay := m.computeBackoffLocked(len(m.crashTimes) - 1)
		m.state = StateBackoff
		m.nextRetryAt = now.Add(delay).Unix()
		m.stopRetryTimerLocked()
		m.retryTimer = time.AfterFunc(delay, func() {
			m.attemptRestart()
		})
		m.mu.Unlock()
	}()
}

func (m *Manager) attemptRestart() {
	m.switchMu.Lock()
	defer m.switchMu.Unlock()

	m.mu.Lock()
	if m.closed || m.state != StateBackoff || m.profile.Mode != ModeBuiltin || m.active != nil {
		m.mu.Unlock()
		return
	}
	node, ok := m.catalog.FindNode(m.profile.ActiveNodeID)
	if !ok {
		m.state = StateFailed
		m.lastErrCode = CodeNodeNotFound
		m.lastErrMsg = ErrNodeNotFound.Message
		m.mu.Unlock()
		return
	}
	svcCtx := m.serviceCtx
	listenPort := m.profile.ListenPort
	m.state = StateStarting
	m.nextRetryAt = 0
	m.mu.Unlock()

	inst, err := m.startInstance(svcCtx, node, listenPort)
	if err != nil {
		now := m.cfg.now()
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.lastErrCode = ErrorCode(err)
		m.lastErrMsg = err.Error()
		if IsPermanent(err) {
			m.state = StateFailed
			m.nextRetryAt = 0
			m.mu.Unlock()
			return
		}
		m.crashTimes = append(m.crashTimes, now)
		if len(m.crashTimes) >= m.cfg.MaxCrashes {
			m.state = StateFailed
			m.nextRetryAt = 0
			m.mu.Unlock()
			return
		}
		delay := m.computeBackoffLocked(len(m.crashTimes) - 1)
		m.state = StateBackoff
		m.nextRetryAt = now.Add(delay).Unix()
		m.stopRetryTimerLocked()
		m.retryTimer = time.AfterFunc(delay, func() {
			m.attemptRestart()
		})
		m.mu.Unlock()
		return
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = inst.proc.Stop(m.cfg.GracefulStop)
		inst.clearEndpoint()
		return
	}
	prevRestart := m.state
	m.active = inst
	m.state = StateRunning
	m.lastErrCode = ""
	m.lastErrMsg = ""
	m.nextRetryAt = 0
	m.mu.Unlock()

	m.notifyState(prevRestart, StateRunning)
	m.watchInstance(inst)
}

func (m *Manager) computeBackoffLocked(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	idx := attempt
	if idx >= len(m.cfg.BackoffSchedule) {
		idx = len(m.cfg.BackoffSchedule) - 1
	}
	base := m.cfg.BackoffSchedule[idx]
	// 添加 0–20% 随机抖动，避免反复同步重试。
	jitter := time.Duration(rand.Int63n(int64(base/5 + 1)))
	return base + jitter
}

func (m *Manager) stopRetryTimerLocked() {
	if m.retryTimer != nil {
		m.retryTimer.Stop()
		m.retryTimer = nil
	}
}

func (m *Manager) setFailure(err error, permanent bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastErrCode = ErrorCode(err)
	m.lastErrMsg = err.Error()
	if permanent {
		m.state = StateFailed
		m.nextRetryAt = 0
	} else {
		m.state = StateBackoff
	}
}
