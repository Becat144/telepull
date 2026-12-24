package tdl

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
)

const telegramDC = "149.154.167.51:443"

func ValidateProxy(raw string) error {
	if raw == "" {
		return nil
	}
	_, err := parseProxy(raw)
	return err
}

// 每个子进程读取一次快照，修改代理不打断运行中的传输。
func (a *Adapter) SetProxy(raw string) error {
	if err := ValidateProxy(raw); err != nil {
		return err
	}
	a.proxyMu.Lock()
	a.proxy = raw
	a.proxyMu.Unlock()
	return nil
}

func (a *Adapter) Proxy() string {
	a.proxyMu.RLock()
	defer a.proxyMu.RUnlock()
	return a.proxy
}

// SetProxyProvider 注入运行时代理提供器。注入后所有网络请求在启动前都会 Acquire 租约，
// 内置代理不可用时直接返回错误，绝不静默回退直连。
func (a *Adapter) SetProxyProvider(p proxy.Provider) {
	a.proxyProviderMu.Lock()
	a.proxyProvider = p
	a.proxyProviderMu.Unlock()
}

// acquireProxy 获取本次操作应使用的代理地址与幂等释放函数。
// 未注入 Provider 时回退到旧版静态代理配置，以兼容 CLI 与既有单测。
func (a *Adapter) acquireProxy(ctx context.Context) (string, func(), error) {
	a.proxyProviderMu.RLock()
	p := a.proxyProvider
	a.proxyProviderMu.RUnlock()
	if p == nil {
		return a.Proxy(), func() {}, nil
	}
	lease, err := p.Acquire(ctx)
	if err != nil {
		return "", func() {}, err
	}
	if lease == nil {
		return "", func() {}, proxy.ErrProxyUnavailable
	}
	release := lease.Release
	if release == nil {
		release = func() {}
	}
	return lease.URL, release, nil
}

func parseProxy(raw string) (*url.URL, error) {
	invalid := errors.New("代理地址无效，请指定协议、主机和端口")
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || u.Scheme != "socks5" && u.Scheme != "http" && u.Scheme != "https" {
		return nil, invalid
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, invalid
	}
	if u.User != nil {
		name := u.User.Username()
		pwd, _ := u.User.Password()
		if name == "" || strings.ContainsAny(name+pwd, "\r\n\x00") || len(name) > 255 || len(pwd) > 255 {
			return nil, invalid
		}
	}
	return u, nil
}

// 直连跳过代理握手，只检测数据中心和当前授权会话，不能沿用旧代理。
func (a *Adapter) testDirect(ctx context.Context, ns, address string) (engine.ProxyTestResult, error) {
	start := time.Now()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return engine.ProxyTestResult{}, errors.New("无法直连 Telegram 数据中心")
	}
	result := engine.ProxyTestResult{DCOK: true, RTT: time.Since(start)}
	conn.Close()
	account, err := a.probe(ctx, ns, "")
	result.RPCOK = err == nil && account.Online
	return result, err
}

func (a *Adapter) TestProxy(ctx context.Context, raw, ns string) (result engine.ProxyTestResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if raw == "" {
		return a.testDirect(ctx, ns, telegramDC)
	}
	u, err := parseProxy(raw)
	if err != nil {
		return result, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return result, errors.New("代理主机连接失败")
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return result, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	start := time.Now()
	if u.Scheme == "socks5" {
		result.ProxyOK, result.DCOK = socksConnect(conn, u.User)
	} else {
		var tunnel net.Conn = conn
		if u.Scheme == "https" {
			tunnel = tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
		}
		result.ProxyOK, result.DCOK = httpConnect(tunnel, u.User)
	}
	if !result.ProxyOK {
		return result, errors.New("代理握手或认证失败")
	}
	if !result.DCOK {
		return result, errors.New("代理无法连接 Telegram 数据中心")
	}
	result.RTT = time.Since(start)
	conn.Close()
	account, err := a.probe(ctx, ns, raw)
	if err != nil {
		return result, err
	}
	result.RPCOK = account.Online
	return result, nil
}

func httpConnect(c net.Conn, user *url.Userinfo) (bool, bool) {
	req := http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: telegramDC}, Host: telegramDC, Header: make(http.Header)}
	if user != nil {
		pass, _ := user.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+pass)))
	}
	if req.Write(c) != nil {
		return false, false
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(c, 32<<10)), &req)
	if err != nil {
		return false, false
	}
	// 连接仅用于测速，调用方直接关闭底层连接，无需读取隧道正文。
	return resp.StatusCode == http.StatusOK || resp.StatusCode >= 500, resp.StatusCode == http.StatusOK
}

// 分开校验 SOCKS5 认证和 CONNECT 响应，区分凭据错误与上游不可达。
func socksConnect(c net.Conn, user *url.Userinfo) (bool, bool) {
	methods := []byte{5, 1, 0}
	if user != nil {
		methods = []byte{5, 2, 0, 2}
	}
	var reply [2]byte
	exchange := func(b []byte) bool {
		if _, err := c.Write(b); err != nil {
			return false
		}
		_, err := io.ReadFull(c, reply[:])
		return err == nil
	}
	if !exchange(methods) || reply[0] != 5 {
		return false, false
	}
	switch reply[1] {
	case 0:
	case 2:
		if user == nil {
			return false, false
		}
		name := user.Username()
		pass, _ := user.Password()
		b := append([]byte{1, byte(len(name))}, name...)
		b = append(b, byte(len(pass)))
		b = append(b, pass...)
		if !exchange(b) || reply != [2]byte{1, 0} {
			return false, false
		}
	default:
		return false, false
	}
	host, port, _ := net.SplitHostPort(telegramDC)
	number, _ := strconv.Atoi(port)
	req := append([]byte{5, 1, 0, 1}, net.ParseIP(host).To4()...)
	if !exchange(append(req, byte(number>>8), byte(number))) || reply != [2]byte{5, 0} {
		return true, false
	}
	if _, err := io.ReadFull(c, reply[:]); err != nil || reply[0] != 0 {
		return true, false
	}
	var n int64
	switch reply[1] {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		if _, err := io.ReadFull(c, reply[:1]); err != nil {
			return true, false
		}
		n = int64(reply[0])
	default:
		return true, false
	}
	_, err := io.CopyN(io.Discard, c, n+2)
	return true, err == nil
}
