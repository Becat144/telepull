package proxy

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultSubscriptionUserAgent 兼容 Mihomo / Clash.Meta 订阅接口（同时兼容返回 Base64 的机场）。
	DefaultSubscriptionUserAgent = "clash.meta/1.19.0"
	// DefaultSubscriptionMaxRedirects 生产环境默认允许最多 2 跳 HTTPS→HTTPS 重定向。
	DefaultSubscriptionMaxRedirects = 2
)

// SubscriptionFetchConfig 控制安全订阅拉取器的超时、大小和重定向策略。
type SubscriptionFetchConfig struct {
	Resolver      Resolver
	AllowedPorts  []uint16      // 为空时仅允许 443
	DialTimeout   time.Duration // 默认 5s
	TotalTimeout  time.Duration // 默认 15s
	MaxBodyBytes  int64         // 解压后最大正文，默认 8 MiB
	MaxRedirects  int           // 默认 0（禁用重定向）；生产环境使用 DefaultSubscriptionFetchConfig()（2 跳）
	MaxConcurrent int           // 默认 2
	UserAgent     string
	// AllowTestInsecureSkipVerify 仅限内部测试使用；生产环境永远为 false。
	tlsConfigOverride *tls.Config
}

// DefaultSubscriptionFetchConfig 返回兼容真实 Mihomo / Clash 机场订阅的默认安全拉取配置。
func DefaultSubscriptionFetchConfig() SubscriptionFetchConfig {
	return SubscriptionFetchConfig{
		DialTimeout:   5 * time.Second,
		TotalTimeout:  15 * time.Second,
		MaxBodyBytes:  MaxSubscriptionDecodedBytes,
		MaxRedirects:  DefaultSubscriptionMaxRedirects,
		MaxConcurrent: 2,
		UserAgent:     DefaultSubscriptionUserAgent,
	}
}

// SubscriptionFetcher 实现带有严格 SSRF 防护、DNS 重绑定防护与防压缩炸弹的订阅拉取器。
type SubscriptionFetcher struct {
	cfg SubscriptionFetchConfig
	sem chan struct{}
}

// NewSubscriptionFetcher 创建订阅拉取器。
func NewSubscriptionFetcher(cfg SubscriptionFetchConfig) *SubscriptionFetcher {
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 5 * time.Second
	}
	if cfg.TotalTimeout <= 0 {
		cfg.TotalTimeout = 15 * time.Second
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = MaxSubscriptionDecodedBytes
	}
	if cfg.MaxRedirects < 0 {
		cfg.MaxRedirects = 0
	}
	if cfg.MaxRedirects > 3 {
		cfg.MaxRedirects = 3
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 2
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = DefaultSubscriptionUserAgent
	}
	return &SubscriptionFetcher{
		cfg: cfg,
		sem: make(chan struct{}, cfg.MaxConcurrent),
	}
}

// SubscriptionFetchResult 保存订阅正文与可选的 Subscription-Userinfo 响应头元数据。
type SubscriptionFetchResult struct {
	Body     []byte
	UserInfo *SubscriptionUserInfo
}

// Fetch 执行安全订阅拉取。
// proxyURL 为空表示直连；非空表示经当前代理（SOCKS5 / HTTP / HTTPS）连接已校验的公网 IP。
// 错误信息不回显原始 URL 或 url.Error 细节。
func (f *SubscriptionFetcher) Fetch(ctx context.Context, rawURL, proxyURL string) ([]byte, error) {
	res, err := f.FetchWithMeta(ctx, rawURL, proxyURL)
	if err != nil {
		return nil, err
	}
	return res.Body, nil
}

// FetchWithMeta 执行安全订阅拉取并返回响应体与 Subscription-Userinfo 元数据。
func (f *SubscriptionFetcher) FetchWithMeta(ctx context.Context, rawURL, proxyURL string) (SubscriptionFetchResult, error) {
	select {
	case f.sem <- struct{}{}:
		defer func() { <-f.sem }()
	case <-ctx.Done():
		return SubscriptionFetchResult{}, wrapError(CodeSubFetchFailed, "订阅拉取已取消", ctx.Err())
	}

	ctx, cancel := context.WithTimeout(ctx, f.cfg.TotalTimeout)
	defer cancel()

	if proxyURL != "" {
		if err := ValidateExternalProxyURL(proxyURL); err != nil {
			return SubscriptionFetchResult{}, err
		}
	}

	currentURL := rawURL
	for hop := 0; ; hop++ {
		parsed, err := ValidateSubscriptionURL(currentURL, f.cfg.AllowedPorts)
		if err != nil {
			return SubscriptionFetchResult{}, err
		}
		host := parsed.Hostname()
		portStr := parsed.Port()
		if portStr == "" {
			if strings.EqualFold(parsed.Scheme, "http") {
				portStr = "80"
			} else {
				portStr = "443"
			}
		}
		portNum, _ := strconv.ParseUint(portStr, 10, 16)

		ips, err := ResolvePublicIPs(ctx, f.cfg.Resolver, host)
		if err != nil {
			return SubscriptionFetchResult{}, err
		}
		targetIP := ips[0]

		resp, body, err := f.doSingleRequest(ctx, parsed, targetIP, uint16(portNum), proxyURL)
		if err != nil {
			return SubscriptionFetchResult{}, err
		}
		if isRedirectStatus(resp.StatusCode) {
			if hop >= f.cfg.MaxRedirects {
				return SubscriptionFetchResult{}, newError(CodeSubRedirectBlocked, "订阅地址发生重定向，已按安全策略拒绝")
			}
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			if loc == "" {
				return SubscriptionFetchResult{}, newError(CodeSubRedirectBlocked, "订阅重定向缺少 Location")
			}
			nextURL, err := parsed.Parse(loc)
			if err != nil {
				return SubscriptionFetchResult{}, newError(CodeSubRedirectBlocked, "订阅重定向地址无效")
			}
			if !strings.EqualFold(nextURL.Scheme, "https") && !strings.EqualFold(nextURL.Scheme, "http") {
				return SubscriptionFetchResult{}, newError(CodeSubRedirectBlocked, "订阅重定向仅允许 HTTP / HTTPS 协议")
			}
			if strings.EqualFold(parsed.Scheme, "https") && strings.EqualFold(nextURL.Scheme, "http") {
				return SubscriptionFetchResult{}, newError(CodeSubRedirectBlocked, "禁止从 HTTPS 重定向降级到 HTTP")
			}
			currentURL = nextURL.String()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return SubscriptionFetchResult{}, newError(CodeSubFetchFailed, "订阅服务器返回异常状态码")
		}
		return SubscriptionFetchResult{
			Body:     body,
			UserInfo: ParseSubscriptionUserInfo(resp.Header.Get("Subscription-Userinfo")),
		}, nil
	}
}

func isRedirectStatus(code int) bool {
	return code == http.StatusMovedPermanently ||
		code == http.StatusFound ||
		code == http.StatusSeeOther ||
		code == http.StatusTemporaryRedirect ||
		code == http.StatusPermanentRedirect
}

func (f *SubscriptionFetcher) doSingleRequest(
	ctx context.Context,
	target *url.URL,
	targetIP netip.Addr,
	targetPort uint16,
	proxyURL string,
) (*http.Response, []byte, error) {
	serverName := target.Hostname()
	targetAddr := net.JoinHostPort(targetIP.String(), strconv.Itoa(int(targetPort)))

	tlsCfg := &tls.Config{
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	}
	if f.cfg.tlsConfigOverride != nil {
		tlsCfg = f.cfg.tlsConfigOverride.Clone()
		tlsCfg.ServerName = serverName
	}

	dialCtx := func(dctx context.Context, _, _ string) (net.Conn, error) {
		if proxyURL == "" {
			d := &net.Dialer{Timeout: f.cfg.DialTimeout}
			return d.DialContext(dctx, "tcp", targetAddr)
		}
		return dialViaProxy(dctx, proxyURL, targetAddr, f.cfg.DialTimeout)
	}

	transport := &http.Transport{
		DialContext:            dialCtx,
		TLSClientConfig:        tlsCfg,
		TLSHandshakeTimeout:    f.cfg.DialTimeout,
		ResponseHeaderTimeout:  f.cfg.TotalTimeout,
		MaxResponseHeaderBytes: 32 << 10,
		DisableKeepAlives:      true,
		DisableCompression:     true, // 显式控制 gzip 解压，防止压缩炸弹
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   f.cfg.TotalTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, nil, newError(CodeSubURLInvalid, "构造订阅请求失败")
	}
	req.Host = target.Host
	req.Header.Set("User-Agent", f.cfg.UserAgent)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Cache-Control", "no-store")

	resp, err := client.Do(req)
	if err != nil {
		// 不直接暴露 url.Error.Error()，避免泄露完整订阅 URL/token。
		return nil, nil, newError(CodeSubFetchFailed, "订阅请求失败")
	}
	defer resp.Body.Close()

	if isRedirectStatus(resp.StatusCode) {
		return resp, nil, nil
	}

	var reader io.Reader = io.LimitReader(resp.Body, f.cfg.MaxBodyBytes+1)
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return nil, nil, newError(CodeSubDecodeFailed, "订阅 gzip 解压失败")
		}
		defer gz.Close()
		reader = io.LimitReader(gz, f.cfg.MaxBodyBytes+1)
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, nil, newError(CodeSubFetchFailed, "读取订阅响应失败")
	}
	if int64(len(body)) > f.cfg.MaxBodyBytes {
		return nil, nil, newError(CodeSubTooLarge, "订阅响应内容超出大小限制")
	}
	return resp, body, nil
}

// DialViaProxy 通过本地或外部 SOCKS5 / HTTP / HTTPS 代理连接到指定地址；proxyURL 为空时直连。
func DialViaProxy(ctx context.Context, proxyURL, targetAddr string, timeout time.Duration) (net.Conn, error) {
	if proxyURL == "" {
		d := &net.Dialer{Timeout: timeout}
		return d.DialContext(ctx, "tcp", targetAddr)
	}
	return dialViaProxy(ctx, proxyURL, targetAddr, timeout)
}

// dialViaProxy 通过本地或外部 SOCKS5 / HTTP / HTTPS 代理连接到指定 IP:Port（不传递未验证域名）。
func dialViaProxy(ctx context.Context, proxyURL, targetAddr string, timeout time.Duration) (net.Conn, error) {
	pu, err := url.Parse(proxyURL)
	if err != nil {
		return nil, newError(CodeInvalidURI, "代理地址无效")
	}
	d := &net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", pu.Host)
	if err != nil {
		return nil, newError(CodeProxyUnavailable, "无法连接代理服务器")
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(timeout))
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	switch strings.ToLower(pu.Scheme) {
	case "socks5":
		if err := socks5Connect(conn, pu.User, targetAddr); err != nil {
			_ = conn.Close()
			return nil, err
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	case "http", "https":
		var tunnel net.Conn = conn
		if strings.EqualFold(pu.Scheme, "https") {
			tunnel = tls.Client(conn, &tls.Config{
				ServerName: pu.Hostname(),
				MinVersion: tls.VersionTLS12,
			})
		}
		if err := httpConnectTunnel(tunnel, pu.User, targetAddr); err != nil {
			_ = tunnel.Close()
			return nil, err
		}
		_ = tunnel.SetDeadline(time.Time{})
		return tunnel, nil
	default:
		_ = conn.Close()
		return nil, newError(CodeUnsupportedProtocol, "不支持的代理协议")
	}
}

func socks5Connect(c net.Conn, user *url.Userinfo, targetAddr string) error {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return newError(CodeInvalidHost, "目标地址无效")
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port == 0 {
		return newError(CodeInvalidPort, "目标端口无效")
	}
	if err := socks5AuthHandshake(c, user); err != nil {
		return err
	}

	req := []byte{0x05, 0x01, 0x00}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Is4() {
			b := addr.As4()
			req = append(req, 0x01, b[0], b[1], b[2], b[3])
		} else {
			b := addr.As16()
			req = append(req, 0x04)
			req = append(req, b[:]...)
		}
	} else {
		if len(host) > 255 {
			return newError(CodeInvalidHost, "目标主机名过长")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(port>>8), byte(port))
	if _, err := c.Write(req); err != nil {
		return newError(CodeProxyUnavailable, "SOCKS5 CONNECT 发送失败")
	}
	var hdr [4]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		return newError(CodeProxyUnavailable, "SOCKS5 CONNECT 响应失败")
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		return newError(CodeSubFetchFailed, "代理无法连接目标服务器")
	}
	var skip int64
	switch hdr[3] {
	case 0x01:
		skip = 4 + 2
	case 0x04:
		skip = 16 + 2
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return newError(CodeProxyUnavailable, "SOCKS5 响应格式异常")
		}
		skip = int64(l[0]) + 2
	default:
		return newError(CodeProxyUnavailable, "SOCKS5 响应地址类型异常")
	}
	if _, err := io.CopyN(io.Discard, c, skip); err != nil {
		return newError(CodeProxyUnavailable, "SOCKS5 响应读取失败")
	}
	return nil
}

func socks5AuthHandshake(c net.Conn, user *url.Userinfo) error {
	methods := []byte{0x05, 0x01, 0x00}
	if user != nil {
		methods = []byte{0x05, 0x01, 0x02}
	}
	if _, err := c.Write(methods); err != nil {
		return newError(CodeProxyUnavailable, "SOCKS5 握手发送失败")
	}
	var reply [2]byte
	if _, err := io.ReadFull(c, reply[:]); err != nil || reply[0] != 0x05 {
		return newError(CodeProxyUnavailable, "SOCKS5 握手响应无效")
	}
	switch reply[1] {
	case 0x00:
		if user != nil {
			return newError(CodeCoreNotReady, "SOCKS5 服务未要求预期认证")
		}
		return nil
	case 0x02:
		if user == nil {
			return newError(CodeProxyUnavailable, "SOCKS5 服务要求认证")
		}
		name := user.Username()
		pwd, _ := user.Password()
		if len(name) > 255 || len(pwd) > 255 {
			return newError(CodeInvalidInput, "SOCKS5 认证凭据超长")
		}
		buf := make([]byte, 0, 3+len(name)+len(pwd))
		buf = append(buf, 0x01, byte(len(name)))
		buf = append(buf, name...)
		buf = append(buf, byte(len(pwd)))
		buf = append(buf, pwd...)
		if _, err := c.Write(buf); err != nil {
			return newError(CodeProxyUnavailable, "SOCKS5 认证发送失败")
		}
		if _, err := io.ReadFull(c, reply[:]); err != nil || reply != [2]byte{0x01, 0x00} {
			return newError(CodeProxyUnavailable, "SOCKS5 认证失败")
		}
		return nil
	default:
		return newError(CodeProxyUnavailable, "SOCKS5 认证方式不受支持")
	}
}

func httpConnectTunnel(c net.Conn, user *url.Userinfo, targetAddr string) error {
	req := http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}
	if user != nil {
		pwd, _ := user.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+pwd)))
	}
	if err := req.Write(c); err != nil {
		return newError(CodeProxyUnavailable, "HTTP CONNECT 发送失败")
	}
	resp, err := http.ReadResponse(bufio.NewReader(io.LimitReader(c, 32<<10)), &req)
	if err != nil {
		return newError(CodeProxyUnavailable, "HTTP CONNECT 响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return newError(CodeSubFetchFailed, "HTTP 代理拒绝连接目标")
	}
	return nil
}
