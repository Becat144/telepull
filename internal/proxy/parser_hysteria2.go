package proxy

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func parseHysteria2(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, newError(CodeInvalidURI, "Hysteria2 链接格式无效")
	}
	if u.User == nil {
		return Node{}, newError(CodeMissingParam, "Hysteria2 缺少认证密码")
	}
	password := u.User.Username()
	if pwd, has := u.User.Password(); has && pwd != "" {
		password = password + ":" + pwd
	}
	if password == "" {
		return Node{}, newError(CodeMissingParam, "Hysteria2 缺少认证密码")
	}
	host := u.Hostname()
	port, err := parsePortString(u.Port())
	if err != nil {
		return Node{}, err
	}
	q, err := parseStrictQuery(u.RawQuery)
	if err != nil {
		return Node{}, err
	}
	insecure := q["insecure"] == "1" || strings.EqualFold(q["insecure"], "true") ||
		q["allowinsecure"] == "1" || strings.EqualFold(q["allowinsecure"], "true")

	var obfsType, obfsPassword string
	if obfs := strings.ToLower(strings.TrimSpace(q["obfs"])); obfs != "" && obfs != "none" {
		if obfs != "salamander" {
			return Node{}, newError(CodeUnsupportedParam, "不支持的 Hysteria2 混淆类型")
		}
		obfsPassword = q["obfs-password"]
		if obfsPassword == "" || len(obfsPassword) > MaxCredentialBytes || hasUnsafeRunes(obfsPassword) {
			return Node{}, newError(CodeMissingParam, "Hysteria2 混淆密码缺失或无效")
		}
		obfsType = "salamander"
	}

	var serverPorts []string
	if mport := strings.TrimSpace(q["mport"]); mport != "" {
		serverPorts, err = parseHysteria2Ports(mport)
		if err != nil {
			return Node{}, err
		}
	}

	sni := q["sni"]
	if sni == "" {
		sni = host
	}

	return Node{
		Name:         decodeFragmentName(u.Fragment),
		Protocol:     ProtocolHysteria2,
		Server:       host,
		Port:         port,
		ServerPorts:  serverPorts,
		ObfsType:     obfsType,
		ObfsPassword: obfsPassword,
		Auth: NodeAuth{
			Password: password,
		},
		TLS: TLSOptions{
			Enabled:    true,
			Insecure:   insecure,
			ServerName: sni,
			ALPN:       splitALPN(q["alpn"]),
		},
	}, nil
}

// parseHysteria2Ports 将 Clash/Mihomo 的 ports 或 URI 的 mport（如 "20000-50000,443" 或 "20000-30000/40000-50000"）
// 规范化为 sing-box server_ports 格式（["20000:50000", "443:443"]）。
func parseHysteria2Ports(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 512 || hasUnsafeRunes(raw) {
		return nil, newError(CodeInvalidPort, "Hysteria2 端口跳跃范围无效")
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '/'
	})
	if len(parts) == 0 || len(parts) > 32 {
		return nil, newError(CodeInvalidPort, "Hysteria2 端口跳跃范围数量无效")
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		sepIdx := strings.IndexAny(p, "-:")
		if sepIdx < 0 {
			v, err := strconv.ParseUint(p, 10, 16)
			if err != nil || v == 0 {
				return nil, newError(CodeInvalidPort, "Hysteria2 端口跳跃包含无效端口")
			}
			out = append(out, fmt.Sprintf("%d:%d", v, v))
			continue
		}
		startStr := strings.TrimSpace(p[:sepIdx])
		endStr := strings.TrimSpace(p[sepIdx+1:])
		if strings.ContainsAny(endStr, "-:") {
			return nil, newError(CodeInvalidPort, "Hysteria2 端口跳跃区间格式无效")
		}
		start, err1 := strconv.ParseUint(startStr, 10, 16)
		end, err2 := strconv.ParseUint(endStr, 10, 16)
		if err1 != nil || err2 != nil || start == 0 || end == 0 || start > end {
			return nil, newError(CodeInvalidPort, "Hysteria2 端口跳跃区间无效")
		}
		out = append(out, fmt.Sprintf("%d:%d", start, end))
	}
	if len(out) == 0 {
		return nil, newError(CodeInvalidPort, "Hysteria2 端口跳跃范围为空")
	}
	return out, nil
}
