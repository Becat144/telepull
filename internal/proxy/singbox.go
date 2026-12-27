package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
)

const (
	singBoxCheckTimeout   = 5 * time.Second
	singBoxVersionTimeout = 3 * time.Second
	maxStderrCaptureBytes = 8 << 10
)

// SingBoxCore 实现基于 sing-box 的最小化内置代理核心。
type SingBoxCore struct {
	BinPath string
	WorkDir string
	// ServerIPOverride 可选：使用已验证解析的公网 IP 替代出站 server，同时保留原始 TLS SNI 和传输 Host。
	ServerIPOverride string
}

func (c *SingBoxCore) Name() string { return DefaultCoreName }

// DiscoverSingBox 校验显式路径或默认可执行文件名，拒绝不可信/全局可写文件。
func DiscoverSingBox(customPath string) (string, error) {
	if customPath == "" {
		p, err := exec.LookPath("sing-box")
		if err != nil {
			return "", newPermanentError(CodeCoreMissing, "未找到 sing-box 代理核心二进制")
		}
		customPath = p
	}
	return validateTrustedBinary(customPath)
}

func validateTrustedBinary(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", newPermanentError(CodeCoreInvalid, "sing-box 路径必须为绝对路径")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", wrapPermanentError(CodeCoreMissing, "sing-box 二进制不存在或路径无效", err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", wrapPermanentError(CodeCoreMissing, "无法读取 sing-box 二进制信息", err)
	}
	if !info.Mode().IsRegular() {
		return "", newPermanentError(CodeCoreInvalid, "sing-box 必须是常规文件")
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.Ext(real), ".exe") {
			return "", newPermanentError(CodeCoreInvalid, "sing-box 必须为可执行文件")
		}
	} else if info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0002 != 0 {
		return "", newPermanentError(CodeCoreInvalid, "sing-box 不可执行或存在全局可写风险")
	}
	return real, nil
}

func (c *SingBoxCore) ensureBin() (string, error) {
	if c == nil || c.BinPath == "" {
		return "", newPermanentError(CodeCoreMissing, "未配置 sing-box 核心路径")
	}
	return validateTrustedBinary(c.BinPath)
}

// safeEnv 返回最小受控环境变量，不继承父进程敏感环境变量。
func (c *SingBoxCore) safeEnv() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
	}
	if runtime.GOOS == "windows" {
		if sr := os.Getenv("SystemRoot"); sr != "" {
			env = append(env, "SystemRoot="+sr)
		}
	}
	if c.WorkDir != "" {
		env = append(env, "HOME="+c.WorkDir, "TMPDIR="+c.WorkDir)
	}
	return env
}

// Version 执行 `sing-box version` 获取核心版本号。
func (c *SingBoxCore) Version(ctx context.Context) (string, error) {
	bin, err := c.ensureBin()
	if err != nil {
		return "", err
	}
	vctx, cancel := context.WithTimeout(ctx, singBoxVersionTimeout)
	defer cancel()

	cmd := exec.CommandContext(vctx, bin, "version")
	cmd.Dir = c.WorkDir
	cmd.Env = c.safeEnv()
	childproc.Configure(cmd)

	var stdout boundedBuffer
	stdout.limit = 4 << 10
	cmd.Stdout = &stdout
	cmd.Stderr = &boundedBuffer{limit: 4 << 10}

	if err := childproc.Run(cmd); err != nil {
		return "", wrapPermanentError(CodeCoreVersion, "sing-box 版本检查失败", err)
	}
	firstLine := strings.TrimSpace(strings.SplitN(stdout.String(), "\n", 2)[0])
	if !strings.HasPrefix(strings.ToLower(firstLine), "sing-box version ") {
		return "", newPermanentError(CodeCoreVersion, "无法识别的 sing-box 版本输出")
	}
	return strings.TrimSpace(firstLine[len("sing-box version "):]), nil
}

// sing-box 最小化 JSON 配置类型（强类型，绝不透传任意 map[string]any）。
type sbConfig struct {
	Log       sbLog        `json:"log"`
	Inbounds  []sbInbound  `json:"inbounds"`
	Outbounds []sbOutbound `json:"outbounds"`
	Route     sbRoute      `json:"route"`
}

type sbLog struct {
	Disabled bool `json:"disabled"`
}

type sbInbound struct {
	Type       string   `json:"type"`
	Tag        string   `json:"tag"`
	Listen     string   `json:"listen"`
	ListenPort uint16   `json:"listen_port"`
	Users      []sbUser `json:"users"`
}

type sbUser struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type sbRoute struct {
	Final string `json:"final"`
}

type sbOutbound struct {
	Type        string       `json:"type"`
	Tag         string       `json:"tag"`
	Server      string       `json:"server"`
	ServerPort  uint16       `json:"server_port,omitempty"`
	ServerPorts []string     `json:"server_ports,omitempty"`
	HopInterval string       `json:"hop_interval,omitempty"`
	UUID        string       `json:"uuid,omitempty"`
	Username    string       `json:"username,omitempty"`
	Password    string       `json:"password,omitempty"`
	Method      string       `json:"method,omitempty"`
	Security    string       `json:"security,omitempty"`
	AlterID     int          `json:"alter_id,omitempty"`
	Flow        string       `json:"flow,omitempty"`
	Obfs        *sbObfs      `json:"obfs,omitempty"`
	TLS         *sbTLS       `json:"tls,omitempty"`
	Transport   *sbTransport `json:"transport,omitempty"`
}

type sbObfs struct {
	Type     string `json:"type"`
	Password string `json:"password,omitempty"`
}

type sbTLS struct {
	Enabled    bool       `json:"enabled"`
	Insecure   bool       `json:"insecure,omitempty"`
	ServerName string     `json:"server_name,omitempty"`
	ALPN       []string   `json:"alpn,omitempty"`
	UTLS       *sbUTLS    `json:"utls,omitempty"`
	Reality    *sbReality `json:"reality,omitempty"`
}

type sbUTLS struct {
	Enabled     bool   `json:"enabled"`
	Fingerprint string `json:"fingerprint"`
}

type sbReality struct {
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"public_key"`
	ShortID   string `json:"short_id,omitempty"`
}

type sbTransport struct {
	Type        string            `json:"type"`
	Path        string            `json:"path,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	ServiceName string            `json:"service_name,omitempty"`
}

// BuildConfig 生成最小化 sing-box JSON 配置：
// - 禁用核心日志
// - 仅监听 127.0.0.1:<endpoint.Port> 的 SOCKS5 inbound，强制运行时随机用户名/密码
// - 无 TUN / 无外部控制 API / 无系统代理 / 无规则集
// - 仅单个受控 outbound，route.final 指向该节点
func (c *SingBoxCore) BuildConfig(node Node, endpoint Endpoint) ([]byte, error) {
	if endpoint.Host != "127.0.0.1" {
		return nil, newPermanentError(CodeInvalidHost, "内置代理仅允许监听 127.0.0.1")
	}
	if endpoint.Port == 0 {
		return nil, newPermanentError(CodeInvalidPort, "内置代理监听端口无效")
	}
	if endpoint.Username == "" || endpoint.Password == "" {
		return nil, newPermanentError(CodeMissingParam, "内置代理本地认证凭据缺失")
	}
	if err := ValidateNode(node, NodeValidationOptions{}); err != nil {
		return nil, wrapPermanentError(CodeInvalidInput, err.Error(), err)
	}

	server := node.Server
	if c != nil && c.ServerIPOverride != "" {
		server = c.ServerIPOverride
	}

	ob, err := buildOutbound(node, server)
	if err != nil {
		return nil, err
	}

	cfg := sbConfig{
		Log: sbLog{Disabled: true},
		Inbounds: []sbInbound{
			{
				Type:       "socks",
				Tag:        "local-in",
				Listen:     "127.0.0.1",
				ListenPort: endpoint.Port,
				Users: []sbUser{
					{
						Username: endpoint.Username,
						Password: endpoint.Password,
					},
				},
			},
		},
		Outbounds: []sbOutbound{ob},
		Route:     sbRoute{Final: "selected-node"},
	}

	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, wrapPermanentError(CodeConfigCheckFailed, "生成 sing-box 配置失败", err)
	}
	return b, nil
}

func buildOutbound(node Node, server string) (sbOutbound, error) {
	ob := sbOutbound{
		Tag:        "selected-node",
		Server:     server,
		ServerPort: node.Port,
	}

	switch node.Protocol {
	case ProtocolVLESS:
		ob.Type = "vless"
		ob.UUID = node.Auth.UUID
		ob.Flow = node.Flow
		ob.TLS = buildTLS(node)
		ob.Transport = buildTransport(node)
	case ProtocolVMess:
		ob.Type = "vmess"
		ob.UUID = node.Auth.UUID
		ob.AlterID = node.Auth.AlterID
		if node.Cipher != "" {
			ob.Security = node.Cipher
		} else {
			ob.Security = "auto"
		}
		ob.TLS = buildTLS(node)
		ob.Transport = buildTransport(node)
	case ProtocolTrojan:
		ob.Type = "trojan"
		ob.Password = node.Auth.Password
		ob.TLS = buildTLS(node)
		ob.Transport = buildTransport(node)
	case ProtocolShadowsocks:
		ob.Type = "shadowsocks"
		ob.Method = strings.ToLower(node.Cipher)
		ob.Password = node.Auth.Password
	case ProtocolHysteria2:
		ob.Type = "hysteria2"
		ob.Password = node.Auth.Password
		if len(node.ServerPorts) > 0 {
			ob.ServerPort = 0
			ob.ServerPorts = node.ServerPorts
			ob.HopInterval = node.HopInterval
		}
		if node.ObfsType != "" {
			ob.Obfs = &sbObfs{
				Type:     node.ObfsType,
				Password: node.ObfsPassword,
			}
		}
		ob.TLS = buildTLS(node)
	case ProtocolAnyTLS:
		ob.Type = "anytls"
		ob.Password = node.Auth.Password
		ob.TLS = buildTLS(node)
	case ProtocolSOCKS5:
		ob.Type = "socks"
		ob.Username = node.Auth.Username
		ob.Password = node.Auth.Password
	case ProtocolHTTP:
		ob.Type = "http"
		ob.Username = node.Auth.Username
		ob.Password = node.Auth.Password
	case ProtocolHTTPS:
		ob.Type = "http"
		ob.Username = node.Auth.Username
		ob.Password = node.Auth.Password
		ob.TLS = buildTLS(node)
	default:
		return sbOutbound{}, newPermanentError(CodeUnsupportedProtocol, "不支持的出站协议")
	}
	return ob, nil
}

func buildTLS(node Node) *sbTLS {
	if !node.TLS.Enabled {
		return nil
	}
	sni := node.TLS.ServerName
	if sni == "" {
		sni = node.Server
	}
	tlsCfg := &sbTLS{
		Enabled:    true,
		Insecure:   node.TLS.Insecure,
		ServerName: sni,
		ALPN:       node.TLS.ALPN,
	}
	if node.TLS.Fingerprint != "" {
		tlsCfg.UTLS = &sbUTLS{
			Enabled:     true,
			Fingerprint: strings.ToLower(node.TLS.Fingerprint),
		}
	}
	if node.TLS.RealityKey != "" {
		tlsCfg.Reality = &sbReality{
			Enabled:   true,
			PublicKey: node.TLS.RealityKey,
			ShortID:   node.TLS.ShortID,
		}
	}
	return tlsCfg
}

func buildTransport(node Node) *sbTransport {
	switch strings.ToLower(node.Transport.Type) {
	case "ws":
		t := &sbTransport{
			Type: "ws",
			Path: node.Transport.Path,
		}
		if t.Path == "" {
			t.Path = "/"
		}
		host := node.Transport.Host
		if host == "" {
			host = node.TLS.ServerName
		}
		if host == "" {
			host = node.Server
		}
		if host != "" {
			t.Headers = map[string]string{"Host": host}
		}
		return t
	case "grpc":
		return &sbTransport{
			Type:        "grpc",
			ServiceName: node.Transport.ServiceName,
		}
	default:
		return nil
	}
}

// Check 通过 stdin 执行 `sing-box check -c stdin` 校验配置，凭据不落盘。
func (c *SingBoxCore) Check(ctx context.Context, config []byte) error {
	bin, err := c.ensureBin()
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, singBoxCheckTimeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, bin, "check", "-c", "stdin")
	cmd.Stdin = bytes.NewReader(config)
	cmd.Dir = c.WorkDir
	cmd.Env = c.safeEnv()
	childproc.Configure(cmd)

	var stderr boundedBuffer
	stderr.limit = maxStderrCaptureBytes
	cmd.Stderr = &stderr
	cmd.Stdout = &boundedBuffer{limit: 1024}

	if err := childproc.Run(cmd); err != nil {
		msg := classifySingBoxError(stderr.String())
		return wrapPermanentError(CodeConfigCheckFailed, msg, errors.New(msg))
	}
	return nil
}

// Command 构造通过 stdin 接收配置的 `sing-box run -c stdin` 命令，并应用 childproc 进程组隔离。
func (c *SingBoxCore) Command(ctx context.Context, config []byte) (*exec.Cmd, error) {
	bin, err := c.ensureBin()
	if err != nil {
		return nil, err
	}
	// 复制一份配置字节，避免调用方清理原切片时影响子进程异步读取。
	cfgCopy := make([]byte, len(config))
	copy(cfgCopy, config)

	cmd := exec.CommandContext(ctx, bin, "run", "-c", "stdin")
	cmd.Stdin = bytes.NewReader(cfgCopy)
	cmd.Dir = c.WorkDir
	cmd.Env = c.safeEnv()
	childproc.Configure(cmd)
	return cmd, nil
}

// classifySingBoxError 对核心 stderr 做安全分类，绝不把原始 stderr（可能包含配置/密钥）透传到日志或 API。
func classifySingBoxError(stderr string) string {
	lower := strings.ToLower(stderr)
	switch {
	case strings.Contains(lower, "address already in use") || strings.Contains(lower, "bind:"):
		return "本地监听端口已被占用"
	case strings.Contains(lower, "unknown field") || strings.Contains(lower, "decode"):
		return "代理配置格式与核心版本不兼容"
	case strings.Contains(lower, "reality") || strings.Contains(lower, "utls"):
		return "TLS/Reality 参数校验失败"
	case strings.Contains(lower, "permission denied"):
		return "代理核心缺少执行或网络权限"
	case strings.Contains(lower, "missing") || strings.Contains(lower, "required"):
		return "代理配置缺少必要字段"
	default:
		return "代理核心配置校验或启动失败"
	}
}
