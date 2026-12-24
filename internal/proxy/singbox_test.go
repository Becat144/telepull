package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSingBoxBuildConfigMinimalAndSafe(t *testing.T) {
	ep, err := GenerateEndpoint(49152)
	if err != nil {
		t.Fatalf("gen endpoint: %v", err)
	}

	nodes := []string{
		"vless://11111111-2222-3333-4444-555555555555@example.com:443?security=reality&type=tcp&flow=xtls-rprx-vision&sni=www.cloudflare.com&fp=chrome&pbk=abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG&sid=01ab#VLESS",
		"trojan://pass@example.com:443?sni=tls.example.com&type=ws&path=/tr&host=ws.example.com#Trojan",
		"hy2://hy2pass@example.com:443?sni=hy.example.com#HY2",
		"socks5://u:p@1.1.1.1:1080#S5",
		"https://u:p@example.com:8443#HTTPS",
	}

	core := &SingBoxCore{ServerIPOverride: "1.1.1.1"}
	for _, uri := range nodes {
		n, err := ParseNode(uri)
		if err != nil {
			t.Fatalf("parse %s: %v", uri, err)
		}
		cfgBytes, err := core.BuildConfig(n, ep)
		if err != nil {
			t.Fatalf("build config %s: %v", n.Protocol, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(cfgBytes, &doc); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		logObj := doc["log"].(map[string]any)
		if disabled, _ := logObj["disabled"].(bool); !disabled {
			t.Fatalf("expected log.disabled=true")
		}
		inbounds := doc["inbounds"].([]any)
		if len(inbounds) != 1 {
			t.Fatalf("expected 1 inbound, got %d", len(inbounds))
		}
		ib := inbounds[0].(map[string]any)
		if ib["type"] != "socks" || ib["listen"] != "127.0.0.1" || int(ib["listen_port"].(float64)) != 49152 {
			t.Fatalf("unexpected inbound: %+v", ib)
		}
		users := ib["users"].([]any)
		if len(users) != 1 {
			t.Fatalf("expected random auth user on socks inbound")
		}
		outbounds := doc["outbounds"].([]any)
		if len(outbounds) != 1 {
			t.Fatalf("expected 1 outbound, got %d", len(outbounds))
		}
		ob := outbounds[0].(map[string]any)
		if ob["server"] != "1.1.1.1" {
			t.Fatalf("expected ServerIPOverride applied, got %v", ob["server"])
		}
		// 确认 TLS SNI 保留原域名而非被 IP 覆盖
		if n.TLS.Enabled {
			tlsObj := ob["tls"].(map[string]any)
			if tlsObj["server_name"] == "1.1.1.1" {
				t.Fatalf("TLS server_name must preserve original hostname, got IP")
			}
			if _, hasInsecure := tlsObj["insecure"]; hasInsecure {
				t.Fatalf("TLS insecure field must never be emitted")
			}
		}
		route := doc["route"].(map[string]any)
		if route["final"] != "selected-node" {
			t.Fatalf("unexpected route.final: %v", route["final"])
		}
	}

	// 拒绝非 127.0.0.1 监听
	badEP := ep
	badEP.Host = "0.0.0.0"
	n, _ := ParseNode("socks5://1.1.1.1:1080")
	if _, err := core.BuildConfig(n, badEP); ErrorCode(err) != CodeInvalidHost {
		t.Fatalf("expected INVALID_HOST for 0.0.0.0 listen, got %v", err)
	}
}

func TestClassifySingBoxErrorRedactsSecrets(t *testing.T) {
	raw := `FATAL[0000] decode config: {"password":"SUPER_SECRET_PASSWORD","uuid":"11111111-2222-3333-4444-555555555555"}`
	msg := classifySingBoxError(raw)
	if strings.Contains(msg, "SUPER_SECRET_PASSWORD") || strings.Contains(msg, "11111111") {
		t.Fatalf("classified error leaked secrets: %q", msg)
	}
}
