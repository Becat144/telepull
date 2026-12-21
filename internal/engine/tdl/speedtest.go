package tdl

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
)

// QuickTestResult 表示不启动 tdl 子进程的快速连通性与真实端到端延迟结果。
type QuickTestResult struct {
	Direct  bool   `json:"direct"`
	ProxyOK bool   `json:"proxy_ok"`
	DCOK    bool   `json:"dc_ok"`
	RPCOK   bool   `json:"rpc_ok"`
	RTTMS   int64  `json:"rtt_ms"`
	Error   string `json:"error,omitempty"`
}

// SpeedTestResult 表示经由当前代理或直连的真实延迟与下行测速结果。
type SpeedTestResult struct {
	Direct     bool   `json:"direct"`
	ProxyOK    bool   `json:"proxy_ok"`
	DCOK       bool   `json:"dc_ok"`
	RTTMS      int64  `json:"rtt_ms"`
	Bytes      int64  `json:"bytes"`
	DurationMS int64  `json:"duration_ms"`
	SpeedBPS   int64  `json:"speed_bps"`
	Endpoint   string `json:"endpoint,omitempty"`
	Error      string `json:"error,omitempty"`
}

var (
	telegramProbeURL = "https://api.telegram.org/"
	speedTestURLs    = []string{
		"https://speed.cloudflare.com/__down?bytes=10485760",
		"https://cachefly.cachefly.net/10mb.test",
	}
	speedWindow      = 5 * time.Second
	speedMaxBytes    = int64(10 << 20)
	probeTLSInsecure = false
)

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// dialViaProxy 通过直连、SOCKS5(远程域名解析)或 HTTP/HTTPS CONNECT 建立到目标地址的 TCP 隧道。
func dialViaProxy(ctx context.Context, rawProxy, targetAddr string) (net.Conn, bool, error) {
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	if rawProxy == "" {
		conn, err := dialer.DialContext(ctx, "tcp", targetAddr)
		if err != nil {
			return nil, false, errors.New("无法直连目标节点")
		}
		return conn, false, nil
	}
	u, err := parseProxy(rawProxy)
	if err != nil {
		return nil, false, err
	}
	conn, err := dialer.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, false, errors.New("代理主机连接失败")
	}
	deadline := time.Now().Add(5 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if u.Scheme == "socks5" {
		ok, err := socksConnectTarget(conn, u.User, targetAddr)
		if err != nil {
			_ = conn.Close()
			return nil, ok, err
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, true, nil
	}
	var tunnel net.Conn = conn
	if u.Scheme == "https" {
		tunnel = tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12})
	}
	out, ok, err := httpConnectTarget(tunnel, u.User, targetAddr)
	if err != nil {
		_ = tunnel.Close()
		return nil, ok, err
	}
	_ = tunnel.SetDeadline(time.Time{})
	return out, true, nil
}

// NewProxyHTTPClient 返回走指定 SOCKS5/HTTP/HTTPS 代理或直连的 HTTP 客户端。
func NewProxyHTTPClient(rawProxy string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				conn, _, err := dialViaProxy(ctx, rawProxy, addr)
				return conn, err
			},
		},
	}
}

func socksConnectTarget(c net.Conn, user *url.Userinfo, targetAddr string) (bool, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return false, errors.New("目标地址无效")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return false, errors.New("目标端口无效")
	}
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
		return false, errors.New("代理握手或认证失败")
	}
	switch reply[1] {
	case 0:
	case 2:
		if user == nil {
			return false, errors.New("代理需要用户名和密码")
		}
		name := user.Username()
		pass, _ := user.Password()
		b := append([]byte{1, byte(len(name))}, name...)
		b = append(b, byte(len(pass)))
		b = append(b, pass...)
		if !exchange(b) || reply != [2]byte{1, 0} {
			return false, errors.New("代理用户名或密码错误")
		}
	default:
		return false, errors.New("代理握手或认证失败")
	}
	req := []byte{5, 1, 0}
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			req = append(req, 1)
			req = append(req, v4...)
		} else {
			req = append(req, 4)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return true, errors.New("目标域名过长")
		}
		req = append(req, 3, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(port>>8), byte(port))
	if !exchange(req) || reply != [2]byte{5, 0} {
		return true, errors.New("代理无法连接目标节点")
	}
	if _, err := io.ReadFull(c, reply[:]); err != nil || reply[0] != 0 {
		return true, errors.New("代理响应异常")
	}
	var skip int64
	switch reply[1] {
	case 1:
		skip = 4
	case 4:
		skip = 16
	case 3:
		if _, err := io.ReadFull(c, reply[:1]); err != nil {
			return true, errors.New("代理响应异常")
		}
		skip = int64(reply[0])
	default:
		return true, errors.New("代理响应异常")
	}
	if _, err := io.CopyN(io.Discard, c, skip+2); err != nil {
		return true, errors.New("代理响应异常")
	}
	return true, nil
}

func httpConnectTarget(c net.Conn, user *url.Userinfo, targetAddr string) (net.Conn, bool, error) {
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}
	if user != nil {
		pass, _ := user.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+pass)))
	}
	if err := req.Write(c); err != nil {
		return nil, false, errors.New("代理握手或认证失败")
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, false, errors.New("代理握手或认证失败")
	}
	if resp.StatusCode == http.StatusProxyAuthRequired || (resp.StatusCode >= 400 && resp.StatusCode < 500) {
		return nil, false, errors.New("代理握手或认证失败")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, true, errors.New("代理无法连接目标节点")
	}
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: c, r: br}, true, nil
	}
	return c, true, nil
}

func newProxyHTTPClient(rawProxy string, proxyOK *atomic.Bool) (*http.Client, func()) {
	tr := &http.Transport{
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 4 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: probeTLSInsecure},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, ok, err := dialViaProxy(ctx, rawProxy, addr)
			if ok && proxyOK != nil {
				proxyOK.Store(true)
			}
			return conn, err
		},
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return client, tr.CloseIdleConnections
}

// QuickTest 通过单次 HTTPS HEAD 探测真实 Telegram 端到端延迟，不阻塞在会话锁和 tdl 子进程上。
func QuickTest(ctx context.Context, rawProxy string) QuickTestResult {
	res := QuickTestResult{Direct: rawProxy == ""}
	if err := ValidateProxy(rawProxy); err != nil {
		res.Error = err.Error()
		return res
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var proxyOK atomic.Bool
	client, cleanup := newProxyHTTPClient(rawProxy, &proxyOK)
	defer cleanup()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, telegramProbeURL, nil)
	if err != nil {
		res.Error = "构造探测请求失败"
		return res
	}
	start := time.Now()
	resp, err := client.Do(req)
	res.ProxyOK = !res.Direct && proxyOK.Load()
	if err != nil {
		if ctx.Err() != nil {
			res.Error = "连接 Telegram 超时，请检查代理或网络"
		} else {
			res.Error = simplifyDialError(err, res.Direct, res.ProxyOK)
		}
		return res
	}
	_ = resp.Body.Close()
	res.DCOK = true
	res.RTTMS = max(int64(1), time.Since(start).Milliseconds())
	return res
}

// SpeedTest 先探测真实 Telegram 延迟，再经由当前代理拉取一段有界测速流计算下行速率。
func SpeedTest(ctx context.Context, rawProxy string) SpeedTestResult {
	quick := QuickTest(ctx, rawProxy)
	res := SpeedTestResult{
		Direct:  quick.Direct,
		ProxyOK: quick.ProxyOK,
		DCOK:    quick.DCOK,
		RTTMS:   quick.RTTMS,
		Error:   quick.Error,
	}
	if !quick.DCOK {
		return res
	}
	var lastErr error
	for _, endpoint := range speedTestURLs {
		bytesRead, dur, err := runThroughputProbe(ctx, rawProxy, endpoint)
		if bytesRead > 0 {
			res.Bytes = bytesRead
			res.DurationMS = max(int64(1), dur.Milliseconds())
			res.SpeedBPS = int64(float64(bytesRead) / max(dur.Seconds(), 0.001))
			if u, e := url.Parse(endpoint); e == nil {
				res.Endpoint = u.Hostname()
			}
			res.Error = ""
			return res
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		res.Error = fmt.Sprintf("Telegram 已连通，但测速节点不可达（%s）", simplifyDialError(lastErr, res.Direct, true))
	} else {
		res.Error = "测速未收到有效数据"
	}
	return res
}

func runThroughputProbe(parent context.Context, rawProxy, endpoint string) (int64, time.Duration, error) {
	ctx, cancel := context.WithTimeout(parent, speedWindow+5*time.Second)
	defer cancel()
	var proxyOK atomic.Bool
	client, cleanup := newProxyHTTPClient(rawProxy, &proxyOK)
	defer cleanup()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Cache-Control", "no-store")
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// 收到 200 响应头后再开始计时并限定窗口，避免握手耗时拉低带宽读数。
	start := time.Now()
	timer := time.AfterFunc(speedWindow, func() { _ = resp.Body.Close() })
	defer timer.Stop()

	buf := make([]byte, 32<<10)
	var total int64
	for total < speedMaxBytes {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			total += int64(n)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) || total > 0 {
				break
			}
			return 0, time.Since(start), rerr
		}
	}
	return total, time.Since(start), nil
}

func simplifyDialError(err error, direct, proxyOK bool) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		err = urlErr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "连接超时"
	}
	msg := err.Error()
	for _, known := range []string{"代理主机连接失败", "代理握手或认证失败", "代理用户名或密码错误", "代理需要用户名和密码", "代理无法连接目标节点", "无法直连目标节点"} {
		if msg == known {
			return known
		}
	}
	if direct {
		return "直连 Telegram 失败，请检查网络或启用代理"
	}
	if proxyOK {
		return "代理已连通但无法访问 Telegram，请检查上游节点"
	}
	return "无法通过代理建立连接，请检查主机、端口和认证信息"
}
