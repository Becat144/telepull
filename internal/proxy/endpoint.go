package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
)

// Endpoint 表示内置代理核心监听的本地端点及运行时随机凭据。
// 仅存在于内存中，严禁写入持久化配置或日志。
type Endpoint struct {
	Host     string
	Port     uint16
	Username string
	Password string
}

// URL 返回包含临时随机认证信息的本地 SOCKS5 代理 URL（仅供内部组件使用，禁止记录日志）。
func (e Endpoint) URL() string {
	u := url.URL{
		Scheme: "socks5",
		User:   url.UserPassword(e.Username, e.Password),
		Host:   net.JoinHostPort(e.Host, fmt.Sprintf("%d", e.Port)),
	}
	return u.String()
}

// RedactedURL 返回脱敏后的本地代理地址摘要。
func (e Endpoint) RedactedURL() string {
	return fmt.Sprintf("socks5://[REDACTED]@%s:%d", e.Host, e.Port)
}

// Clear 清除内存中的认证字段（仅在确认不再有组件引用后调用）。
func (e *Endpoint) Clear() {
	e.Username = ""
	e.Password = ""
}

// GenerateEndpoint 使用 crypto/rand 为指定本地端口生成强随机 SOCKS5 认证凭据。
func GenerateEndpoint(port uint16) (Endpoint, error) {
	if port == 0 {
		return Endpoint{}, newError(CodeInvalidPort, "本地监听端口无效")
	}
	var userBuf [12]byte
	var passBuf [24]byte
	if _, err := rand.Read(userBuf[:]); err != nil {
		return Endpoint{}, err
	}
	if _, err := rand.Read(passBuf[:]); err != nil {
		return Endpoint{}, err
	}
	return Endpoint{
		Host:     "127.0.0.1",
		Port:     port,
		Username: "p_" + hex.EncodeToString(userBuf[:]),
		Password: hex.EncodeToString(passBuf[:]),
	}, nil
}

// AllocatePort 通过绑定 127.0.0.1:0 申请系统空闲端口后立即释放监听。
// 由于关闭监听到子进程启动之间存在极短竞争窗口，调用方应结合多次重试和 SOCKS5 认证就绪探测。
func AllocatePort() (uint16, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, wrapError(CodePortConflict, "无法分配本地空闲端口", err)
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 || addr.Port > 65535 {
		return 0, newError(CodePortConflict, "分配到的本地端口无效")
	}
	return uint16(addr.Port), nil
}

// Lease 表示一次使用当前代理配置的有效租约。
// 业务方应在请求/任务结束时调用 Release()，Release 具备幂等性。
type Lease struct {
	URL        string
	Mode       Mode
	Generation uint64
	Release    func()
}

func newStaticLease(mode Mode, rawURL string, gen uint64) *Lease {
	var once sync.Once
	return &Lease{
		URL:        rawURL,
		Mode:       mode,
		Generation: gen,
		Release:    func() { once.Do(func() {}) },
	}
}

// Provider 为下载器、轮询器与 Telegram 适配层提供统一的代理获取入口。
type Provider interface {
	Acquire(ctx context.Context) (*Lease, error)
}

// runtimeInstance 封装单个受管代理核心实例及其引用计数。
type runtimeInstance struct {
	generation uint64
	nodeID     string
	nodeName   string
	endpoint   Endpoint
	proc       managedProc
	startedAt  int64

	leases    atomic.Int64
	retired   atomic.Bool
	zeroOnce  sync.Once
	zeroCh    chan struct{}
	clearOnce sync.Once
}

func (ri *runtimeInstance) clearEndpoint() {
	ri.clearOnce.Do(func() {
		ri.endpoint.Clear()
	})
}

func newRuntimeInstance(gen uint64, node Node, ep Endpoint, proc managedProc, startedAt int64) *runtimeInstance {
	return &runtimeInstance{
		generation: gen,
		nodeID:     node.ID,
		nodeName:   node.Name,
		endpoint:   ep,
		proc:       proc,
		startedAt:  startedAt,
		zeroCh:     make(chan struct{}),
	}
}

func (ri *runtimeInstance) acquireLease(mode Mode) *Lease {
	ri.leases.Add(1)
	var once sync.Once
	return &Lease{
		URL:        ri.endpoint.URL(),
		Mode:       mode,
		Generation: ri.generation,
		Release: func() {
			once.Do(func() {
				if ri.leases.Add(-1) == 0 && ri.retired.Load() {
					ri.zeroOnce.Do(func() { close(ri.zeroCh) })
				}
			})
		},
	}
}

func (ri *runtimeInstance) markRetired() {
	ri.retired.Store(true)
	if ri.leases.Load() == 0 {
		ri.zeroOnce.Do(func() { close(ri.zeroCh) })
	}
}
