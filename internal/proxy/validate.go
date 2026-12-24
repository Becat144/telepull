package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 输入与容量限制（对应设计文档 9.4 与 18.1）。
const (
	MaxImportBytes              = 8 << 20 // 8 MiB
	MaxNodeURIBytes             = 16 << 10 // 16 KiB
	MaxVMessJSONBytes           = 16 << 10 // 16 KiB
	MaxSubscriptionDecodedBytes = 8 << 20  // 8 MiB
	MaxSubscriptionNodes        = 500
	MaxTotalNodes               = 1000
	MaxNodeNameRunes            = 128
	MaxSubscriptions            = 20
	MaxSubNameRunes             = 64
	MaxCredentialBytes          = 255
	MaxHostnameBytes            = 253
)

var (
	uuidPattern    = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	hexPattern     = regexp.MustCompile(`(?i)^[0-9a-f]+$`)
	allowedCiphers = map[string]bool{
		"aes-128-gcm":                   true,
		"aes-256-gcm":                   true,
		"chacha20-ietf-poly1305":        true,
		"2022-blake3-aes-128-gcm":       true,
		"2022-blake3-aes-256-gcm":       true,
		"2022-blake3-chacha20-poly1305": true,
	}
	allowedVMessCiphers = map[string]bool{
		"":                  true,
		"auto":              true,
		"aes-128-gcm":       true,
		"chacha20-poly1305": true,
		"none":              true,
		"zero":              true,
	}
	allowedVLESSFlows = map[string]bool{
		"":                 true,
		"xtls-rprx-vision": true,
	}
	allowedTransports = map[string]bool{
		"":     true,
		"tcp":  true,
		"ws":   true,
		"grpc": true,
	}
	allowedFingerprints = map[string]bool{
		"":           true,
		"chrome":     true,
		"firefox":    true,
		"safari":     true,
		"ios":        true,
		"android":    true,
		"edge":       true,
		"360":        true,
		"qq":         true,
		"random":     true,
		"randomized": true,
	}
)

// IANA IPv4/IPv6 特殊用途地址段，用于严格 SSRF 与内网访问防护。
var blockedPrefixes = mustParsePrefixes(
	// IPv4
	"0.0.0.0/8",          // "This host on this network" (RFC 1122)
	"10.0.0.0/8",         // Private-Use (RFC 1918)
	"100.64.0.0/10",      // Shared Address Space / CGNAT (RFC 6598)
	"127.0.0.0/8",        // Loopback (RFC 1122)
	"169.254.0.0/16",     // Link Local & Cloud Metadata (RFC 3927)
	"172.16.0.0/12",      // Private-Use (RFC 1918)
	"192.0.0.0/24",       // IETF Protocol Assignments (RFC 6890)
	"192.0.2.0/24",       // Documentation TEST-NET-1 (RFC 5737)
	"192.88.99.0/24",     // 6to4 Relay Anycast (deprecated, RFC 7526)
	"192.168.0.0/16",     // Private-Use (RFC 1918)
	"198.18.0.0/15",      // Benchmarking (RFC 2544)
	"198.51.100.0/24",    // Documentation TEST-NET-2 (RFC 5737)
	"203.0.113.0/24",     // Documentation TEST-NET-3 (RFC 5737)
	"224.0.0.0/4",        // Multicast (RFC 5771)
	"240.0.0.0/4",        // Reserved for Future Use (RFC 1112)
	"255.255.255.255/32", // Limited Broadcast (RFC 919)

	// IPv6
	"::/128",        // Unspecified
	"::1/128",       // Loopback
	"::ffff:0:0/96", // IPv4-mapped IPv6
	"64:ff9b::/96",  // IPv4-IPv6 Translation (RFC 6052)
	"64:ff9b:1::/48",
	"100::/64",      // Discard-Only (RFC 6666)
	"2001::/23",     // IETF Protocol Assignments (includes Teredo 2001::/32)
	"2001:db8::/32", // Documentation (RFC 3849)
	"2002::/16",     // 6to4 (RFC 3056)
	"fc00::/7",      // Unique-Local (RFC 4193)
	"fe80::/10",     // Link-Local Unicast (RFC 4291)
	"ff00::/8",      // Multicast (RFC 4291)
)

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, s := range cidrs {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// GenerateID 生成随机稳定 ID（不使用节点名称或敏感凭据哈希）。
func GenerateID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}

// isZeroWidthOrControl 检查零宽字符和控制字符。
func hasUnsafeRunes(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || isZeroWidth(r) {
			return true
		}
	}
	return false
}

func isZeroWidth(r rune) bool {
	switch r {
	case '\u200B', '\u200C', '\u200D', '\u200E', '\u200F', '\u2060', '\uFEFF':
		return true
	default:
		return false
	}
}

func sanitizeName(s string, maxRunes int, fallback string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) || isZeroWidth(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return fallback
	}
	if utf8.RuneCountInString(cleaned) > maxRunes {
		runes := []rune(cleaned)
		return strings.TrimSpace(string(runes[:maxRunes]))
	}
	return cleaned
}

// IsPublicAddr 判断单个 netip.Addr 是否为安全的公网单播地址。
// 拒绝 loopback、私网、link-local、CGNAT、未指定、多播、广播、IPv4 映射 IPv6 及 IANA 特殊用途网段。
func IsPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	if addr.Is4In6() {
		return false
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range blockedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return addr.IsGlobalUnicast()
}

// ValidateHostSyntax 仅校验主机名或 IP 字面量语法（不发起 DNS 查询）。
func ValidateHostSyntax(host string) error {
	host = strings.TrimSpace(host)
	if host == "" || len(host) > MaxHostnameBytes {
		return newError(CodeInvalidHost, "服务器地址为空或超出长度限制")
	}
	if strings.ContainsAny(host, " \t\r\n/\\?#@") || hasUnsafeRunes(host) {
		return newError(CodeInvalidHost, "服务器地址包含非法字符")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !addr.IsValid() || addr.Zone() != "" {
			return newError(CodeInvalidHost, "IP 地址格式无效")
		}
		return nil
	}
	lower := strings.ToLower(host)
	if strings.HasSuffix(lower, ".") {
		lower = strings.TrimSuffix(lower, ".")
	}
	if lower == "" || strings.Contains(lower, "..") {
		return newError(CodeInvalidHost, "域名格式无效")
	}
	for _, label := range strings.Split(lower, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return newError(CodeInvalidHost, "域名格式无效")
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
				return newError(CodeInvalidHost, "域名包含非法字符")
			}
		}
	}
	return nil
}

// ValidatePublicHostSyntax 校验主机名语法并拒绝字面量内网/特殊 IP 与本地域名。
func ValidatePublicHostSyntax(host string) error {
	if err := ValidateHostSyntax(host); err != nil {
		return err
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if !IsPublicAddr(addr) {
			return newError(CodeBlockedAddress, "目标地址属于内网或受保护网段，已拒绝")
		}
		return nil
	}
	lower := strings.TrimSuffix(strings.ToLower(host), ".")
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") ||
		strings.HasSuffix(lower, ".home.arpa") {
		return newError(CodeBlockedAddress, "禁止访问本机或内网域名")
	}
	return nil
}

// Resolver 定义 DNS 解析接口，便于单元测试注入假解析器。
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// ResolvePublicIPs 解析目标主机所有 A/AAAA 记录并逐一校验为公网地址。
// 任意一个候选 IP 为非公网地址时立即拒绝，避免 DNS 重绑定与双栈绕过。
func ResolvePublicIPs(ctx context.Context, resolver Resolver, host string) ([]netip.Addr, error) {
	if err := ValidatePublicHostSyntax(host); err != nil {
		return nil, err
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	addrs, err := resolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return nil, wrapError(CodeInvalidHost, "目标域名解析失败", err)
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, addr := range addrs {
		if !IsPublicAddr(addr) {
			return nil, newError(CodeBlockedAddress, "目标域名解析到内网或受保护地址，已拒绝")
		}
		out = append(out, addr)
	}
	return out, nil
}

// ValidateExternalProxyURL 校验外部代理 URL（兼容本机和局域网代理）。
func ValidateExternalProxyURL(raw string) error {
	if raw == "" {
		return nil
	}
	if len(raw) > MaxNodeURIBytes || hasUnsafeRunes(raw) {
		return newError(CodeInvalidURI, "外部代理地址长度超限或包含非法字符")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") ||
		(u.Scheme != "socks5" && u.Scheme != "http" && u.Scheme != "https") {
		return newError(CodeInvalidURI, "外部代理地址无效，请指定协议、主机和端口")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return newError(CodeInvalidPort, "外部代理端口无效")
	}
	if u.User != nil {
		name := u.User.Username()
		pwd, _ := u.User.Password()
		if name == "" || hasUnsafeRunes(name) || hasUnsafeRunes(pwd) ||
			len(name) > MaxCredentialBytes || len(pwd) > MaxCredentialBytes {
			return newError(CodeInvalidURI, "外部代理凭据格式无效")
		}
	}
	return nil
}

// NodeValidationOptions 控制节点校验策略。
type NodeValidationOptions struct {
	RequirePublicHost bool
	BlockedPorts      []uint16
}

// ValidateNode 校验节点结构、协议字段、认证、TLS/Reality 与传输参数。
func ValidateNode(n Node, opts NodeValidationOptions) error {
	if !n.Protocol.Valid() {
		return newError(CodeUnsupportedProtocol, "不支持的代理协议")
	}
	if n.Port == 0 {
		return newError(CodeInvalidPort, "节点端口无效")
	}
	for _, bp := range opts.BlockedPorts {
		if bp != 0 && n.Port == bp {
			return newError(CodeBlockedAddress, "节点端口与受保护端口冲突")
		}
	}
	if opts.RequirePublicHost {
		if err := ValidatePublicHostSyntax(n.Server); err != nil {
			return err
		}
	} else {
		if err := ValidateHostSyntax(n.Server); err != nil {
			return err
		}
	}
	if utf8.RuneCountInString(n.Name) > MaxNodeNameRunes || hasUnsafeRunes(n.Name) {
		return newError(CodeInvalidInput, "节点名称长度超限或包含非法字符")
	}
	if err := validateTransport(n.Transport); err != nil {
		return err
	}
	if err := validateTLS(n.TLS); err != nil {
		return err
	}
	switch n.Protocol {
	case ProtocolVLESS:
		if !uuidPattern.MatchString(n.Auth.UUID) {
			return newError(CodeInvalidInput, "VLESS UUID 格式无效")
		}
		if !allowedVLESSFlows[n.Flow] {
			return newError(CodeUnsupportedParam, "不支持的 VLESS flow 参数")
		}
		if n.Flow == "xtls-rprx-vision" {
			t := normalizedTransport(n.Transport.Type)
			if t != "tcp" || !n.TLS.Enabled {
				return newError(CodeConflictingParam, "xtls-rprx-vision 仅支持 TCP + TLS/Reality")
			}
		}
		if n.TLS.RealityKey != "" {
			if !n.TLS.Enabled {
				return newError(CodeConflictingParam, "Reality 必须启用 TLS")
			}
			if n.TLS.ServerName == "" {
				return newError(CodeMissingParam, "Reality 缺少 server_name (sni) 参数")
			}
		}
	case ProtocolVMess:
		if !uuidPattern.MatchString(n.Auth.UUID) {
			return newError(CodeInvalidInput, "VMess UUID 格式无效")
		}
		if n.Auth.AlterID < 0 || n.Auth.AlterID > 64 {
			return newError(CodeInvalidInput, "VMess alterId 超出范围")
		}
		if !allowedVMessCiphers[strings.ToLower(n.Cipher)] {
			return newError(CodeUnsupportedParam, "不支持的 VMess 加密方式")
		}
	case ProtocolTrojan:
		if n.Auth.Password == "" || len(n.Auth.Password) > MaxCredentialBytes || hasUnsafeRunes(n.Auth.Password) {
			return newError(CodeMissingParam, "Trojan 密码缺失或包含非法字符")
		}
		if !n.TLS.Enabled {
			return newError(CodeConflictingParam, "Trojan 必须启用 TLS")
		}
	case ProtocolShadowsocks:
		if !allowedCiphers[strings.ToLower(n.Cipher)] {
			return newError(CodeUnsupportedParam, "不支持的 Shadowsocks 加密方法")
		}
		if n.Auth.Password == "" || len(n.Auth.Password) > MaxCredentialBytes || hasUnsafeRunes(n.Auth.Password) {
			return newError(CodeMissingParam, "Shadowsocks 密码缺失或包含非法字符")
		}
	case ProtocolHysteria2:
		if n.Auth.Password == "" || len(n.Auth.Password) > MaxCredentialBytes || hasUnsafeRunes(n.Auth.Password) {
			return newError(CodeMissingParam, "Hysteria2 认证密码缺失或包含非法字符")
		}
		if !n.TLS.Enabled {
			return newError(CodeConflictingParam, "Hysteria2 必须启用 TLS")
		}
	case ProtocolAnyTLS:
		if n.Auth.Password == "" || len(n.Auth.Password) > MaxCredentialBytes || hasUnsafeRunes(n.Auth.Password) {
			return newError(CodeMissingParam, "AnyTLS 认证密码缺失或包含非法字符")
		}
		if !n.TLS.Enabled {
			return newError(CodeConflictingParam, "AnyTLS 必须启用 TLS")
		}
	case ProtocolSOCKS5, ProtocolHTTP, ProtocolHTTPS:
		if n.Auth.Username != "" || n.Auth.Password != "" {
			if n.Auth.Username == "" || len(n.Auth.Username) > MaxCredentialBytes || len(n.Auth.Password) > MaxCredentialBytes ||
				hasUnsafeRunes(n.Auth.Username) || hasUnsafeRunes(n.Auth.Password) {
				return newError(CodeInvalidInput, "代理认证凭据格式无效")
			}
		}
		if n.Protocol == ProtocolHTTPS && !n.TLS.Enabled {
			return newError(CodeConflictingParam, "HTTPS 代理必须启用 TLS")
		}
	}
	return nil
}

func normalizedTransport(t string) string {
	if t == "" {
		return "tcp"
	}
	return strings.ToLower(t)
}

func validateTransport(t Transport) error {
	typ := strings.ToLower(t.Type)
	if !allowedTransports[typ] {
		return newError(CodeUnsupportedParam, "不支持的传输协议类型")
	}
	if hasUnsafeRunes(t.Path) || hasUnsafeRunes(t.Host) || hasUnsafeRunes(t.ServiceName) {
		return newError(CodeInvalidInput, "传输参数包含非法字符")
	}
	if len(t.Path) > 512 || len(t.Host) > MaxHostnameBytes || len(t.ServiceName) > 256 {
		return newError(CodeInvalidInput, "传输参数超出长度限制")
	}
	if t.Path != "" && !strings.HasPrefix(t.Path, "/") {
		return newError(CodeInvalidInput, "传输路径必须以 / 开头")
	}
	return nil
}

func validateTLS(t TLSOptions) error {
	if hasUnsafeRunes(t.ServerName) || hasUnsafeRunes(t.Fingerprint) ||
		hasUnsafeRunes(t.RealityKey) || hasUnsafeRunes(t.ShortID) {
		return newError(CodeInvalidInput, "TLS 参数包含非法字符")
	}
	if len(t.ServerName) > MaxHostnameBytes {
		return newError(CodeInvalidInput, "TLS SNI 超出长度限制")
	}
	if t.ServerName != "" {
		if err := ValidateHostSyntax(t.ServerName); err != nil {
			return newError(CodeInvalidInput, "TLS SNI 格式无效")
		}
	}
	if !allowedFingerprints[strings.ToLower(t.Fingerprint)] {
		return newError(CodeUnsupportedParam, "不支持的 TLS 指纹参数")
	}
	if t.ShortID != "" {
		if len(t.ShortID) > 16 || len(t.ShortID)%2 != 0 || !hexPattern.MatchString(t.ShortID) {
			return newError(CodeInvalidInput, "Reality short_id 格式无效")
		}
	}
	if t.RealityKey != "" && (len(t.RealityKey) < 32 || len(t.RealityKey) > 64) {
		return newError(CodeInvalidInput, "Reality public key 长度无效")
	}
	if len(t.ALPN) > 8 {
		return newError(CodeInvalidInput, "ALPN 参数数量超限")
	}
	for _, a := range t.ALPN {
		if a == "" || len(a) > 32 || hasUnsafeRunes(a) {
			return newError(CodeInvalidInput, "ALPN 参数无效")
		}
	}
	return nil
}

// ValidateSubscriptionURL 校验订阅拉取 URL（支持 HTTP / HTTPS、禁止凭据/控制字符与内网地址）。
func ValidateSubscriptionURL(raw string, allowedPorts []uint16) (*url.URL, error) {
	if raw == "" || len(raw) > MaxNodeURIBytes || hasUnsafeRunes(raw) {
		return nil, newError(CodeSubURLInvalid, "订阅地址为空、超长或包含非法字符")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, newError(CodeSubURLInvalid, "订阅地址格式无效")
	}
	isHTTPS := strings.EqualFold(u.Scheme, "https")
	isHTTP := strings.EqualFold(u.Scheme, "http")
	if !isHTTPS && !isHTTP {
		return nil, newError(CodeSubURLInvalid, "订阅地址仅支持 HTTP / HTTPS 协议")
	}
	if u.User != nil {
		return nil, newError(CodeSubURLInvalid, "订阅地址禁止包含用户名或密码")
	}
	if u.Fragment != "" {
		return nil, newError(CodeSubURLInvalid, "订阅地址禁止包含 fragment")
	}
	host := u.Hostname()
	if err := ValidatePublicHostSyntax(host); err != nil {
		return nil, err
	}
	port := uint16(443)
	if isHTTP {
		port = 80
	}
	if p := u.Port(); p != "" {
		v, err := strconv.ParseUint(p, 10, 16)
		if err != nil || v == 0 {
			return nil, newError(CodeInvalidPort, "订阅地址端口无效")
		}
		port = uint16(v)
	}
	if len(allowedPorts) > 0 {
		ok := false
		for _, ap := range allowedPorts {
			if ap == port {
				ok = true
				break
			}
		}
		if !ok {
			return nil, newError(CodeBlockedAddress, "订阅地址端口不在允许列表中")
		}
	}
	return u, nil
}

// ValidateProfile 校验 Profile 配置合法性。
func ValidateProfile(p Profile, catalog Catalog) error {
	if !p.Mode.Valid() {
		return newError(CodeInvalidMode, "不支持的代理模式")
	}
	if p.ListenPort != 0 && p.ListenPort < 1024 {
		return newError(CodeInvalidPort, "固定监听端口必须在 1024–65535 范围内")
	}
	if p.ExternalURL != "" {
		if err := ValidateExternalProxyURL(p.ExternalURL); err != nil {
			return err
		}
	}
	switch p.Mode {
	case ModeDirect:
		return nil
	case ModeExternal:
		if p.ExternalURL == "" {
			return newError(CodeMissingParam, "外部代理模式必须配置代理地址")
		}
		return nil
	case ModeBuiltin:
		if p.Core == "" {
			p.Core = DefaultCoreName
		}
		if p.Core != DefaultCoreName {
			return newError(CodeUnsupportedParam, "第一阶段仅支持 sing-box 核心")
		}
		if p.ActiveNodeID == "" {
			return newError(CodeMissingParam, "内置代理模式必须选择活动节点")
		}
		if _, ok := catalog.FindNode(p.ActiveNodeID); !ok {
			return ErrNodeNotFound
		}
		return nil
	default:
		return newError(CodeInvalidMode, "不支持的代理模式")
	}
}

// ValidateSubscription 校验订阅对象。
func ValidateSubscription(sub Subscription, allowedPorts []uint16) error {
	if sub.ID == "" {
		return newError(CodeMissingParam, "订阅 ID 不能为空")
	}
	if utf8.RuneCountInString(sub.Name) > MaxSubNameRunes || hasUnsafeRunes(sub.Name) {
		return newError(CodeInvalidInput, "订阅名称无效")
	}
	if _, err := ValidateSubscriptionURL(sub.URL, allowedPorts); err != nil {
		return err
	}
	if sub.FetchMode != FetchModeDirect && sub.FetchMode != FetchModeCurrentProxy {
		return newError(CodeInvalidInput, "不支持的订阅拉取模式")
	}
	if sub.UpdateIntervalHour < 0 || sub.UpdateIntervalHour > 720 {
		return newError(CodeInvalidInput, "订阅更新间隔超出范围")
	}
	return nil
}
