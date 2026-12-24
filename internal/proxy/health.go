package proxy

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	defaultReadyTimeout  = 8 * time.Second
	defaultReadyInterval = 150 * time.Millisecond
	defaultTelegramDC    = "149.154.167.51:443"
	defaultTelegramHTTP  = "https://api.telegram.org/"
)

// ProbeSOCKS5Auth 执行 L1 探测：连接本地端点并验证 SOCKS5 用户名/密码认证握手。
func ProbeSOCKS5Auth(ctx context.Context, ep Endpoint) error {
	d := &net.Dialer{Timeout: 2 * time.Second}
	addr := net.JoinHostPort(ep.Host, portString(ep.Port))
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return wrapError(CodeCoreNotReady, "本地代理端口尚不可连接", err)
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	user := url.UserPassword(ep.Username, ep.Password)
	return socks5AuthHandshake(conn, user)
}

func portString(port uint16) string {
	return itoa(int(port))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// WaitReady 在就绪超时内轮询 SOCKS5 认证，同时监视子进程是否提前退出。
func WaitReady(ctx context.Context, ep Endpoint, procDone <-chan struct{}, procErr func() error, interval time.Duration) error {
	if interval <= 0 {
		interval = defaultReadyInterval
	}
	for {
		select {
		case <-procDone:
			msg := "代理核心启动后提前退出"
			if procErr != nil {
				if err := procErr(); err != nil {
					return wrapError(CodeCoreStartFailed, msg, err)
				}
			}
			return newError(CodeCoreStartFailed, msg)
		case <-ctx.Done():
			return wrapError(CodeCoreNotReady, "等待代理核心就绪超时", ctx.Err())
		default:
		}

		pctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		err := ProbeSOCKS5Auth(pctx, ep)
		cancel()
		if err == nil {
			return nil
		}

		timer := time.NewTimer(interval)
		select {
		case <-procDone:
			timer.Stop()
			return newError(CodeCoreStartFailed, "代理核心启动后提前退出")
		case <-ctx.Done():
			timer.Stop()
			return wrapError(CodeCoreNotReady, "等待代理核心就绪超时", ctx.Err())
		case <-timer.C:
		}
	}
}

// ProbeOptions 控制分层节点测活参数。
type ProbeOptions struct {
	TelegramDCAddr string        // 默认 149.154.167.51:443
	TelegramURL    string        // 默认 https://api.telegram.org/
	Timeout        time.Duration // 默认 10s
	SkipHTTP       bool
}

// ProbeEndpoint 对给定本地代理端点执行 L1–L4 连通性探测（不依赖登录态，rpc_checked=false）。
func ProbeEndpoint(ctx context.Context, nodeID string, ep Endpoint, opts ProbeOptions) NodeTestResult {
	res := NodeTestResult{
		NodeID:     nodeID,
		RPCChecked: false,
		RPCOK:      false,
		CheckedAt:  time.Now().Unix(),
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Second
	}
	if opts.TelegramDCAddr == "" {
		opts.TelegramDCAddr = defaultTelegramDC
	}
	if opts.TelegramURL == "" {
		opts.TelegramURL = defaultTelegramHTTP
	}

	pctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	// L1: 本地核心 SOCKS5 认证
	if err := ProbeSOCKS5Auth(pctx, ep); err != nil {
		res.ErrorCode = ErrorCode(err)
		res.ErrorMessage = err.Error()
		return res
	}
	res.CoreReady = true
	res.ProxyOK = true

	// L4: 经代理连接 Telegram DC TCP
	start := time.Now()
	proxyURL := ep.URL()
	conn, err := dialViaProxy(pctx, proxyURL, opts.TelegramDCAddr, 5*time.Second)
	if err != nil {
		res.ErrorCode = ErrorCode(err)
		if res.ErrorCode == "" {
			res.ErrorCode = CodeProxyUnavailable
		}
		res.ErrorMessage = "代理无法连接 Telegram 数据中心"
		return res
	}
	res.DCOK = true
	res.RTTMS = time.Since(start).Milliseconds()
	_ = conn.Close()

	// L3: 可选经代理访问 Telegram HTTPS
	if !opts.SkipHTTP {
		targetURL, parseErr := url.Parse(opts.TelegramURL)
		if parseErr == nil {
			hostPort := targetURL.Host
			if targetURL.Port() == "" {
				hostPort = net.JoinHostPort(targetURL.Hostname(), "443")
			}
			tr := &http.Transport{
				DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
					return dialViaProxy(dctx, proxyURL, hostPort, 5*time.Second)
				},
				TLSClientConfig:   &tls.Config{ServerName: targetURL.Hostname(), MinVersion: tls.VersionTLS12},
				DisableKeepAlives: true,
			}
			client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
			req, reqErr := http.NewRequestWithContext(pctx, http.MethodHead, opts.TelegramURL, nil)
			if reqErr == nil {
				resp, httpErr := client.Do(req)
				if httpErr == nil {
					_ = resp.Body.Close()
					res.TelegramHTTPOK = resp.StatusCode > 0 && resp.StatusCode < 500
				}
			}
			tr.CloseIdleConnections()
		}
	}
	return res
}
