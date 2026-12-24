package proxy

import (
	"net"
	"net/url"
	"strings"
)

// parseShadowsocks 支持 SIP002 与 Legacy Base64 两种格式：
// 1. ss://Base64(method:password)@host:port#name
// 2. ss://Base64(method:password@host:port)#name
// 明确拒绝依赖外部插件（plugin 参数）的节点。
func parseShadowsocks(raw string) (Node, error) {
	rest := raw[len("ss://"):]
	var fragment string
	if hash := strings.IndexByte(rest, '#'); hash >= 0 {
		fragment = rest[hash+1:]
		rest = rest[:hash]
	}

	var rawQuery string
	if qIdx := strings.IndexByte(rest, '?'); qIdx >= 0 {
		rawQuery = rest[qIdx+1:]
		rest = rest[:qIdx]
	}
	q, err := parseStrictQuery(rawQuery)
	if err != nil {
		return Node{}, err
	}
	if q["plugin"] != "" {
		return Node{}, newError(CodePluginForbidden, "不支持依赖外部插件的 Shadowsocks 节点")
	}

	var (
		method   string
		password string
		hostPort string
	)

	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		// SIP002: userinfo@host:port
		userPart := rest[:at]
		hostPort = rest[at+1:]
		decodedUser, decErr := decodeBase64Flexible(userPart)
		if decErr != nil {
			// 兼容极少数未 Base64 编码的 user:pass 写法，但必须先经过 URL 解码且包含冒号。
			unescaped, uErr := url.PathUnescape(userPart)
			if uErr != nil || !strings.Contains(unescaped, ":") {
				return Node{}, newError(CodeInvalidURI, "Shadowsocks 认证信息解析失败")
			}
			decodedUser = []byte(unescaped)
		}
		colon := strings.IndexByte(string(decodedUser), ':')
		if colon <= 0 {
			return Node{}, newError(CodeInvalidURI, "Shadowsocks 缺少加密方式或密码")
		}
		method = strings.ToLower(strings.TrimSpace(string(decodedUser[:colon])))
		password = string(decodedUser[colon+1:])
	} else {
		// Legacy: Base64(method:password@host:port)
		decoded, decErr := decodeBase64Flexible(rest)
		if decErr != nil {
			return Node{}, newError(CodeInvalidURI, "Shadowsocks Legacy Base64 解码失败")
		}
		full := string(decoded)
		at = strings.LastIndexByte(full, '@')
		if at <= 0 {
			return Node{}, newError(CodeInvalidURI, "Shadowsocks Legacy 格式无效")
		}
		cred := full[:at]
		hostPort = full[at+1:]
		colon := strings.IndexByte(cred, ':')
		if colon <= 0 {
			return Node{}, newError(CodeInvalidURI, "Shadowsocks 缺少加密方式或密码")
		}
		method = strings.ToLower(strings.TrimSpace(cred[:colon]))
		password = cred[colon+1:]
	}

	hostPort = strings.TrimSuffix(hostPort, "/")
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return Node{}, newError(CodeInvalidHost, "Shadowsocks 主机或端口格式无效")
	}
	port, err := parsePortString(portStr)
	if err != nil {
		return Node{}, err
	}
	if !allowedCiphers[method] {
		return Node{}, newError(CodeUnsupportedParam, "不支持的 Shadowsocks 加密方法")
	}
	if password == "" {
		return Node{}, newError(CodeMissingParam, "Shadowsocks 缺少密码")
	}

	return Node{
		Name:     decodeFragmentName(fragment),
		Protocol: ProtocolShadowsocks,
		Server:   host,
		Port:     port,
		Cipher:   method,
		Auth: NodeAuth{
			Password: password,
		},
	}, nil
}
