package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestCert(t *testing.T, dnsName string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: dnsName},
		DNSNames:     []string{dnsName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}, pool
}

type fakeResolver struct {
	mu      sync.Mutex
	records map[string][]netip.Addr
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if addrs, ok := f.records[strings.ToLower(host)]; ok {
		return addrs, nil
	}
	return nil, newError(CodeInvalidHost, "not found")
}

func TestIsPublicAddrAndURLValidation(t *testing.T) {
	blocked := []string{
		"0.0.0.0",
		"10.0.0.1",
		"100.64.0.1",
		"127.0.0.1",
		"169.254.169.254",
		"172.16.0.1",
		"192.0.2.1",
		"192.168.1.1",
		"198.18.0.1",
		"198.51.100.1",
		"203.0.113.1",
		"224.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::",
		"::1",
		"::ffff:127.0.0.1",
		"::ffff:1.1.1.1",
		"64:ff9b::1.1.1.1",
		"100::1",
		"2001:db8::1",
		"fc00::1",
		"fd12:3456::1",
		"fe80::1",
		"ff02::1",
	}
	for _, s := range blocked {
		addr := netip.MustParseAddr(s)
		if IsPublicAddr(addr) {
			t.Errorf("expected %s to be blocked", s)
		}
	}

	allowed := []string{"1.1.1.1", "8.8.8.8", "149.154.167.51", "2606:4700:4700::1111"}
	for _, s := range allowed {
		addr := netip.MustParseAddr(s)
		if !IsPublicAddr(addr) {
			t.Errorf("expected %s to be allowed", s)
		}
	}

	goodURLs := []string{
		"https://sub.example.com/list",
		"http://sub.example.com/list",
		"https://sub.example.com:8443/list",
		"http://sub.example.com:8080/list",
	}
	for _, u := range goodURLs {
		if _, err := ValidateSubscriptionURL(u, nil); err != nil {
			t.Errorf("expected subscription URL %q to be allowed, got %v", u, err)
		}
	}

	badURLs := []string{
		"file:///etc/passwd",
		"ftp://sub.example.com/list",
		"https://user:pass@sub.example.com/list",
		"https://127.0.0.1/list",
		"http://192.168.1.1/list",
		"https://169.254.169.254/latest/meta-data",
		"https://localhost/list",
		"http://nas.local/list",
		"https://sub.example.com/list#frag",
	}
	for _, u := range badURLs {
		if _, err := ValidateSubscriptionURL(u, nil); err == nil {
			t.Errorf("expected subscription URL %q to be rejected", u)
		}
	}
	if _, err := ValidateSubscriptionURL("https://sub.example.com:8443/list", []uint16{443}); err == nil {
		t.Errorf("expected disallowed port to be rejected when allowedPorts is specified")
	}
}

func TestResolvePublicIPsRejectsMixedRecords(t *testing.T) {
	r := &fakeResolver{
		records: map[string][]netip.Addr{
			"rebind.example.com": {
				netip.MustParseAddr("1.1.1.1"),
				netip.MustParseAddr("127.0.0.1"),
			},
			"public.example.com": {
				netip.MustParseAddr("1.1.1.1"),
				netip.MustParseAddr("2606:4700:4700::1111"),
			},
		},
	}
	if _, err := ResolvePublicIPs(context.Background(), r, "rebind.example.com"); ErrorCode(err) != CodeBlockedAddress {
		t.Fatalf("expected BLOCKED_ADDRESS for mixed DNS answer, got %v", err)
	}
	ips, err := ResolvePublicIPs(context.Background(), r, "public.example.com")
	if err != nil || len(ips) != 2 {
		t.Fatalf("expected 2 public IPs, got %v err=%v", ips, err)
	}
}

func TestSubscriptionFetcherGzipAndRedirectAndProxy(t *testing.T) {
	// 启动本地测试 HTTPS 服务器（验证 SNI / Host / gzip 炸弹 / 重定向拦截 / current_proxy 直连已校验 IP）
	var gotHost string
	var gotSNI string
	cert, pool := makeTestCert(t, "sub.example.com")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		if r.TLS != nil {
			gotSNI = r.TLS.ServerName
		}
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("trojan://pass@example.com:443#Sub1\n"))
		case "/redirect":
			http.Redirect(w, r, "https://127.0.0.1/secret", http.StatusFound)
		case "/bomb":
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			_, _ = gz.Write(bytes.Repeat([]byte("A"), 4096))
			_ = gz.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()

	_, srvPortStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	srvPort, _ := strconv.Atoi(srvPortStr)

	// 启动一个本地 HTTP CONNECT 代理，记录客户端要求连接的 target，并将流量转发给 srv。
	var mu sync.Mutex
	var requestedTarget string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		requestedTarget = r.Host
		mu.Unlock()

		// 将公网占位 IP 的连接映射到测试 TLS 服务器，验证 Fetcher 发送的是已校验 IP 而非域名！
		upstream, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, clientConn); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(clientConn, upstream); _ = clientConn.Close() }()
	}))
	defer proxySrv.Close()

	fetcher := NewSubscriptionFetcher(SubscriptionFetchConfig{
		Resolver: &fakeResolver{
			records: map[string][]netip.Addr{
				"sub.example.com": {netip.MustParseAddr("1.1.1.1")},
			},
		},
		AllowedPorts:      []uint16{uint16(srvPort)},
		MaxBodyBytes:      1024,
		tlsConfigOverride: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	})

	subBase := "https://sub.example.com:" + srvPortStr

	// 1. 经代理拉取成功，并验证 CONNECT 使用已校验 IP、TLS SNI 与 HTTP Host 保留原域名。
	body, err := fetcher.Fetch(context.Background(), subBase+"/ok", proxySrv.URL)
	if err != nil {
		t.Fatalf("proxied fetch failed: %v", err)
	}
	if !strings.Contains(string(body), "trojan://") {
		t.Fatalf("unexpected body: %q", string(body))
	}
	mu.Lock()
	if requestedTarget != "1.1.1.1:"+srvPortStr {
		mu.Unlock()
		t.Fatalf("expected proxy CONNECT to validated IP 1.1.1.1:%s, got %q", srvPortStr, requestedTarget)
	}
	mu.Unlock()
	if gotSNI != "sub.example.com" || gotHost != "sub.example.com:"+srvPortStr {
		t.Fatalf("expected SNI/Host preserved, got sni=%q host=%q", gotSNI, gotHost)
	}

	// 2. 重定向默认被拒绝且错误不泄露订阅 URL
	if _, err := fetcher.Fetch(context.Background(), subBase+"/redirect?token=SUPERSECRET", proxySrv.URL); ErrorCode(err) != CodeSubRedirectBlocked {
		t.Fatalf("expected SUBSCRIPTION_REDIRECT_BLOCKED, got %v", err)
	} else if strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("error leaked token: %v", err)
	}

	// 3. gzip 压缩炸弹被限制拒绝
	if _, err := fetcher.Fetch(context.Background(), subBase+"/bomb", proxySrv.URL); ErrorCode(err) != CodeSubTooLarge {
		t.Fatalf("expected SUBSCRIPTION_TOO_LARGE, got %v", err)
	}
}

func TestParseSubscriptionAndMergePreservesActiveRemoved(t *testing.T) {
	raw := base64.StdEncoding.EncodeToString([]byte(
		"trojan://p1@1.1.1.1:443#Public1\n" +
			"trojan://p2@192.168.1.1:443#PrivateBlocked\n",
	))
	res, err := ParseSubscription([]byte(raw), ParseSubscriptionOptions{SubscriptionID: "sub_1"})
	if err != nil {
		t.Fatalf("parse sub: %v", err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].SubscriptionID != "sub_1" {
		t.Fatalf("expected 1 public node, got %+v", res.Nodes)
	}
	if len(res.Rejected) != 1 || res.Rejected[0].Code != CodeBlockedAddress {
		t.Fatalf("expected 1 private node rejected, got %+v", res.Rejected)
	}

	activeNode := res.Nodes[0]
	manualNode, _ := ParseNode("socks5://1.1.1.1:1080#Manual")
	existing := []Node{manualNode, activeNode}

	newNode, _ := ParseNode("trojan://p3@8.8.8.8:443#NewPublic")
	merged, activeRemoved := MergeSubscriptionNodes(existing, "sub_1", []Node{newNode}, activeNode.ID)
	if !activeRemoved {
		t.Fatalf("expected activeRemoved=true")
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 nodes (manual + new + active snapshot), got %d", len(merged))
	}
	foundSnapshot := false
	for _, n := range merged {
		if n.ID == activeNode.ID && n.RemovedFromSub {
			foundSnapshot = true
		}
	}
	if !foundSnapshot {
		t.Fatalf("active removed snapshot not preserved: %+v", merged)
	}
}

func TestParseSubscriptionUserInfo(t *testing.T) {
	if got := ParseSubscriptionUserInfo(""); got != nil {
		t.Fatalf("expected nil for empty header, got %+v", got)
	}
	if got := ParseSubscriptionUserInfo("foo=bar; baz=qux"); got != nil {
		t.Fatalf("expected nil for unrecognized fields, got %+v", got)
	}
	got := ParseSubscriptionUserInfo("upload=1048576; download=35326124032; total=3221225472000; expire=1826668800")
	if got == nil {
		t.Fatal("expected parsed user info")
	}
	if got.Upload != 1048576 || got.Download != 35326124032 || got.Total != 3221225472000 || got.Expire != 1826668800 {
		t.Fatalf("unexpected user info: %+v", got)
	}
	// Case-insensitive and partial fields
	got2 := ParseSubscriptionUserInfo("UPLOAD=0; Download=2048; Total=1e6")
	if got2 == nil || got2.Upload != 0 || got2.Download != 2048 || got2.Total != 1000000 || got2.Expire != 0 {
		t.Fatalf("unexpected partial user info: %+v", got2)
	}
}
