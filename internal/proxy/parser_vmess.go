package proxy

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// flexInt 兼容 VMess 分享 JSON 中 port/aid 为数字或字符串的常见变体。
type flexInt struct {
	set bool
	val int
}

func (f *flexInt) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil
	}
	if data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		v, err := strconv.Atoi(s)
		if err != nil {
			return err
		}
		f.val = v
		f.set = true
		return nil
	}
	var v int
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	f.val = v
	f.set = true
	return nil
}

type vmessPayload struct {
	V    any     `json:"v"`
	PS   string  `json:"ps"`
	Add  string  `json:"add"`
	Port flexInt `json:"port"`
	ID   string  `json:"id"`
	Aid  flexInt `json:"aid"`
	Scy  string  `json:"scy"`
	Net  string  `json:"net"`
	Type string  `json:"type"`
	Host string  `json:"host"`
	Path string  `json:"path"`
	TLS  string  `json:"tls"`
	SNI  string  `json:"sni"`
	ALPN string  `json:"alpn"`
	FP   string  `json:"fp"`
}

func parseVMess(raw string) (Node, error) {
	payload := strings.TrimSpace(raw[len("vmess://"):])
	// 忽略可能附带的 fragment。
	if hash := strings.IndexByte(payload, '#'); hash >= 0 {
		payload = payload[:hash]
	}
	if payload == "" {
		return Node{}, newError(CodeInvalidURI, "VMess 链接内容为空")
	}
	decoded, err := decodeBase64Flexible(payload)
	if err != nil {
		return Node{}, newError(CodeInvalidURI, "VMess Base64 解码失败")
	}
	if len(decoded) > MaxVMessJSONBytes {
		return Node{}, newError(CodeInputTooLarge, "VMess JSON 超出大小限制")
	}

	// 检测顶层 JSON 重复键（避免字段覆盖攻击）。
	if err := rejectDuplicateJSONKeys(decoded); err != nil {
		return Node{}, err
	}

	var p vmessPayload
	if err := json.Unmarshal(decoded, &p); err != nil {
		return Node{}, newError(CodeInvalidURI, "VMess JSON 解析失败")
	}
	if strings.TrimSpace(p.Add) == "" {
		return Node{}, newError(CodeMissingParam, "VMess 缺少服务器地址")
	}
	if !p.Port.set || p.Port.val <= 0 || p.Port.val > 65535 {
		return Node{}, newError(CodeInvalidPort, "VMess 端口无效")
	}
	if strings.TrimSpace(p.ID) == "" {
		return Node{}, newError(CodeMissingParam, "VMess 缺少 UUID")
	}
	if p.Aid.set && (p.Aid.val < 0 || p.Aid.val > 64) {
		return Node{}, newError(CodeInvalidInput, "VMess alterId 超出范围")
	}

	netType := strings.ToLower(strings.TrimSpace(p.Net))
	if netType == "" {
		netType = "tcp"
	}
	if !allowedTransports[netType] {
		return Node{}, newError(CodeUnsupportedParam, "不支持的 VMess 传输类型")
	}

	cipher := strings.ToLower(strings.TrimSpace(p.Scy))
	if cipher == "" {
		cipher = "auto"
	}
	if !allowedVMessCiphers[cipher] {
		return Node{}, newError(CodeUnsupportedParam, "不支持的 VMess 加密方式")
	}

	tlsStr := strings.ToLower(strings.TrimSpace(p.TLS))
	var tlsOpts TLSOptions
	switch tlsStr {
	case "", "none":
		tlsOpts.Enabled = false
	case "tls":
		sni := strings.TrimSpace(p.SNI)
		if sni == "" && strings.TrimSpace(p.Host) != "" && netType == "ws" {
			sni = strings.TrimSpace(p.Host)
		}
		tlsOpts = TLSOptions{
			Enabled:     true,
			ServerName:  sni,
			ALPN:        splitALPN(p.ALPN),
			Fingerprint: strings.ToLower(strings.TrimSpace(p.FP)),
		}
	default:
		return Node{}, newError(CodeUnsupportedParam, "不支持的 VMess tls 参数")
	}

	transport := Transport{Type: netType}
	switch netType {
	case "ws":
		transport.Path = strings.TrimSpace(p.Path)
		if transport.Path == "" {
			transport.Path = "/"
		}
		transport.Host = strings.TrimSpace(p.Host)
	case "grpc":
		transport.ServiceName = strings.TrimSpace(p.Path)
	}

	return Node{
		Name:     strings.TrimSpace(p.PS),
		Protocol: ProtocolVMess,
		Server:   strings.TrimSpace(p.Add),
		Port:     uint16(p.Port.val),
		Auth: NodeAuth{
			UUID:    strings.TrimSpace(p.ID),
			AlterID: p.Aid.val,
		},
		TLS:       tlsOpts,
		Transport: transport,
		Cipher:    cipher,
	}, nil
}

func rejectDuplicateJSONKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return newError(CodeInvalidURI, "VMess JSON 格式无效")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return newError(CodeInvalidURI, "VMess JSON 必须为对象")
	}
	seen := make(map[string]bool)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return newError(CodeInvalidURI, "VMess JSON 键解析失败")
		}
		key, ok := kTok.(string)
		if !ok {
			return newError(CodeInvalidURI, "VMess JSON 键必须为字符串")
		}
		lk := strings.ToLower(key)
		if seen[lk] {
			return newError(CodeConflictingParam, "VMess JSON 包含重复字段")
		}
		seen[lk] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return newError(CodeInvalidURI, "VMess JSON 值解析失败")
		}
	}
	return nil
}
