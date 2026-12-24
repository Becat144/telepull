package proxy

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseVLESS(t *testing.T) {
	uuid := "11111111-2222-3333-4444-555555555555"

	t.Run("TCP Reality Vision", func(t *testing.T) {
		uri := "vless://" + uuid + "@example.com:443?security=reality&type=tcp&flow=xtls-rprx-vision&sni=www.cloudflare.com&fp=chrome&pbk=abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG&sid=01ab#Reality%20%E8%8A%82%E7%82%B9"
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.Protocol != ProtocolVLESS || n.Server != "example.com" || n.Port != 443 {
			t.Fatalf("unexpected node: %+v", n.Summary())
		}
		if n.Name != "Reality 节点" {
			t.Fatalf("unexpected name: %q", n.Name)
		}
		if n.Flow != "xtls-rprx-vision" || n.TLS.RealityKey == "" || n.TLS.ShortID != "01ab" || n.TLS.Fingerprint != "chrome" {
			t.Fatalf("unexpected tls/flow: %+v %q", n.TLS, n.Flow)
		}
		if !strings.HasPrefix(n.ID, "node_") {
			t.Fatalf("unexpected id: %q", n.ID)
		}
	})

	t.Run("WS TLS", func(t *testing.T) {
		uri := "vless://" + uuid + "@[2606:4700:4700::1111]:8443?security=tls&type=ws&path=/ws&host=cdn.example.com&sni=cdn.example.com&alpn=h2,http/1.1#IPv6"
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.Server != "2606:4700:4700::1111" || n.Port != 8443 {
			t.Fatalf("unexpected host/port: %s:%d", n.Server, n.Port)
		}
		if n.Transport.Type != "ws" || n.Transport.Path != "/ws" || n.Transport.Host != "cdn.example.com" {
			t.Fatalf("unexpected transport: %+v", n.Transport)
		}
		if len(n.TLS.ALPN) != 2 {
			t.Fatalf("unexpected alpn: %v", n.TLS.ALPN)
		}
	})

	t.Run("Reject missing Reality pbk", func(t *testing.T) {
		uri := "vless://" + uuid + "@example.com:443?security=reality&sni=www.cloudflare.com"
		if _, err := ParseNode(uri); ErrorCode(err) != CodeMissingParam {
			t.Fatalf("expected MISSING_PARAM, got %v", err)
		}
	})

	t.Run("Allow insecure", func(t *testing.T) {
		uri := "vless://" + uuid + "@example.com:443?security=tls&allowInsecure=1"
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("expected allowInsecure=1 to succeed, got %v", err)
		}
		if !n.TLS.Enabled || !n.TLS.Insecure {
			t.Fatalf("expected TLS.Insecure=true, got %+v", n.TLS)
		}
	})

	t.Run("Reject conflicting duplicate param", func(t *testing.T) {
		uri := "vless://" + uuid + "@example.com:443?security=tls&security=none"
		if _, err := ParseNode(uri); ErrorCode(err) != CodeConflictingParam {
			t.Fatalf("expected CONFLICTING_PARAM, got %v", err)
		}
	})

	t.Run("Reject vision on ws", func(t *testing.T) {
		uri := "vless://" + uuid + "@example.com:443?security=tls&type=ws&flow=xtls-rprx-vision"
		if _, err := ParseNode(uri); ErrorCode(err) != CodeConflictingParam {
			t.Fatalf("expected CONFLICTING_PARAM, got %v", err)
		}
	})
}

func TestParseVMess(t *testing.T) {
	t.Run("String port and WS TLS", func(t *testing.T) {
		rawJSON := `{"v":"2","ps":"香港节点","add":"hk.example.com","port":"443","id":"11111111-2222-3333-4444-555555555555","aid":"0","scy":"auto","net":"ws","host":"ws.example.com","path":"/vmess","tls":"tls","sni":"ws.example.com"}`
		uri := "vmess://" + base64.RawStdEncoding.EncodeToString([]byte(rawJSON))
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.Protocol != ProtocolVMess || n.Port != 443 || n.Name != "香港节点" || !n.TLS.Enabled || n.Transport.Type != "ws" {
			t.Fatalf("unexpected node: %+v", n.Summary())
		}
	})

	t.Run("Numeric port", func(t *testing.T) {
		rawJSON := `{"ps":"num","add":"1.1.1.1","port":8080,"id":"11111111-2222-3333-4444-555555555555","aid":0,"net":"tcp"}`
		uri := "vmess://" + base64.StdEncoding.EncodeToString([]byte(rawJSON))
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.Port != 8080 || n.TLS.Enabled {
			t.Fatalf("unexpected node: %+v", n.Summary())
		}
	})

	t.Run("Reject duplicate JSON keys", func(t *testing.T) {
		rawJSON := `{"add":"a.com","add":"b.com","port":443,"id":"11111111-2222-3333-4444-555555555555"}`
		uri := "vmess://" + base64.StdEncoding.EncodeToString([]byte(rawJSON))
		if _, err := ParseNode(uri); ErrorCode(err) != CodeConflictingParam {
			t.Fatalf("expected CONFLICTING_PARAM, got %v", err)
		}
	})
}

func TestParseTrojan(t *testing.T) {
	uri := "trojan://secretpass@example.com:443?sni=tls.example.com&type=ws&path=/tr&host=ws.example.com#TrojanNode"
	n, err := ParseNode(uri)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n.Protocol != ProtocolTrojan || n.Auth.Password != "secretpass" || !n.TLS.Enabled || n.TLS.ServerName != "tls.example.com" || n.Transport.Type != "ws" {
		t.Fatalf("unexpected trojan node: %+v", n)
	}
	nInsecure, err := ParseNode("trojan://pass@example.com:443?allowInsecure=1")
	if err != nil || !nInsecure.TLS.Insecure {
		t.Fatalf("expected trojan allowInsecure=1 to set TLS.Insecure=true, got %+v, %v", nInsecure, err)
	}
}

func TestParseShadowsocks(t *testing.T) {
	t.Run("SIP002", func(t *testing.T) {
		userinfo := base64.RawURLEncoding.EncodeToString([]byte("aes-256-gcm:my-secret-pwd"))
		uri := "ss://" + userinfo + "@1.2.3.4:8388#SS-SIP002"
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.Protocol != ProtocolShadowsocks || n.Cipher != "aes-256-gcm" || n.Auth.Password != "my-secret-pwd" || n.Port != 8388 {
			t.Fatalf("unexpected ss node: %+v", n)
		}
	})

	t.Run("Legacy base64", func(t *testing.T) {
		payload := base64.StdEncoding.EncodeToString([]byte("chacha20-ietf-poly1305:legacy-pass@1.2.3.4:9443"))
		uri := "ss://" + payload + "#SS-Legacy"
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.Cipher != "chacha20-ietf-poly1305" || n.Auth.Password != "legacy-pass" || n.Port != 9443 {
			t.Fatalf("unexpected ss node: %+v", n)
		}
	})

	t.Run("Reject external plugin", func(t *testing.T) {
		userinfo := base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:pwd"))
		uri := "ss://" + userinfo + "@1.2.3.4:8388/?plugin=obfs-local%3Bobfs%3Dhttp#Bad"
		if _, err := ParseNode(uri); ErrorCode(err) != CodePluginForbidden {
			t.Fatalf("expected PLUGIN_FORBIDDEN, got %v", err)
		}
	})

	t.Run("Reject unsupported cipher", func(t *testing.T) {
		userinfo := base64.RawURLEncoding.EncodeToString([]byte("rc4-md5:pwd"))
		uri := "ss://" + userinfo + "@1.2.3.4:8388#Weak"
		if _, err := ParseNode(uri); ErrorCode(err) != CodeUnsupportedParam {
			t.Fatalf("expected UNSUPPORTED_PARAM, got %v", err)
		}
	})
}

func TestParseHysteria2(t *testing.T) {
	for _, scheme := range []string{"hysteria2://", "hy2://"} {
		uri := scheme + "my-hy2-pass@hy.example.com:443?sni=hy.example.com&alpn=h3#HY2"
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("%s unexpected error: %v", scheme, err)
		}
		if n.Protocol != ProtocolHysteria2 || n.Auth.Password != "my-hy2-pass" || !n.TLS.Enabled || n.TLS.ServerName != "hy.example.com" {
			t.Fatalf("unexpected hy2 node: %+v", n)
		}
	}
	hyInsecure, err := ParseNode("hy2://pass@hy.example.com:443?insecure=1")
	if err != nil || !hyInsecure.TLS.Insecure {
		t.Fatalf("expected hy2 insecure=1 to set TLS.Insecure=true, got %+v, %v", hyInsecure, err)
	}
	hyObfs, err := ParseNode("hy2://pass@hy.example.com:443?obfs=salamander&obfs-password=obfspwd&mport=20000-50000")
	if err != nil || hyObfs.ObfsType != "salamander" || hyObfs.ObfsPassword != "obfspwd" || len(hyObfs.ServerPorts) != 1 || hyObfs.ServerPorts[0] != "20000:50000" {
		t.Fatalf("expected hy2 obfs+mport to succeed, got %+v, %v", hyObfs, err)
	}
	if _, err := ParseNode("hy2://pass@hy.example.com:443?obfs=salamander"); ErrorCode(err) != CodeMissingParam {
		t.Fatalf("expected MISSING_PARAM for obfs without password, got %v", err)
	}
}

func TestParseStandard(t *testing.T) {
	cases := []struct {
		uri   string
		proto Protocol
		tls   bool
	}{
		{"socks5://user:pass@127.0.0.1:7890#Local", ProtocolSOCKS5, false},
		{"socks://127.0.0.1:1080", ProtocolSOCKS5, false},
		{"http://u:p@proxy.example.com:8080", ProtocolHTTP, false},
		{"https://u:p@proxy.example.com:8443", ProtocolHTTPS, true},
	}
	for _, tc := range cases {
		n, err := ParseNode(tc.uri)
		if err != nil {
			t.Fatalf("%s unexpected error: %v", tc.uri, err)
		}
		if n.Protocol != tc.proto || n.TLS.Enabled != tc.tls {
			t.Fatalf("%s got proto=%s tls=%v", tc.uri, n.Protocol, n.TLS.Enabled)
		}
	}
}

func TestParseImportAndRedact(t *testing.T) {
	rawList := "\xef\xbb\xbf# comment\r\n" +
		"trojan://super-secret-pass@example.com:443#N1\r\n" +
		"trojan://super-secret-pass@example.com:443#N1-dup\r\n" +
		"invalid://raw-secret-token@evil.example.com:999\r\n" +
		"socks5://1.1.1.1:1080#S1\r\n"

	// 测试 Base64 URL-safe 无填充自动识别
	encoded := base64.RawURLEncoding.EncodeToString([]byte(rawList))
	res, err := ParseImport([]byte(encoded), ImportFormatAuto)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(res.Nodes))
	}
	if len(res.Warnings) != 1 || res.Warnings[0].Code != CodeDuplicateNode {
		t.Fatalf("expected 1 duplicate warning, got %+v", res.Warnings)
	}
	if len(res.Rejected) != 1 || res.Rejected[0].Line != 4 || res.Rejected[0].Code != CodeUnsupportedProtocol {
		t.Fatalf("expected 1 rejected at line 4, got %+v", res.Rejected)
	}
	if strings.Contains(res.Rejected[0].Message, "raw-secret-token") {
		t.Fatalf("rejected issue leaked raw URI secret!")
	}

	if got := RedactURI("trojan://secret@example.com:443#name"); got != "trojan://[REDACTED]" {
		t.Fatalf("unexpected redact output: %q", got)
	}
	if got := RedactURI("vmess://eyJhZGQiOiIxLjEuMS4xIn0"); got != "vmess://[REDACTED]" {
		t.Fatalf("unexpected vmess redact output: %q", got)
	}
}
