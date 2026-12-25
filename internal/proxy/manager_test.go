package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCore struct {
	mu       sync.Mutex
	version  string
	verErr   error
	checkErr error
}

func (f *fakeCore) Name() string { return "fake-sing-box" }
func (f *fakeCore) Version(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.verErr != nil {
		return "", f.verErr
	}
	return f.version, nil
}
func (f *fakeCore) BuildConfig(node Node, ep Endpoint) ([]byte, error) {
	return json.Marshal(map[string]any{
		"node_id":  node.ID,
		"port":     ep.Port,
		"username": ep.Username,
		"password": ep.Password,
	})
}
func (f *fakeCore) Check(context.Context, []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkErr
}
func (f *fakeCore) Command(context.Context, []byte) (*exec.Cmd, error) {
	return nil, errors.New("not used with fake runner")
}

type fakeProc struct {
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	err     error
	stopped bool
	summary string
}

func newFakeProc() *fakeProc {
	return &fakeProc{done: make(chan struct{})}
}
func (p *fakeProc) Done() <-chan struct{} { return p.done }
func (p *fakeProc) PID() int              { return 0 }
func (p *fakeProc) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}
func (p *fakeProc) StderrSummary() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.summary != "" {
		return p.summary
	}
	return "代理核心异常退出"
}
func (p *fakeProc) Stop(time.Duration) error {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	p.once.Do(func() { close(p.done) })
	return nil
}
func (p *fakeProc) Crash(err error, summary string) {
	p.mu.Lock()
	p.err = err
	p.summary = summary
	p.mu.Unlock()
	p.once.Do(func() { close(p.done) })
}
func (p *fakeProc) IsStopped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped
}

type fakeRunner struct {
	mu       sync.Mutex
	procs    []*fakeProc
	startErr error
	onStart  func(idx int, p *fakeProc)
}

func (r *fakeRunner) Start(_ context.Context, _ Core, _ []byte) (managedProc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.startErr != nil {
		return nil, r.startErr
	}
	p := newFakeProc()
	r.procs = append(r.procs, p)
	if r.onStart != nil {
		r.onStart(len(r.procs)-1, p)
	}
	return p, nil
}
func (r *fakeRunner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.procs)
}
func (r *fakeRunner) proc(i int) *fakeProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs[i]
}

func TestManagerLifecycleAndSmoothSwitch(t *testing.T) {
	nodeA, _ := ParseNode("trojan://secretA@1.1.1.1:443#NodeA")
	nodeB, _ := ParseNode("trojan://secretB@8.8.8.8:443#NodeB")
	catalog := Catalog{SchemaVersion: 1, Nodes: []Node{nodeA, nodeB}}
	profile := Profile{SchemaVersion: 1, Revision: 1, Mode: ModeBuiltin, ActiveNodeID: nodeA.ID, Core: DefaultCoreName}

	runner := &fakeRunner{}
	core := &fakeCore{version: "1.14.11"}
	readyOK := func(context.Context, Endpoint, <-chan struct{}, func() error, time.Duration) error { return nil }

	mgr := NewManager(profile, catalog, ManagerConfig{
		Core:               core,
		DrainTimeout:       2 * time.Second,
		GracefulStop:       500 * time.Millisecond,
		DisablePublicCheck: true,
		runner:             runner,
		readyProbe:         readyOK,
	})
	defer func() { _ = mgr.Close() }()

	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	st := mgr.Status()
	if st.State != StateRunning || st.CoreVersion != "1.14.11" || st.ActiveNodeID != nodeA.ID {
		t.Fatalf("unexpected status: %+v", st)
	}
	// 状态快照不能泄露节点密码
	stJSON, _ := json.Marshal(st)
	if strings.Contains(string(stJSON), "secretA") {
		t.Fatalf("status leaked password: %s", stJSON)
	}

	// 获取节点 A 的 Lease
	leaseA, err := mgr.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire A: %v", err)
	}
	if leaseA.Mode != ModeBuiltin || leaseA.URL == "" {
		t.Fatalf("unexpected leaseA: %+v", leaseA)
	}

	// 切换到节点 B：旧实例应保持运行直到 leaseA 释放
	profileB := profile
	profileB.ActiveNodeID = nodeB.ID
	profileB.Revision = 2
	persisted := false
	err = mgr.Apply(context.Background(), profileB, catalog, func(p Profile, _ Catalog) error {
		persisted = p.ActiveNodeID == nodeB.ID
		return nil
	})
	if err != nil {
		t.Fatalf("apply B: %v", err)
	}
	if !persisted {
		t.Fatalf("persist callback was not called")
	}
	if runner.count() != 2 {
		t.Fatalf("expected 2 instances started, got %d", runner.count())
	}
	if runner.proc(0).IsStopped() {
		t.Fatalf("old instance stopped while leaseA is still held!")
	}

	// 旧实例排空期间再次切换应返回 ErrSwitchBusy
	if err := mgr.Apply(context.Background(), profile, catalog, nil); !errors.Is(err, ErrSwitchBusy) {
		t.Fatalf("expected ErrSwitchBusy while draining, got %v", err)
	}

	// 新任务获取节点 B 的 Lease
	leaseB, err := mgr.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire B: %v", err)
	}
	if leaseB.Generation == leaseA.Generation || leaseB.URL == leaseA.URL {
		t.Fatalf("expected distinct generation and endpoint URL for new instance")
	}
	defer leaseB.Release()

	// 释放 leaseA（重复调用也应幂等安全）
	leaseA.Release()
	leaseA.Release()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runner.proc(0).IsStopped() && mgr.Status().RetiringInstances == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !runner.proc(0).IsStopped() {
		t.Fatalf("expected old instance to stop after leaseA released")
	}

	// 切换到失败候选时应保留旧实例 B
	core.checkErr = newPermanentError(CodeConfigCheckFailed, "bad config")
	if err := mgr.Apply(context.Background(), profile, catalog, nil); ErrorCode(err) != CodeConfigCheckFailed {
		t.Fatalf("expected CONFIG_CHECK_FAILED, got %v", err)
	}
	if runner.proc(1).IsStopped() || mgr.Status().ActiveNodeID != nodeB.ID || mgr.Status().State != StateRunning {
		t.Fatalf("failed switch must keep old active instance running: %+v", mgr.Status())
	}
	core.checkErr = nil

	// 切换到直连：Acquire 返回空 URL，旧内置实例关闭
	directProfile := Profile{SchemaVersion: 1, Revision: 3, Mode: ModeDirect}
	if err := mgr.Apply(context.Background(), directProfile, catalog, nil); err != nil {
		t.Fatalf("apply direct: %v", err)
	}
	leaseDirect, err := mgr.Acquire(context.Background())
	if err != nil || leaseDirect.URL != "" || leaseDirect.Mode != ModeDirect {
		t.Fatalf("expected direct lease with empty URL, got %+v err=%v", leaseDirect, err)
	}
	leaseDirect.Release()
}

func TestManagerCrashBackoffAndFailClosed(t *testing.T) {
	node, _ := ParseNode("trojan://secret@1.1.1.1:443#N1")
	catalog := Catalog{SchemaVersion: 1, Nodes: []Node{node}}
	profile := Profile{SchemaVersion: 1, Mode: ModeBuiltin, ActiveNodeID: node.ID, Core: DefaultCoreName}

	runner := &fakeRunner{}
	mgr := NewManager(profile, catalog, ManagerConfig{
		Core:               &fakeCore{version: "1.14.11"},
		MaxCrashes:         2,
		BackoffSchedule:    []time.Duration{20 * time.Millisecond},
		DisablePublicCheck: true,
		runner:             runner,
		readyProbe: func(context.Context, Endpoint, <-chan struct{}, func() error, time.Duration) error {
			return nil
		},
	})
	defer func() { _ = mgr.Close() }()

	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}

	// 第一次崩溃 -> backoff -> 自动重启，期间 Acquire 必须报错而不是静默直连！
	runner.proc(0).Crash(errors.New("boom"), "进程意外崩溃")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == StateBackoff {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := mgr.Acquire(context.Background()); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable during backoff, got %v", err)
	}

	// 等待自动重启成功
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runner.count() == 2 && mgr.Status().State == StateRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if runner.count() != 2 || mgr.Status().State != StateRunning {
		t.Fatalf("expected auto restart to succeed, count=%d status=%+v", runner.count(), mgr.Status())
	}

	// 第二次崩溃 -> 达到 MaxCrashes=2 -> StateFailed，停止自动重试
	runner.proc(1).Crash(errors.New("boom2"), "连续崩溃")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == StateFailed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if mgr.Status().State != StateFailed {
		t.Fatalf("expected StateFailed after max crashes, got %+v", mgr.Status())
	}
	if _, err := mgr.Acquire(context.Background()); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("expected ErrProxyUnavailable in failed state, got %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if runner.count() != 2 {
		t.Fatalf("must not restart after StateFailed, count=%d", runner.count())
	}
}

func TestManagerOnStateChangeNotifiesRunning(t *testing.T) {
	node, _ := ParseNode("trojan://secret@1.1.1.1:443#N1")
	catalog := Catalog{SchemaVersion: 1, Nodes: []Node{node}}
	profile := Profile{SchemaVersion: 1, Mode: ModeBuiltin, ActiveNodeID: node.ID, Core: DefaultCoreName}

	var mu sync.Mutex
	var transitions []State
	runner := &fakeRunner{}
	mgr := NewManager(profile, catalog, ManagerConfig{
		Core:               &fakeCore{version: "1.14.11"},
		MaxCrashes:         2,
		BackoffSchedule:    []time.Duration{15 * time.Millisecond},
		DisablePublicCheck: true,
		runner:             runner,
		readyProbe: func(context.Context, Endpoint, <-chan struct{}, func() error, time.Duration) error {
			return nil
		},
		OnStateChange: func(prev, next State) {
			mu.Lock()
			if prev != next && next == StateRunning {
				transitions = append(transitions, next)
			}
			mu.Unlock()
		},
	})
	defer func() { _ = mgr.Close() }()

	if err := mgr.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	runner.proc(0).Crash(errors.New("crash"), "boom")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(transitions)
		mu.Unlock()
		if n >= 2 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("expected at least 2 transitions to StateRunning (start + restart), got %v", transitions)
}

func TestSOCKS5AuthProbeAndProbeEndpoint(t *testing.T) {
	// 启动一个仅校验 SOCKS5 RFC1929 用户名/密码并支持 CONNECT 到本地 echo/DC 的测试服务器。
	dcLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dc: %v", err)
	}
	defer dcLn.Close()
	go func() {
		for {
			c, err := dcLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	sLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks: %v", err)
	}
	defer sLn.Close()
	_, sPortStr, _ := net.SplitHostPort(sLn.Addr().String())
	sPort, _ := strconv.Atoi(sPortStr)

	ep := Endpoint{Host: "127.0.0.1", Port: uint16(sPort), Username: "u_test", Password: "p_test"}
	go func() {
		for {
			c, err := sLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var buf [256]byte
				if _, err := io.ReadFull(conn, buf[:3]); err != nil {
					return
				}
				_, _ = conn.Write([]byte{0x05, 0x02})
				if _, err := io.ReadFull(conn, buf[:2]); err != nil {
					return
				}
				ulen := int(buf[1])
				user := make([]byte, ulen)
				if _, err := io.ReadFull(conn, user); err != nil {
					return
				}
				if _, err := io.ReadFull(conn, buf[:1]); err != nil {
					return
				}
				plen := int(buf[0])
				pass := make([]byte, plen)
				if _, err := io.ReadFull(conn, pass); err != nil {
					return
				}
				if string(user) != ep.Username || string(pass) != ep.Password {
					_, _ = conn.Write([]byte{0x01, 0x01})
					return
				}
				_, _ = conn.Write([]byte{0x01, 0x00})
				// 读取 CONNECT 请求头
				if _, err := io.ReadFull(conn, buf[:4]); err != nil {
					return
				}
				if buf[3] == 0x01 {
					_, _ = io.ReadFull(conn, buf[:6])
				}
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
			}(c)
		}
	}()

	if err := ProbeSOCKS5Auth(context.Background(), ep); err != nil {
		t.Fatalf("expected auth probe ok, got %v", err)
	}
	badEP := ep
	badEP.Password = "wrong"
	if err := ProbeSOCKS5Auth(context.Background(), badEP); err == nil {
		t.Fatalf("expected wrong password probe to fail")
	}

	res := ProbeEndpoint(context.Background(), "node_1", ep, ProbeOptions{
		TelegramDCAddr: dcLn.Addr().String(),
		SkipHTTP:       true,
	})
	if !res.CoreReady || !res.ProxyOK || !res.DCOK || res.RPCChecked || res.RPCOK {
		t.Fatalf("unexpected probe result: %+v", res)
	}
}
