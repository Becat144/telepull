package proxy

import (
	"net/url"
	"strings"
)

func parseVLESS(raw string) (Node, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Node{}, newError(CodeInvalidURI, "VLESS 链接格式无效")
	}
	if u.User == nil || u.User.Username() == "" {
		return Node{}, newError(CodeMissingParam, "VLESS 缺少 UUID")
	}
	if _, hasPwd := u.User.Password(); hasPwd {
		return Node{}, newError(CodeInvalidURI, "VLESS 用户信息格式无效")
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
	if netType == "raw" {
		netType = "tcp"
	}
	if !allowedTransports[netType] {
		return Node{}, newError(CodeUnsupportedParam, "不支持的 VLESS 传输类型")
	}

	security := strings.ToLower(q["security"])
	if security == "" {
		security = "none"
	}
	var tlsOpts TLSOptions
	switch security {
	case "none":
		tlsOpts.Enabled = false
	case "tls":
		tlsOpts = TLSOptions{
			Enabled:     true,
			Insecure:    insecure,
			ServerName:  q["sni"],
			ALPN:        splitALPN(q["alpn"]),
			Fingerprint: strings.ToLower(q["fp"]),
		}
	case "reality":
		pbk := q["pbk"]
		if pbk == "" {
			return Node{}, newError(CodeMissingParam, "VLESS Reality 缺少 pbk 公钥参数")
		}
		sni := q["sni"]
		if sni == "" {
			return Node{}, newError(CodeMissingParam, "VLESS Reality 缺少 sni 参数")
		}
		tlsOpts = TLSOptions{
			Enabled:     true,
			ServerName:  sni,
			ALPN:        splitALPN(q["alpn"]),
			Fingerprint: strings.ToLower(q["fp"]),
			RealityKey:  pbk,
			ShortID:     strings.ToLower(q["sid"]),
		}
	default:
		return Node{}, newError(CodeUnsupportedParam, "不支持的 VLESS security 类型")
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

	flow := strings.ToLower(q["flow"])
	if !allowedVLESSFlows[flow] {
		return Node{}, newError(CodeUnsupportedParam, "不支持的 VLESS flow 参数")
	}

	return Node{
		Name:     decodeFragmentName(u.Fragment),
		Protocol: ProtocolVLESS,
		Server:   host,
		Port:     port,
		Auth: NodeAuth{
			UUID: strings.TrimSpace(u.User.Username()),
		},
		TLS:       tlsOpts,
		Transport: transport,
		Flow:      flow,
	}, nil
}
