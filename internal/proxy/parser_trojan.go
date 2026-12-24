package proxy

import (
	"net/url"
	"strings"
)

func parseTrojan(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, newError(CodeInvalidURI, "Trojan 链接格式无效")
	}
	if u.User == nil {
		return Node{}, newError(CodeMissingParam, "Trojan 缺少密码")
	}
	password := u.User.Username()
	if pwdPart, hasColon := u.User.Password(); hasColon {
		password = password + ":" + pwdPart
	}
	if password == "" {
		return Node{}, newError(CodeMissingParam, "Trojan 缺少密码")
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

	insecure := q["allowinsecure"] == "1" || strings.EqualFold(q["allowinsecure"], "true") ||
		q["insecure"] == "1" || strings.EqualFold(q["insecure"], "true")

	netType := strings.ToLower(q["type"])
	if netType == "" {
		netType = "tcp"
	}
	if !allowedTransports[netType] {
		return Node{}, newError(CodeUnsupportedParam, "不支持的 Trojan 传输类型")
	}

	transport := Transport{Type: netType}
	switch netType {
	case "ws":
		transport.Path = q["path"]
		if transport.Path == "" {
			transport.Path = "/"
		}
		transport.Host = q["host"]
	case "grpc":
		transport.ServiceName = q["servicename"]
	}

	sni := q["sni"]
	if sni == "" {
		sni = q["peer"]
	}
	if sni == "" {
		sni = host
	}

	return Node{
		Name:     decodeFragmentName(u.Fragment),
		Protocol: ProtocolTrojan,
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
			Fingerprint: strings.ToLower(q["fp"]),
		},
		Transport: transport,
	}, nil
}
