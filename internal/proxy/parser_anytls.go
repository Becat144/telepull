package proxy

import (
	"net/url"
	"strings"
)

func parseAnyTLS(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, newError(CodeInvalidURI, "AnyTLS 链接格式无效")
	}
	if u.User == nil {
		return Node{}, newError(CodeMissingParam, "AnyTLS 缺少认证密码")
	}
	password := u.User.Username()
	if pwd, has := u.User.Password(); has && pwd != "" {
		password = password + ":" + pwd
	}
	if password == "" {
		return Node{}, newError(CodeMissingParam, "AnyTLS 缺少认证密码")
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

	sni := q["sni"]
	if sni == "" {
		sni = q["servername"]
	}
	if sni == "" {
		sni = host
	}

	return Node{
		Name:     decodeFragmentName(u.Fragment),
		Protocol: ProtocolAnyTLS,
		Server:   host,
		Port:     port,
		Auth: NodeAuth{
			Password: password,
		},
		TLS: TLSOptions{
			Enabled:     true,
			Insecure:    insecure,
			ServerName:  sni,
			ALPN:        splitALPN(q["alpn"]),
			Fingerprint: q["fp"],
		},
	}, nil
}
