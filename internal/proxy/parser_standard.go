package proxy

import (
	"net/url"
	"strings"
)

func parseStandard(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, newError(CodeInvalidURI, "代理链接格式无效")
	}
	if u.RawQuery != "" || (u.Path != "" && u.Path != "/") {
		return Node{}, newError(CodeInvalidURI, "标准代理链接不支持路径或查询参数")
	}
	var proto Protocol
	var tlsEnabled bool
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks":
		proto = ProtocolSOCKS5
	case "http":
		proto = ProtocolHTTP
	case "https":
		proto = ProtocolHTTPS
		tlsEnabled = true
	default:
		return Node{}, newError(CodeUnsupportedProtocol, "不支持的代理协议")
	}
	host := u.Hostname()
	port, err := parsePortString(u.Port())
	if err != nil {
		return Node{}, err
	}
	var auth NodeAuth
	if u.User != nil {
		auth.Username = u.User.Username()
		auth.Password, _ = u.User.Password()
		if auth.Username == "" {
			return Node{}, newError(CodeInvalidInput, "代理认证用户名不能为空")
		}
	}
	var tlsOpts TLSOptions
	if tlsEnabled {
		tlsOpts = TLSOptions{
			Enabled:    true,
			ServerName: host,
		}
	}
	return Node{
		Name:     decodeFragmentName(u.Fragment),
		Protocol: proto,
		Server:   host,
		Port:     port,
		Auth:     auth,
		TLS:      tlsOpts,
	}, nil
}
