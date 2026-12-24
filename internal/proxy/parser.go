package proxy

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// ParseNode 解析单条受支持的节点分享链接（默认允许私网主机供解析阶段使用，调用方应按场景校验公网地址）。
func ParseNode(raw string) (Node, error) {
	return parseNodeWithOptions(raw, NodeValidationOptions{})
}

// ParseNodeStrict 解析单条节点分享链接并严格要求公网服务器地址。
func ParseNodeStrict(raw string, blockedPorts ...uint16) (Node, error) {
	return parseNodeWithOptions(raw, NodeValidationOptions{
		RequirePublicHost: true,
		BlockedPorts:      blockedPorts,
	})
}

func parseNodeWithOptions(raw string, opts NodeValidationOptions) (Node, error) {
	raw = strings.TrimPrefix(raw, string(utf8BOM))
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Node{}, newError(CodeInvalidURI, "节点链接为空")
	}
	if len(raw) > MaxNodeURIBytes {
		return Node{}, newError(CodeInputTooLarge, "单条节点链接超出长度限制")
	}
	if hasUnsafeRunes(raw) {
		return Node{}, newError(CodeInvalidURI, "节点链接包含非法控制字符")
	}
	idx := strings.Index(raw, "://")
	if idx <= 0 {
		return Node{}, newError(CodeInvalidURI, "节点链接缺少协议前缀")
	}
	scheme := strings.ToLower(raw[:idx])

	var (
		node Node
		err  error
	)
	switch scheme {
	case "vless":
		node, err = parseVLESS(raw)
	case "vmess":
		node, err = parseVMess(raw)
	case "trojan":
		node, err = parseTrojan(raw)
	case "ss":
		node, err = parseShadowsocks(raw)
	case "hysteria2", "hy2":
		node, err = parseHysteria2(raw)
	case "anytls":
		node, err = parseAnyTLS(raw)
	case "socks5", "socks", "http", "https":
		node, err = parseStandard(raw)
	default:
		return Node{}, newError(CodeUnsupportedProtocol, "不支持的节点协议")
	}
	if err != nil {
		return Node{}, err
	}

	if err := ValidateNode(node, opts); err != nil {
		return Node{}, err
	}
	id, err := GenerateID("node")
	if err != nil {
		return Node{}, err
	}
	now := time.Now().Unix()
	node.ID = id
	node.CreatedAt = now
	node.UpdatedAt = now
	if node.Name == "" {
		node.Name = fmt.Sprintf("%s-%s:%d", node.Protocol, node.Server, node.Port)
	}
	node.Name = sanitizeName(node.Name, MaxNodeNameRunes, fmt.Sprintf("%s:%d", node.Server, node.Port))
	return node, nil
}

// ParseImport 解析导入内容（单条链接、多行列表或 Base64 编码节点列表）。
func ParseImport(data []byte, format ImportFormat) (ImportResult, error) {
	return parseImportWithOptions(data, format, MaxImportBytes, MaxTotalNodes, NodeValidationOptions{})
}

func parseImportWithOptions(data []byte, format ImportFormat, maxBytes, maxNodes int, opts NodeValidationOptions) (ImportResult, error) {
	data = bytes.TrimPrefix(data, utf8BOM)
	if len(data) > maxBytes {
		return ImportResult{}, newError(CodeInputTooLarge, "导入内容超出大小限制")
	}
	if !utf8.Valid(data) {
		return ImportResult{}, newError(CodeInvalidInput, "导入内容不是有效的 UTF-8 文本")
	}
	content := strings.TrimSpace(string(data))
	if content == "" {
		return ImportResult{}, newError(CodeInvalidInput, "导入内容为空")
	}

	if format == "" {
		format = ImportFormatAuto
	}

	var decoded string
	switch format {
	case ImportFormatClashYAML:
		res, err := parseClashYAMLWithOptions(data, maxBytes, maxNodes, opts)
		if errors.Is(err, errNoClashProxies) {
			return ImportResult{}, newError(CodeInvalidInput, "Mihomo / Clash YAML 缺少 proxies 节点列表")
		}
		return res, err
	case ImportFormatBase64:
		b, err := decodeBase64Flexible(content)
		if err != nil {
			return ImportResult{}, newError(CodeSubDecodeFailed, "Base64 解码失败")
		}
		if len(b) > MaxSubscriptionDecodedBytes {
			return ImportResult{}, newError(CodeSubTooLarge, "解码后的内容超出大小限制")
		}
		if !utf8.Valid(b) {
			return ImportResult{}, newError(CodeSubDecodeFailed, "解码后的内容不是有效的 UTF-8 文本")
		}
		decoded = string(bytes.TrimPrefix(b, utf8BOM))
	case ImportFormatURI, ImportFormatLines:
		decoded = content
	case ImportFormatAuto:
		if looksLikeClashYAML(content) {
			res, err := parseClashYAMLWithOptions(data, maxBytes, maxNodes, opts)
			if !errors.Is(err, errNoClashProxies) {
				return res, err
			}
		}
		if hasSupportedScheme(content) || strings.Contains(content, "://") {
			decoded = content
		} else if b, err := decodeBase64Flexible(content); err == nil && len(b) <= MaxSubscriptionDecodedBytes && utf8.Valid(b) {
			s := string(bytes.TrimPrefix(b, utf8BOM))
			if looksLikeClashYAML(s) {
				res, yErr := parseClashYAMLWithOptions(b, MaxSubscriptionDecodedBytes, maxNodes, opts)
				if !errors.Is(yErr, errNoClashProxies) {
					return res, yErr
				}
			}
			if strings.Contains(s, "://") {
				decoded = s
			} else {
				decoded = content
			}
		} else {
			decoded = content
		}
	default:
		return ImportResult{}, newError(CodeInvalidInput, "不支持的导入格式")
	}

	if len(decoded) > MaxSubscriptionDecodedBytes {
		return ImportResult{}, newError(CodeSubTooLarge, "内容超出大小限制")
	}

	normalized := strings.ReplaceAll(decoded, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")

	res := ImportResult{
		Nodes:    []Node{},
		Rejected: []ImportIssue{},
		Warnings: []ImportIssue{},
	}
	seen := make(map[string]bool)

	for i, rawLine := range lines {
		lineNo := i + 1
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		node, err := parseNodeWithOptions(line, opts)
		if err != nil {
			code := ErrorCode(err)
			if code == "" {
				code = CodeInvalidURI
			}
			msg := err.Error()
			if pe, ok := err.(*Error); ok {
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
		seen[fp] = true
		res.Nodes = append(res.Nodes, node)
	}

	return res, nil
}

// nodeFingerprint 生成去重键（仅在内存中使用，绝不对外暴露）。
func nodeFingerprint(n Node) string {
	return strings.Join([]string{
		string(n.Protocol),
		strings.ToLower(n.Server),
		strconv.Itoa(int(n.Port)),
		n.Auth.UUID,
		n.Auth.Username,
		n.Auth.Password,
		strings.ToLower(n.Transport.Type),
		n.Transport.Path,
		strings.ToLower(n.Transport.Host),
		n.Transport.ServiceName,
		strconv.FormatBool(n.TLS.Enabled),
		strings.ToLower(n.TLS.ServerName),
		n.TLS.RealityKey,
		n.Cipher,
		n.Flow,
	}, "\x00")
}

func hasSupportedScheme(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	for _, prefix := range []string{
		"vless://", "vmess://", "trojan://", "ss://",
		"hysteria2://", "hy2://",
		"socks5://", "socks://", "http://", "https://",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// decodeBase64Flexible 支持标准/URL-safe Base64、有/无填充符以及内部换行空白。
func decodeBase64Flexible(s string) ([]byte, error) {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	compact := b.String()
	if compact == "" {
		return nil, newError(CodeSubDecodeFailed, "Base64 内容为空")
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		if out, err := enc.DecodeString(compact); err == nil {
			return out, nil
		}
	}
	return nil, newError(CodeSubDecodeFailed, "Base64 解码失败")
}

// parseStrictQuery 解析 query 参数，拒绝重复且值冲突的参数。
func parseStrictQuery(rawQuery string) (map[string]string, error) {
	out := make(map[string]string)
	if rawQuery == "" {
		return out, nil
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, newError(CodeInvalidURI, "查询参数格式无效")
	}
	for k, list := range values {
		lk := strings.ToLower(k)
		if len(list) == 0 {
			continue
		}
		first := strings.TrimSpace(list[0])
		for _, v := range list[1:] {
			if strings.TrimSpace(v) != first {
				return nil, newError(CodeConflictingParam, "存在重复且冲突的查询参数")
			}
		}
		if prev, exists := out[lk]; exists && prev != first {
			return nil, newError(CodeConflictingParam, "存在大小写不同但冲突的查询参数")
		}
		out[lk] = first
	}
	return out, nil
}

func parsePortString(s string) (uint16, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 16)
	if err != nil || v == 0 {
		return 0, newError(CodeInvalidPort, "端口号无效")
	}
	return uint16(v), nil
}

func splitALPN(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func decodeFragmentName(fragment string) string {
	if fragment == "" {
		return ""
	}
	if decoded, err := url.QueryUnescape(fragment); err == nil {
		return decoded
	}
	return fragment
}

// RedactURI 对任意节点分享链接或订阅 URL 进行整体脱敏，仅保留协议前缀。
func RedactURI(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.Index(raw, "://"); idx > 0 && idx <= 16 {
		return strings.ToLower(raw[:idx]) + "://[REDACTED]"
	}
	return "[REDACTED]"
}
