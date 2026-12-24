package proxy

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxClashYAMLDepth = 32
	maxClashYAMLNodes = 500_000
)

var errNoClashProxies = errors.New("clash yaml missing proxies key")

// looksLikeClashYAML 快速检测文本是否包含顶层 `proxies:` 键（忽略 BOM、空行与注释）。
func looksLikeClashYAML(content string) bool {
	content = strings.TrimPrefix(content, string(utf8BOM))
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	for _, line := range strings.Split(normalized, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '#' {
			continue
		}
		if matchTopLevelProxiesKey(line) {
			return true
		}
	}
	return false
}

func matchTopLevelProxiesKey(line string) bool {
	var rest string
	switch {
	case strings.HasPrefix(line, "proxies:"):
		rest = line[len("proxies:"):]
	case strings.HasPrefix(line, `"proxies":`):
		rest = line[len(`"proxies":`):]
	case strings.HasPrefix(line, `'proxies':`):
		rest = line[len(`'proxies':`):]
	default:
		return false
	}
	if rest == "" {
		return true
	}
	switch rest[0] {
	case ' ', '\t', '#', '[':
		return true
	default:
		return false
	}
}

func parseClashYAMLWithOptions(data []byte, maxBytes, maxNodes int, opts NodeValidationOptions) (ImportResult, error) {
	data = bytes.TrimPrefix(data, utf8BOM)
	if len(data) > maxBytes {
		return ImportResult{}, newError(CodeInputTooLarge, "导入内容超出大小限制")
	}
	if !utf8.Valid(data) {
		return ImportResult{}, newError(CodeInvalidInput, "导入内容不是有效的 UTF-8 文本")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return ImportResult{}, newError(CodeInvalidInput, "导入内容为空")
	}

	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		return ImportResult{}, newError(CodeInvalidInput, "Mihomo / Clash YAML 解析失败")
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return ImportResult{}, errNoClashProxies
	}

	// 在展开或反序列化任何节点前检查 AST，防御 anchor/alias 炸弹与超深嵌套。
	if err := validateYAMLASTSafety(&doc); err != nil {
		return ImportResult{}, err
	}

	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return ImportResult{}, errNoClashProxies
	}

	var proxiesVal *yaml.Node
	seenProxies := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		kNode, vNode := root.Content[i], root.Content[i+1]
		if kNode.Kind != yaml.ScalarNode {
			continue
		}
		if kNode.Value == "proxies" {
			if seenProxies {
				return ImportResult{}, newError(CodeConflictingParam, "Clash 配置包含重复的 proxies 字段")
			}
			seenProxies = true
			proxiesVal = vNode
		}
	}
	if !seenProxies {
		return ImportResult{}, errNoClashProxies
	}

	res := ImportResult{
		Nodes:    []Node{},
		Rejected: []ImportIssue{},
		Warnings: []ImportIssue{},
	}
	if proxiesVal == nil || (proxiesVal.Kind == yaml.ScalarNode && proxiesVal.Tag == "!!null") {
		return res, nil
	}
	if proxiesVal.Kind != yaml.SequenceNode {
		return ImportResult{}, newError(CodeInvalidInput, "Clash 配置的 proxies 字段必须是列表")
	}

	seen := make(map[string]bool)
	now := time.Now().Unix()

	for idx, item := range proxiesVal.Content {
		lineNo := item.Line
		if lineNo <= 0 {
			lineNo = idx + 1
		}
		node, err := parseClashProxyNode(item, opts)
		if err != nil {
			code := ErrorCode(err)
			if code == "" {
				code = CodeInvalidInput
			}
			msg := "节点配置格式无效"
			if pe, ok := err.(*Error); ok && pe.Message != "" {
				msg = pe.Message
			}
			res.Rejected = append(res.Rejected, ImportIssue{
				Line:    lineNo,
				Code:    code,
				Message: msg,
			})
			continue
		}

		fp := nodeFingerprint(node)
		if seen[fp] {
			res.Warnings = append(res.Warnings, ImportIssue{
				Line:    lineNo,
				Code:    CodeDuplicateNode,
				Message: "检测到重复节点，已跳过",
			})
			continue
		}
		if len(res.Nodes) >= maxNodes {
			res.Rejected = append(res.Rejected, ImportIssue{
				Line:    lineNo,
				Code:    CodeTooManyNodes,
				Message: "节点数量超出上限",
			})
			continue
		}

		id, err := GenerateID("node")
		if err != nil {
			return ImportResult{}, err
		}
		node.ID = id
		node.CreatedAt = now
		node.UpdatedAt = now
		if node.Name == "" {
			node.Name = fmt.Sprintf("%s-%s:%d", node.Protocol, node.Server, node.Port)
		}
		node.Name = sanitizeName(node.Name, MaxNodeNameRunes, fmt.Sprintf("%s:%d", node.Server, node.Port))

		seen[fp] = true
		res.Nodes = append(res.Nodes, node)
	}

	return res, nil
}

// validateYAMLASTSafety 使用显式栈遍历 YAML AST，拒绝锚点/引用（防 billion laughs）与超深嵌套。
func validateYAMLASTSafety(root *yaml.Node) error {
	type frame struct {
		node  *yaml.Node
		depth int
	}
	stack := []frame{{node: root, depth: 0}}
	count := 0

	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur.node == nil {
			continue
		}
		count++
		if count > maxClashYAMLNodes {
			return newError(CodeInputTooLarge, "YAML 节点数量超出安全上限")
		}
		if cur.depth > maxClashYAMLDepth {
			return newError(CodeInputTooLarge, "YAML 嵌套层级超出安全上限")
		}
		if cur.node.Kind == yaml.AliasNode || cur.node.Anchor != "" {
			return newError(CodeInvalidInput, "出于安全考虑，拒绝包含 YAML 锚点或引用的配置")
		}
		for i := len(cur.node.Content) - 1; i >= 0; i-- {
			stack = append(stack, frame{
				node:  cur.node.Content[i],
				depth: cur.depth + 1,
			})
		}
	}
	return nil
}

func parseClashProxyNode(item *yaml.Node, opts NodeValidationOptions) (Node, error) {
	fields, err := yamlNodeMap(item)
	if err != nil {
		return Node{}, err
	}

	rawType, err := yamlScalarString(fields["type"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "节点 type 字段格式无效")
	}
	typ := strings.ToLower(strings.TrimSpace(rawType))
	if typ == "" {
		return Node{}, newError(CodeMissingParam, "节点缺少 type 字段")
	}

	skipVerify, err := yamlOptionalBool(fields["skip-cert-verify"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "skip-cert-verify 字段格式无效")
	}

	name, err := yamlScalarString(fields["name"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "节点 name 字段格式无效")
	}
	name = sanitizeName(name, MaxNodeNameRunes, "")

	server, err := yamlScalarString(fields["server"])
	if err != nil {
		return Node{}, newError(CodeInvalidHost, "节点 server 字段格式无效")
	}
	server = strings.TrimSpace(server)

	port, err := yamlPort(fields["port"])
	if err != nil {
		return Node{}, err
	}

	var node Node
	switch typ {
	case "vless":
		node, err = parseClashVLESS(fields, name, server, port)
	case "vmess":
		node, err = parseClashVMess(fields, name, server, port)
	case "trojan":
		node, err = parseClashTrojan(fields, name, server, port)
	case "ss", "shadowsocks":
		node, err = parseClashSS(fields, name, server, port)
	case "hysteria2", "hy2":
		node, err = parseClashHysteria2(fields, name, server, port)
	case "anytls":
		node, err = parseClashAnyTLS(fields, name, server, port)
	case "socks5", "socks":
		node, err = parseClashStandard(fields, ProtocolSOCKS5, name, server, port)
	case "http":
		node, err = parseClashStandard(fields, ProtocolHTTP, name, server, port)
	default:
		label := sanitizeProtoLabel(typ)
		if label != "" {
			return Node{}, newError(CodeUnsupportedProtocol, fmt.Sprintf("不支持的节点协议：%s", label))
		}
		return Node{}, newError(CodeUnsupportedProtocol, "不支持的节点协议")
	}
	if err != nil {
		return Node{}, err
	}
	if skipVerify && node.TLS.Enabled {
		node.TLS.Insecure = true
	}

	if err := ValidateNode(node, opts); err != nil {
		return Node{}, err
	}
	return node, nil
}

func parseClashVLESS(fields map[string]*yaml.Node, name, server string, port uint16) (Node, error) {
	uuid, err := yamlScalarString(fields["uuid"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VLESS uuid 字段格式无效")
	}
	tlsEnabled, err := yamlOptionalBool(fields["tls"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VLESS tls 字段格式无效")
	}
	sni, err := yamlFirstString(fields, "servername", "sni")
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VLESS servername/sni 字段格式无效")
	}
	alpn, err := yamlStringList(fields["alpn"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VLESS alpn 字段格式无效")
	}
	fp, err := yamlScalarString(fields["client-fingerprint"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VLESS client-fingerprint 字段格式无效")
	}
	flow, err := yamlScalarString(fields["flow"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VLESS flow 字段格式无效")
	}
	flow = strings.ToLower(strings.TrimSpace(flow))

	tlsOpts := TLSOptions{
		Enabled:     tlsEnabled,
		ServerName:  strings.TrimSpace(sni),
		ALPN:        alpn,
		Fingerprint: strings.ToLower(strings.TrimSpace(fp)),
	}
	if rNode := fields["reality-opts"]; rNode != nil && !isYAMLNull(rNode) {
		rMap, err := yamlNodeMap(rNode)
		if err != nil {
			return Node{}, newError(CodeInvalidInput, "VLESS reality-opts 字段格式无效")
		}
		pubKey, err := yamlScalarString(rMap["public-key"])
		if err != nil {
			return Node{}, newError(CodeInvalidInput, "VLESS reality-opts.public-key 格式无效")
		}
		shortID, err := yamlScalarString(rMap["short-id"])
		if err != nil {
			return Node{}, newError(CodeInvalidInput, "VLESS reality-opts.short-id 格式无效")
		}
		tlsOpts.RealityKey = strings.TrimSpace(pubKey)
		tlsOpts.ShortID = strings.ToLower(strings.TrimSpace(shortID))
	}

	transport, err := parseClashTransport(fields)
	if err != nil {
		return Node{}, err
	}

	return Node{
		Name:     name,
		Protocol: ProtocolVLESS,
		Server:   server,
		Port:     port,
		Auth: NodeAuth{
			UUID: strings.TrimSpace(uuid),
		},
		TLS:       tlsOpts,
		Transport: transport,
		Flow:      flow,
	}, nil
}

func parseClashVMess(fields map[string]*yaml.Node, name, server string, port uint16) (Node, error) {
	uuid, err := yamlScalarString(fields["uuid"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess uuid 字段格式无效")
	}
	alterID, err := yamlOptionalInt(fields["alterId"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess alterId 字段格式无效")
	}
	cipher, err := yamlScalarString(fields["cipher"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess cipher 字段格式无效")
	}
	cipher = strings.ToLower(strings.TrimSpace(cipher))
	if cipher == "" {
		cipher = "auto"
	}
	tlsEnabled, err := yamlOptionalBool(fields["tls"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess tls 字段格式无效")
	}
	sni, err := yamlFirstString(fields, "servername", "sni")
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess servername/sni 字段格式无效")
	}
	alpn, err := yamlStringList(fields["alpn"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess alpn 字段格式无效")
	}
	fp, err := yamlScalarString(fields["client-fingerprint"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "VMess client-fingerprint 字段格式无效")
	}
	transport, err := parseClashTransport(fields)
	if err != nil {
		return Node{}, err
	}

	sni = strings.TrimSpace(sni)
	if tlsEnabled && sni == "" && transport.Type == "ws" && transport.Host != "" {
		sni = transport.Host
	}

	return Node{
		Name:     name,
		Protocol: ProtocolVMess,
		Server:   server,
		Port:     port,
		Auth: NodeAuth{
			UUID:    strings.TrimSpace(uuid),
			AlterID: alterID,
		},
		TLS: TLSOptions{
			Enabled:     tlsEnabled,
			ServerName:  sni,
			ALPN:        alpn,
			Fingerprint: strings.ToLower(strings.TrimSpace(fp)),
		},
		Transport: transport,
		Cipher:    cipher,
	}, nil
}

func parseClashTrojan(fields map[string]*yaml.Node, name, server string, port uint16) (Node, error) {
	password, err := yamlScalarString(fields["password"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Trojan password 字段格式无效")
	}
	sni, err := yamlFirstString(fields, "sni", "servername")
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Trojan sni/servername 字段格式无效")
	}
	sni = strings.TrimSpace(sni)
	if sni == "" {
		sni = server
	}
	alpn, err := yamlStringList(fields["alpn"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Trojan alpn 字段格式无效")
	}
	fp, err := yamlScalarString(fields["client-fingerprint"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Trojan client-fingerprint 字段格式无效")
	}
	transport, err := parseClashTransport(fields)
	if err != nil {
		return Node{}, err
	}

	return Node{
		Name:     name,
		Protocol: ProtocolTrojan,
		Server:   server,
		Port:     port,
		Auth: NodeAuth{
			Password: password,
		},
		TLS: TLSOptions{
			Enabled:     true,
			ServerName:  sni,
			ALPN:        alpn,
			Fingerprint: strings.ToLower(strings.TrimSpace(fp)),
		},
		Transport: transport,
	}, nil
}

func parseClashSS(fields map[string]*yaml.Node, name, server string, port uint16) (Node, error) {
	if pluginNode := fields["plugin"]; pluginNode != nil && !isYAMLNull(pluginNode) {
		plugin, err := yamlScalarString(pluginNode)
		if err != nil {
			return Node{}, newError(CodePluginForbidden, "不支持依赖外部插件的 Shadowsocks 节点")
		}
		if p := strings.TrimSpace(plugin); p != "" && !strings.EqualFold(p, "none") {
			return Node{}, newError(CodePluginForbidden, "不支持依赖外部插件的 Shadowsocks 节点")
		}
	}
	cipher, err := yamlScalarString(fields["cipher"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Shadowsocks cipher 字段格式无效")
	}
	password, err := yamlScalarString(fields["password"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Shadowsocks password 字段格式无效")
	}
	return Node{
		Name:     name,
		Protocol: ProtocolShadowsocks,
		Server:   server,
		Port:     port,
		Cipher:   strings.ToLower(strings.TrimSpace(cipher)),
		Auth: NodeAuth{
			Password: password,
		},
	}, nil
}

func parseClashHysteria2(fields map[string]*yaml.Node, name, server string, port uint16) (Node, error) {
	password, err := yamlScalarString(fields["password"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Hysteria2 password 字段格式无效")
	}
	var obfsType, obfsPassword string
	if obfsNode := fields["obfs"]; obfsNode != nil && !isYAMLNull(obfsNode) {
		obfs, err := yamlScalarString(obfsNode)
		if err != nil {
			return Node{}, newError(CodeUnsupportedParam, "Hysteria2 混淆参数格式无效")
		}
		if o := strings.ToLower(strings.TrimSpace(obfs)); o != "" && o != "none" {
			if o != "salamander" {
				return Node{}, newError(CodeUnsupportedParam, "不支持的 Hysteria2 混淆类型")
			}
			pwd, err := yamlScalarString(fields["obfs-password"])
			if err != nil || pwd == "" || len(pwd) > MaxCredentialBytes || hasUnsafeRunes(pwd) {
				return Node{}, newError(CodeMissingParam, "Hysteria2 混淆密码缺失或无效")
			}
			obfsType = "salamander"
			obfsPassword = pwd
		}
	}
	var serverPorts []string
	if portsNode := fields["ports"]; portsNode != nil && !isYAMLNull(portsNode) {
		portsVal, err := yamlScalarString(portsNode)
		if err != nil {
			return Node{}, newError(CodeInvalidPort, "Hysteria2 端口跳跃字段格式无效")
		}
		if strings.TrimSpace(portsVal) != "" {
			serverPorts, err = parseHysteria2Ports(portsVal)
			if err != nil {
				return Node{}, err
			}
		}
	}
	var hopInterval string
	if hiNode := fields["hop-interval"]; hiNode != nil && !isYAMLNull(hiNode) {
		hiVal, err := yamlScalarString(hiNode)
		if err == nil {
			hiVal = strings.TrimSpace(hiVal)
			if secs, convErr := strconv.Atoi(hiVal); convErr == nil && secs > 0 && secs <= 3600 {
				hopInterval = fmt.Sprintf("%ds", secs)
			}
		}
	}
	sni, err := yamlFirstString(fields, "sni", "servername")
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Hysteria2 sni/servername 字段格式无效")
	}
	sni = strings.TrimSpace(sni)
	if sni == "" {
		sni = server
	}
	alpn, err := yamlStringList(fields["alpn"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "Hysteria2 alpn 字段格式无效")
	}

	return Node{
		Name:         name,
		Protocol:     ProtocolHysteria2,
		Server:       server,
		Port:         port,
		ServerPorts:  serverPorts,
		HopInterval:  hopInterval,
		ObfsType:     obfsType,
		ObfsPassword: obfsPassword,
		Auth: NodeAuth{
			Password: password,
		},
		TLS: TLSOptions{
			Enabled:    true,
			ServerName: sni,
			ALPN:       alpn,
		},
	}, nil
}

func parseClashAnyTLS(fields map[string]*yaml.Node, name, server string, port uint16) (Node, error) {
	password, err := yamlScalarString(fields["password"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "AnyTLS password 字段格式无效")
	}
	sni, err := yamlFirstString(fields, "sni", "servername")
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "AnyTLS sni/servername 字段格式无效")
	}
	sni = strings.TrimSpace(sni)
	if sni == "" {
		sni = server
	}
	alpn, err := yamlStringList(fields["alpn"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "AnyTLS alpn 字段格式无效")
	}
	fp, err := yamlScalarString(fields["client-fingerprint"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "AnyTLS client-fingerprint 字段格式无效")
	}

	return Node{
		Name:     name,
		Protocol: ProtocolAnyTLS,
		Server:   server,
		Port:     port,
		Auth: NodeAuth{
			Password: password,
		},
		TLS: TLSOptions{
			Enabled:     true,
			ServerName:  sni,
			ALPN:        alpn,
			Fingerprint: strings.ToLower(strings.TrimSpace(fp)),
		},
	}, nil
}

func parseClashStandard(fields map[string]*yaml.Node, baseProto Protocol, name, server string, port uint16) (Node, error) {
	username, err := yamlScalarString(fields["username"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "代理 username 字段格式无效")
	}
	password, err := yamlScalarString(fields["password"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "代理 password 字段格式无效")
	}
	tlsEnabled, err := yamlOptionalBool(fields["tls"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "代理 tls 字段格式无效")
	}
	sni, err := yamlFirstString(fields, "sni", "servername")
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "代理 sni/servername 字段格式无效")
	}
	alpn, err := yamlStringList(fields["alpn"])
	if err != nil {
		return Node{}, newError(CodeInvalidInput, "代理 alpn 字段格式无效")
	}

	proto := baseProto
	var tlsOpts TLSOptions
	if tlsEnabled {
		if proto == ProtocolHTTP {
			proto = ProtocolHTTPS
		}
		sn := strings.TrimSpace(sni)
		if sn == "" {
			sn = server
		}
		tlsOpts = TLSOptions{
			Enabled:    true,
			ServerName: sn,
			ALPN:       alpn,
		}
	}

	return Node{
		Name:     name,
		Protocol: proto,
		Server:   server,
		Port:     port,
		Auth: NodeAuth{
			Username: username,
			Password: password,
		},
		TLS: tlsOpts,
	}, nil
}

func parseClashTransport(fields map[string]*yaml.Node) (Transport, error) {
	rawNet, err := yamlScalarString(fields["network"])
	if err != nil {
		return Transport{}, newError(CodeInvalidInput, "network 字段格式无效")
	}
	netType := strings.ToLower(strings.TrimSpace(rawNet))
	if netType == "" || netType == "raw" {
		netType = "tcp"
	}
	if !allowedTransports[netType] {
		return Transport{}, newError(CodeUnsupportedParam, "不支持的传输协议类型")
	}

	tr := Transport{Type: netType}
	switch netType {
	case "ws":
		tr.Path = "/"
		if wsNode := fields["ws-opts"]; wsNode != nil && !isYAMLNull(wsNode) {
			wsMap, err := yamlNodeMap(wsNode)
			if err != nil {
				return Transport{}, newError(CodeInvalidInput, "ws-opts 字段格式无效")
			}
			path, err := yamlScalarString(wsMap["path"])
			if err != nil {
				return Transport{}, newError(CodeInvalidInput, "ws-opts.path 字段格式无效")
			}
			if p := strings.TrimSpace(path); p != "" {
				tr.Path = p
			}
			if hdrNode := wsMap["headers"]; hdrNode != nil && !isYAMLNull(hdrNode) {
				hdrMap, err := yamlNodeMap(hdrNode)
				if err != nil {
					return Transport{}, newError(CodeInvalidInput, "ws-opts.headers 字段格式无效")
				}
				for k, v := range hdrMap {
					if strings.EqualFold(k, "host") {
						h, err := yamlScalarString(v)
						if err != nil {
							return Transport{}, newError(CodeInvalidInput, "ws-opts.headers.Host 字段格式无效")
						}
						tr.Host = strings.TrimSpace(h)
						break
					}
				}
			}
		}
	case "grpc":
		if grpcNode := fields["grpc-opts"]; grpcNode != nil && !isYAMLNull(grpcNode) {
			grpcMap, err := yamlNodeMap(grpcNode)
			if err != nil {
				return Transport{}, newError(CodeInvalidInput, "grpc-opts 字段格式无效")
			}
			svc, err := yamlScalarString(grpcMap["grpc-service-name"])
			if err != nil {
				return Transport{}, newError(CodeInvalidInput, "grpc-opts.grpc-service-name 字段格式无效")
			}
			tr.ServiceName = strings.TrimSpace(svc)
		}
	}
	return tr, nil
}

func isYAMLNull(n *yaml.Node) bool {
	return n == nil || (n.Kind == yaml.ScalarNode && n.Tag == "!!null")
}

func yamlNodeMap(n *yaml.Node) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, newError(CodeInvalidInput, "节点配置必须是映射对象")
	}
	out := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		kNode, vNode := n.Content[i], n.Content[i+1]
		if kNode.Kind != yaml.ScalarNode {
			return nil, newError(CodeInvalidInput, "YAML 映射键必须是标量")
		}
		if _, dup := out[kNode.Value]; dup {
			return nil, newError(CodeConflictingParam, "节点配置包含重复字段")
		}
		out[kNode.Value] = vNode
	}
	return out, nil
}

func yamlScalarString(n *yaml.Node) (string, error) {
	if isYAMLNull(n) {
		return "", nil
	}
	if n.Kind != yaml.ScalarNode {
		return "", newError(CodeInvalidInput, "字段值必须是标量")
	}
	return n.Value, nil
}

func yamlFirstString(fields map[string]*yaml.Node, keys ...string) (string, error) {
	for _, k := range keys {
		n := fields[k]
		if isYAMLNull(n) {
			continue
		}
		s, err := yamlScalarString(n)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(s) != "" {
			return s, nil
		}
	}
	return "", nil
}

func yamlOptionalBool(n *yaml.Node) (bool, error) {
	if isYAMLNull(n) {
		return false, nil
	}
	if n.Kind != yaml.ScalarNode {
		return false, newError(CodeInvalidInput, "布尔字段格式无效")
	}
	switch strings.ToLower(strings.TrimSpace(n.Value)) {
	case "", "false", "0", "no":
		return false, nil
	case "true", "1", "yes":
		return true, nil
	default:
		return false, newError(CodeInvalidInput, "布尔字段格式无效")
	}
}

func yamlOptionalInt(n *yaml.Node) (int, error) {
	if isYAMLNull(n) {
		return 0, nil
	}
	if n.Kind != yaml.ScalarNode {
		return 0, newError(CodeInvalidInput, "整数字段格式无效")
	}
	s := strings.TrimSpace(n.Value)
	if s == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, newError(CodeInvalidInput, "整数字段格式无效")
	}
	return v, nil
}

func yamlPort(n *yaml.Node) (uint16, error) {
	if isYAMLNull(n) {
		return 0, newError(CodeInvalidPort, "节点缺少端口号")
	}
	if n.Kind != yaml.ScalarNode {
		return 0, newError(CodeInvalidPort, "端口号格式无效")
	}
	return parsePortString(n.Value)
}

func yamlStringList(n *yaml.Node) ([]string, error) {
	if isYAMLNull(n) {
		return nil, nil
	}
	switch n.Kind {
	case yaml.SequenceNode:
		var out []string
		for _, item := range n.Content {
			s, err := yamlScalarString(item)
			if err != nil {
				return nil, err
			}
			s = strings.TrimSpace(s)
			if s != "" {
				out = append(out, s)
			}
		}
		return out, nil
	case yaml.ScalarNode:
		return splitALPN(n.Value), nil
	default:
		return nil, newError(CodeInvalidInput, "列表字段格式无效")
	}
}

// sanitizeProtoLabel 仅保留安全短 ASCII 协议名用于脱敏错误提示。
func sanitizeProtoLabel(s string) string {
	if len(s) == 0 || len(s) > 24 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return ""
		}
	}
	return s
}
