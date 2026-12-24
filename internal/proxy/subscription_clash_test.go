package proxy

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

func TestParseClashYAMLAllProtocolsAndSingBoxClosure(t *testing.T) {
	const testUUID = "11111111-2222-3333-4444-555555555555"
	const realityKey = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"

	yamlDoc := `
port: 7890
dns:
  enable: true
  nameserver:
    - https://dns.cloudflare.com/dns-query
proxies:
  - name: "VLESS Reality Vision"
    type: vless
    server: 1.1.1.1
    port: 443
    uuid: ` + testUUID + `
    tls: true
    servername: www.cloudflare.com
    skip-cert-verify: false
    alpn:
      - h2
    flow: xtls-rprx-vision
    client-fingerprint: chrome
    reality-opts:
      public-key: ` + realityKey + `
      short-id: 01234567
    network: tcp

  - name: "VLESS WS TLS"
    type: vless
    server: vless-ws.example.com
    port: 8443
    uuid: ` + testUUID + `
    tls: true
    sni: ws.example.com
    network: ws
    ws-opts:
      path: /vless-ws
      headers:
        Host: cdn.example.com

  - name: "VLESS gRPC"
    type: vless
    server: vless-grpc.example.com
    port: 443
    uuid: ` + testUUID + `
    tls: true
    servername: grpc.example.com
    network: grpc
    grpc-opts:
      grpc-service-name: my-vless-grpc

  - name: "VMess WS"
    type: vmess
    server: vmess.example.com
    port: "443"
    uuid: ` + testUUID + `
    alterId: 0
    cipher: auto
    tls: true
    network: ws
    ws-opts:
      path: /vmess
      headers:
        host: vm-cdn.example.com

  - name: "VMess gRPC"
    type: vmess
    server: vmess-grpc.example.com
    port: 443
    uuid: ` + testUUID + `
    alterId: 0
    cipher: aes-128-gcm
    tls: true
    servername: vm-grpc.example.com
    network: grpc
    grpc-opts:
      grpc-service-name: vm-svc

  - name: "Trojan WS"
    type: trojan
    server: trojan.example.com
    port: 443
    password: trojan-secret-password
    sni: tr-tls.example.com
    alpn: [h2, http/1.1]
    client-fingerprint: firefox
    network: ws
    ws-opts:
      path: /tr
      headers:
        Host: tr-cdn.example.com

  - name: "Trojan gRPC"
    type: trojan
    server: trojan-grpc.example.com
    port: 443
    password: trojan-grpc-password
    servername: tr-grpc.example.com
    network: grpc
    grpc-opts:
      grpc-service-name: tr-svc

  - name: "SS AES"
    type: ss
    server: ss.example.com
    port: 8388
    cipher: aes-256-gcm
    password: ss-secret-password

  - name: "SS 2022"
    type: ss
    server: ss2022.example.com
    port: 8389
    cipher: 2022-blake3-aes-128-gcm
    password: c2VjcmV0LWtleS0xMjM0NTY=

  - name: "Hysteria2 Node"
    type: hysteria2
    server: hy2.example.com
    port: 443
    password: hy2-secret-password
    sni: hy2-sni.example.com
    alpn:
      - h3

  - name: "SOCKS5 Auth"
    type: socks5
    server: 8.8.8.8
    port: 1080
    username: alice
    password: socks-secret-password
    tls: false

  - name: "HTTP TLS"
    type: http
    server: http-proxy.example.com
    port: 8443
    username: bob
    password: http-secret-password
    tls: true

proxy-groups:
  - name: PROXY
    type: url-test
    url: https://www.gstatic.com/generate_204
    proxies:
      - "VLESS Reality Vision"
rules:
  - MATCH,PROXY
`

	// 自动识别应该优先按 Clash YAML 解析（即使 proxy-groups 中包含 https://）
	res, err := ParseImport([]byte(yamlDoc), ImportFormatAuto)
	if err != nil {
		t.Fatalf("ParseImport auto failed: %v", err)
	}
	if len(res.Rejected) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("expected 0 issues, rejected=%+v warnings=%+v", res.Rejected, res.Warnings)
	}
	if len(res.Nodes) != 12 {
		t.Fatalf("expected 12 nodes, got %d", len(res.Nodes))
	}

	byName := make(map[string]Node, len(res.Nodes))
	for _, n := range res.Nodes {
		byName[n.Name] = n
	}

	vr := byName["VLESS Reality Vision"]
	if vr.Protocol != ProtocolVLESS || vr.Flow != "xtls-rprx-vision" ||
		vr.TLS.RealityKey != realityKey || vr.TLS.ShortID != "01234567" ||
		vr.TLS.Fingerprint != "chrome" || vr.TLS.ServerName != "www.cloudflare.com" {
		t.Fatalf("unexpected VLESS Reality node: %+v", vr)
	}

	vw := byName["VLESS WS TLS"]
	if vw.Transport.Type != "ws" || vw.Transport.Path != "/vless-ws" || vw.Transport.Host != "cdn.example.com" || vw.TLS.ServerName != "ws.example.com" {
		t.Fatalf("unexpected VLESS WS node: %+v", vw)
	}

	vg := byName["VLESS gRPC"]
	if vg.Transport.Type != "grpc" || vg.Transport.ServiceName != "my-vless-grpc" {
		t.Fatalf("unexpected VLESS gRPC node: %+v", vg)
	}

	vmw := byName["VMess WS"]
	if vmw.Protocol != ProtocolVMess || vmw.Port != 443 || vmw.TLS.ServerName != "vm-cdn.example.com" || vmw.Transport.Host != "vm-cdn.example.com" {
		t.Fatalf("unexpected VMess WS node: %+v", vmw)
	}

	trw := byName["Trojan WS"]
	if trw.Protocol != ProtocolTrojan || !trw.TLS.Enabled || trw.TLS.Fingerprint != "firefox" || len(trw.TLS.ALPN) != 2 {
		t.Fatalf("unexpected Trojan WS node: %+v", trw)
	}

	ss := byName["SS AES"]
	if ss.Protocol != ProtocolShadowsocks || ss.Cipher != "aes-256-gcm" {
		t.Fatalf("unexpected SS node: %+v", ss)
	}

	hy := byName["Hysteria2 Node"]
	if hy.Protocol != ProtocolHysteria2 || !hy.TLS.Enabled || hy.TLS.ServerName != "hy2-sni.example.com" {
		t.Fatalf("unexpected Hysteria2 node: %+v", hy)
	}

	ht := byName["HTTP TLS"]
	if ht.Protocol != ProtocolHTTPS || !ht.TLS.Enabled {
		t.Fatalf("expected HTTP with tls:true to map to HTTPS, got %+v", ht)
	}

	// 验证所有解析出的节点均可通过 SingBoxCore.BuildConfig 生成最小化配置
	ep, err := GenerateEndpoint(49152)
	if err != nil {
		t.Fatalf("GenerateEndpoint: %v", err)
	}
	core := &SingBoxCore{}
	for _, n := range res.Nodes {
		cfgBytes, err := core.BuildConfig(n, ep)
		if err != nil {
			t.Fatalf("BuildConfig failed for %q (%s): %v", n.Name, n.Protocol, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(cfgBytes, &doc); err != nil {
			t.Fatalf("invalid sing-box JSON for %q: %v", n.Name, err)
		}
		if obs, ok := doc["outbounds"].([]any); !ok || len(obs) != 1 {
			t.Fatalf("expected 1 outbound for %q", n.Name)
		}
	}
}

func TestParseClashYAMLMixedUnsupportedAndMalformedNoSecretLeak(t *testing.T) {
	yamlDoc := `proxies:
  - name: Good-SS
    type: ss
    server: 1.1.1.1
    port: 8388
    cipher: aes-128-gcm
    password: GOOD_SECRET_PASSWORD

  - name: Good-SS-Dup
    type: ss
    server: 1.1.1.1
    port: 8388
    cipher: aes-128-gcm
    password: GOOD_SECRET_PASSWORD

  - name: Bad-TUIC
    type: tuic
    server: 2.2.2.2
    port: 443
    password: TUIC_SECRET_PASSWORD

  - name: Bad-WG
    type: wireguard
    server: 3.3.3.3
    port: 51820
    private-key: WG_SECRET_KEY

  - name: Bad-SSR
    type: ssr
    server: 4.4.4.4
    port: 443
    password: SSR_SECRET_PASSWORD

  - name: Bad-Snell
    type: snell
    server: 5.5.5.5
    port: 443
    psk: SNELL_SECRET_PSK

  - name: Bad-Brook
    type: brook
    server: 6.6.6.6
    port: 443
    password: ANYTLS_SECRET_PASSWORD

  - name: Bad-SkipVerify
    type: trojan
    server: 7.7.7.7
    port: 443
    password: SKIP_VERIFY_SECRET_PASSWORD
    skip-cert-verify: true

  - name: Bad-SS-Plugin
    type: ss
    server: 8.8.8.8
    port: 8388
    cipher: aes-128-gcm
    password: PLUGIN_SECRET_PASSWORD
    plugin: obfs

  - name: Bad-SS-Cipher
    type: ss
    server: 9.9.9.9
    port: 8388
    cipher: rc4-md5
    password: CIPHER_SECRET_PASSWORD

  - name: Bad-HY2-Obfs
    type: hysteria2
    server: 1.0.0.1
    port: 443
    password: OBFS_SECRET_PASSWORD
    obfs: salamander
    obfs-password: OBFS_INNER_SECRET

  - name: Bad-Port
    type: vless
    server: 1.1.1.2
    port: 99999
    uuid: 11111111-2222-3333-4444-555555555555

  - "not-a-mapping"
`

	res, err := ParseImport([]byte(yamlDoc), ImportFormatClashYAML)
	if err != nil {
		t.Fatalf("unexpected fatal error: %v", err)
	}
	if len(res.Nodes) != 3 || res.Nodes[0].Name != "Good-SS" || res.Nodes[1].Name != "Bad-SkipVerify" || !res.Nodes[1].TLS.Insecure || res.Nodes[2].Name != "Bad-HY2-Obfs" || res.Nodes[2].ObfsType != "salamander" {
		t.Fatalf("expected 3 valid nodes (Good-SS + Bad-SkipVerify + Bad-HY2-Obfs), got %+v", res.Nodes)
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Code != CodeDuplicateNode {
		t.Fatalf("expected 1 duplicate warning, got %+v", res.Warnings)
	}
	if len(res.Rejected) != 9 {
		t.Fatalf("expected 9 rejected issues, got %d: %+v", len(res.Rejected), res.Rejected)
	}

	secrets := []string{
		"GOOD_SECRET_PASSWORD",
		"TUIC_SECRET_PASSWORD",
		"WG_SECRET_KEY",
		"SSR_SECRET_PASSWORD",
		"SNELL_SECRET_PSK",
		"ANYTLS_SECRET_PASSWORD",
		"SKIP_VERIFY_SECRET_PASSWORD",
		"PLUGIN_SECRET_PASSWORD",
		"CIPHER_SECRET_PASSWORD",
		"OBFS_SECRET_PASSWORD",
		"OBFS_INNER_SECRET",
		"11111111-2222-3333-4444-555555555555",
	}
	for _, iss := range append(append([]ImportIssue(nil), res.Rejected...), res.Warnings...) {
		if iss.Line <= 0 {
			t.Errorf("expected positive line number in issue %+v", iss)
		}
		for _, sec := range secrets {
			if strings.Contains(iss.Message, sec) {
				t.Fatalf("issue leaked secret %q: %+v", sec, iss)
			}
		}
	}
}

func TestParseClashYAMLSubscriptionSSRFAndBase64(t *testing.T) {
	yamlDoc := `proxies:
  - name: Public-Node
    type: trojan
    server: 1.1.1.1
    port: 443
    password: pub-password
  - name: Private-LAN
    type: trojan
    server: 192.168.1.10
    port: 443
    password: lan-password
  - name: Loopback
    type: socks5
    server: 127.0.0.1
    port: 7890
  - name: Metadata
    type: http
    server: 169.254.169.254
    port: 80
  - name: LocalDomain
    type: ss
    server: nas.local
    port: 8388
    cipher: aes-256-gcm
    password: local-password
`
	res, err := ParseSubscription([]byte(yamlDoc), ParseSubscriptionOptions{SubscriptionID: "sub_clash"})
	if err != nil {
		t.Fatalf("ParseSubscription failed: %v", err)
	}
	if len(res.Nodes) != 1 || res.Nodes[0].SubscriptionID != "sub_clash" || res.Nodes[0].Name != "Public-Node" {
		t.Fatalf("expected only Public-Node, got %+v", res.Nodes)
	}
	if len(res.Rejected) != 4 {
		t.Fatalf("expected 4 SSRF rejections, got %+v", res.Rejected)
	}
	for _, iss := range res.Rejected {
		if iss.Code != CodeBlockedAddress {
			t.Errorf("expected BLOCKED_ADDRESS, got %+v", iss)
		}
	}

	// Base64 编码的 Clash YAML 也能通过自动识别解析
	encoded := base64.StdEncoding.EncodeToString([]byte(yamlDoc))
	b64Res, err := ParseSubscription([]byte(encoded), ParseSubscriptionOptions{SubscriptionID: "sub_b64"})
	if err != nil {
		t.Fatalf("ParseSubscription base64 clash failed: %v", err)
	}
	if len(b64Res.Nodes) != 1 || b64Res.Nodes[0].SubscriptionID != "sub_b64" {
		t.Fatalf("expected 1 node from base64 clash yaml, got %+v", b64Res.Nodes)
	}
}

func TestParseClashYAMLSecurityLimits(t *testing.T) {
	t.Run("Reject anchor alias bomb", func(t *testing.T) {
		bomb := `
a: &a ["lol", "lol", "lol", "lol", "lol"]
b: &b [*a, *a, *a, *a, *a]
c: &c [*b, *b, *b, *b, *b]
proxies:
  - name: X
    type: socks5
    server: 1.1.1.1
    port: 1080
`
		if _, err := ParseImport([]byte(bomb), ImportFormatAuto); ErrorCode(err) != CodeInvalidInput {
			t.Fatalf("expected INVALID_INPUT for YAML anchor bomb, got %v", err)
		}
		if _, err := ParseImport([]byte(bomb), ImportFormatClashYAML); ErrorCode(err) != CodeInvalidInput {
			t.Fatalf("expected INVALID_INPUT for YAML anchor bomb (explicit), got %v", err)
		}
	})

	t.Run("Reject deep nesting", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("proxies: []\nextra: ")
		for i := 0; i < maxClashYAMLDepth+10; i++ {
			b.WriteByte('[')
		}
		b.WriteString("1")
		for i := 0; i < maxClashYAMLDepth+10; i++ {
			b.WriteByte(']')
		}
		if _, err := ParseImport([]byte(b.String()), ImportFormatAuto); ErrorCode(err) != CodeInputTooLarge {
			t.Fatalf("expected INPUT_TOO_LARGE for deep YAML nesting, got %v", err)
		}
	})

	t.Run("Reject oversized input", func(t *testing.T) {
		oversized := make([]byte, MaxImportBytes+1)
		copy(oversized, "proxies: []\n")
		if _, err := ParseImport(oversized, ImportFormatClashYAML); ErrorCode(err) != CodeInputTooLarge {
			t.Fatalf("expected INPUT_TOO_LARGE, got %v", err)
		}
	})

	t.Run("Reject missing proxies key in explicit format", func(t *testing.T) {
		if _, err := ParseImport([]byte("port: 7890\nrules: []\n"), ImportFormatClashYAML); ErrorCode(err) != CodeInvalidInput {
			t.Fatalf("expected INVALID_INPUT for missing proxies key, got %v", err)
		}
	})

	t.Run("Reject duplicate top-level proxies key", func(t *testing.T) {
		dup := "proxies: []\nproxies: []\n"
		if _, err := ParseImport([]byte(dup), ImportFormatClashYAML); ErrorCode(err) != CodeConflictingParam {
			t.Fatalf("expected CONFLICTING_PARAM for duplicate proxies key, got %v", err)
		}
	})

	t.Run("Reject duplicate field inside proxy node", func(t *testing.T) {
		dup := `proxies:
  - name: Dup
    type: trojan
    server: 1.1.1.1
    server: 127.0.0.1
    port: 443
    password: secret
`
		res, err := ParseImport([]byte(dup), ImportFormatClashYAML)
		if err != nil {
			t.Fatalf("unexpected fatal error: %v", err)
		}
		if len(res.Nodes) != 0 || len(res.Rejected) != 1 || res.Rejected[0].Code != CodeConflictingParam {
			t.Fatalf("expected duplicate field rejection, got %+v", res)
		}
	})

	t.Run("Large rules section ignored safely", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("proxies:\n  - name: Only\n    type: socks5\n    server: 1.1.1.1\n    port: 1080\nrules:\n")
		for i := 0; i < 20000; i++ {
			b.WriteString("  - DOMAIN-SUFFIX,example")
			b.WriteString(strconv.Itoa(i))
			b.WriteString(".com,DIRECT\n")
		}
		res, err := ParseImport([]byte(b.String()), ImportFormatAuto)
		if err != nil {
			t.Fatalf("large rules config failed: %v", err)
		}
		if len(res.Nodes) != 1 || res.Nodes[0].Name != "Only" {
			t.Fatalf("expected 1 node, got %+v", res.Nodes)
		}
	})
}

func TestSubscriptionFetcherDefaultUAAndRedirects(t *testing.T) {
	var gotUA string
	cert, pool := makeTestCert(t, "sub.example.com")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/hop0":
			http.Redirect(w, r, "/hop1", http.StatusFound)
		case "/hop1":
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
		case "/final":
			_, _ = w.Write([]byte("proxies:\n  - name: Final\n    type: socks5\n    server: 1.1.1.1\n    port: 1080\n"))
		case "/too-many-0":
			http.Redirect(w, r, "/too-many-1", http.StatusFound)
		case "/too-many-1":
			http.Redirect(w, r, "/too-many-2", http.StatusFound)
		case "/too-many-2":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/downgrade":
			http.Redirect(w, r, "http://sub.example.com/final", http.StatusFound)
		case "/to-private":
			http.Redirect(w, r, "https://127.0.0.1/secret", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()

	_, srvPortStr, _ := net.SplitHostPort(srv.Listener.Addr().String())
	srvPort, _ := strconv.Atoi(srvPortStr)

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			return
		}
		c, _, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = c.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = copyClose(upstream, c) }()
		go func() { _, _ = copyClose(c, upstream) }()
	}))
	defer proxySrv.Close()

	cfg := DefaultSubscriptionFetchConfig()
	if cfg.UserAgent != "clash.meta/1.19.0" || cfg.MaxRedirects != 2 {
		t.Fatalf("unexpected DefaultSubscriptionFetchConfig: ua=%q maxRedirects=%d", cfg.UserAgent, cfg.MaxRedirects)
	}
	cfg.Resolver = &fakeResolver{
		records: map[string][]netip.Addr{
			"sub.example.com": {netip.MustParseAddr("1.1.1.1")},
		},
	}
	cfg.AllowedPorts = []uint16{uint16(srvPort)}
	cfg.tlsConfigOverride = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	fetcher := NewSubscriptionFetcher(cfg)

	base := "https://sub.example.com:" + srvPortStr

	// 1. 2 跳 HTTPS→HTTPS 重定向成功，并验证默认 UA
	body, err := fetcher.Fetch(context.Background(), base+"/hop0", proxySrv.URL)
	if err != nil {
		t.Fatalf("expected 2-hop redirect to succeed, got %v", err)
	}
	if gotUA != "clash.meta/1.19.0" {
		t.Fatalf("expected User-Agent clash.meta/1.19.0, got %q", gotUA)
	}
	if !strings.Contains(string(body), "proxies:") {
		t.Fatalf("unexpected body: %q", string(body))
	}

	// 2. 3 跳重定向超出 MaxRedirects=2 被拒绝
	if _, err := fetcher.Fetch(context.Background(), base+"/too-many-0", proxySrv.URL); ErrorCode(err) != CodeSubRedirectBlocked {
		t.Fatalf("expected SUBSCRIPTION_REDIRECT_BLOCKED for 3 hops, got %v", err)
	}

	// 3. HTTPS→HTTP 降级重定向被拒绝
	if _, err := fetcher.Fetch(context.Background(), base+"/downgrade", proxySrv.URL); ErrorCode(err) != CodeSubRedirectBlocked {
		t.Fatalf("expected SUBSCRIPTION_REDIRECT_BLOCKED for downgrade, got %v", err)
	}

	// 4. HTTPS→私网 IP 重定向仍被 SSRF 拦截
	if _, err := fetcher.Fetch(context.Background(), base+"/to-private", proxySrv.URL); ErrorCode(err) != CodeBlockedAddress {
		t.Fatalf("expected BLOCKED_ADDRESS for private redirect, got %v", err)
	}

	// 5. 显式 MaxRedirects: 0 禁用重定向
	noRedirCfg := cfg
	noRedirCfg.MaxRedirects = 0
	noRedirFetcher := NewSubscriptionFetcher(noRedirCfg)
	if _, err := noRedirFetcher.Fetch(context.Background(), base+"/hop0", proxySrv.URL); ErrorCode(err) != CodeSubRedirectBlocked {
		t.Fatalf("expected SUBSCRIPTION_REDIRECT_BLOCKED when MaxRedirects=0, got %v", err)
	}
}

func copyClose(dst, src net.Conn) (int64, error) {
	defer dst.Close()
	buf := make([]byte, 32*1024)
	var total int64
	for {
		n, err := src.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			total += int64(wn)
			if werr != nil {
				return total, werr
			}
		}
		if err != nil {
			return total, err
		}
	}
}
