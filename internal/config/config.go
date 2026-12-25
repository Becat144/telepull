// Package config 负责启动配置、应用私有目录和安装参数。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type Config struct {
	PkgVar                             string
	AllowedRoots                       []string
	AccessibleRoots                    []string
	DefaultTarget                      string
	ListenAddr                         string
	Platform                           string
	ServicePort                        int
	GatewaySocket                      string
	GatewayPrefix                      string
	AppEnv, TDLBin, SingBoxBin, EngineMode string
	TLSCertFile, TLSKeyFile            string
	TLSAutoSelfSigned                  bool
	SecretKey                          []byte `json:"-"`
}

func envOr(name, fallback string) string {
	if s := os.Getenv(name); s != "" {
		return s
	}
	return fallback
}

// SynoACLTolerant 表示是否启用群晖 DSM 7 SynoACL 私有目录权限容错（仅在群晖套件启动脚本中显式开启）。
func SynoACLTolerant() bool {
	v := strings.TrimSpace(os.Getenv("SYNO_ACL_TOLERANT"))
	return v == "1" || strings.EqualFold(v, "true")
}

// EnsurePrivateDir 创建并校验无符号链接的私有目录；在群晖 SynoACL 卷上允许属主为当前套件用户的 EPERM 降级。
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("状态目录无效 %s", dir)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
		if err := os.Chmod(dir, 0700); err != nil {
			if !(SynoACLTolerant() && errors.Is(err, syscall.EPERM) && ownedBySelf(info)) {
				return err
			}
		}
	}
	return nil
}

func Load() (Config, error) {
	c := Config{
		PkgVar:        os.Getenv("TRIM_PKGVAR"),
		GatewaySocket: strings.TrimSpace(os.Getenv("TRIM_GATEWAY_SOCKET")),
		GatewayPrefix: strings.TrimSpace(os.Getenv("TRIM_GATEWAY_PREFIX")),
		AppEnv:        envOr("APP_ENV", "production"),
		EngineMode:    envOr("ENGINE_MODE", "tdl"),
		TDLBin:        envOr("TDL_BIN", "tdl"),
		SingBoxBin:    envOr("SING_BOX_BIN", "sing-box"),
		TLSCertFile:   os.Getenv("TLS_CERT_FILE"),
		TLSKeyFile:    os.Getenv("TLS_KEY_FILE"),
	}
	auto, err := strconv.ParseBool(envOr("TLS_AUTO_SELF_SIGNED", "false"))
	if err != nil {
		return Config{}, errors.New("TLS_AUTO_SELF_SIGNED 必须为布尔值")
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return Config{}, errors.New("TLS_CERT_FILE 和 TLS_KEY_FILE 必须同时提供")
	}
	c.TLSAutoSelfSigned = auto
	if c.AppEnv != "production" && c.AppEnv != "development" {
		return Config{}, errors.New("APP_ENV 必须为 production 或 development")
	}
	if c.EngineMode != "tdl" && c.EngineMode != "mock" {
		return Config{}, errors.New("ENGINE_MODE 必须为 tdl 或 mock")
	}
	port, err := strconv.ParseUint(envOr("TRIM_SERVICE_PORT", "18880"), 10, 16)
	if err != nil || port == 0 {
		return Config{}, errors.New("TRIM_SERVICE_PORT 端口无效")
	}
	c.ServicePort = int(port)
	c.ListenAddr = strings.TrimSpace(envOr("LISTEN_ADDR", os.Getenv("TRIM_LISTEN_ADDR")))
	if c.ListenAddr != "" && c.ListenAddr != "localhost" && net.ParseIP(c.ListenAddr) == nil {
		return Config{}, errors.New("LISTEN_ADDR 必须为合法 IP 地址或 localhost")
	}
	if c.GatewaySocket != "" {
		if !filepath.IsAbs(c.GatewaySocket) || hasParent(c.GatewaySocket) {
			return Config{}, errors.New("TRIM_GATEWAY_SOCKET 必须为绝对路径")
		}
		c.GatewaySocket = filepath.Clean(c.GatewaySocket)
	}
	platform := strings.ToLower(strings.TrimSpace(os.Getenv("APP_PLATFORM")))
	if platform == "" {
		switch {
		case c.GatewaySocket != "":
			platform = "fnos"
		case SynoACLTolerant():
			platform = "synology"
		default:
			platform = "linux"
		}
	}
	switch platform {
	case "fnos", "synology", "linux":
		c.Platform = platform
	default:
		return Config{}, errors.New("APP_PLATFORM 必须为 fnos、synology 或 linux")
	}
	if c.GatewayPrefix != "" {
		p := strings.TrimRight(c.GatewayPrefix, "/")
		if p != "" {
			if !strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.ContainsAny(p, " \t\r\n?#\"'<>\\") || hasParent(p) {
				return Config{}, errors.New("TRIM_GATEWAY_PREFIX 前缀无效")
			}
		}
		c.GatewayPrefix = p
	}
	if !filepath.IsAbs(c.PkgVar) || hasParent(c.PkgVar) {
		return Config{}, errors.New("TRIM_PKGVAR 必须为绝对路径")
	}
	c.PkgVar = filepath.Clean(c.PkgVar)
	if filepath.Dir(c.PkgVar) == c.PkgVar {
		return Config{}, errors.New("不能将卷根目录设为应用状态目录")
	}
	seenRoots := map[string]bool{}
	appendRoot := func(raw string, accessible bool) error {
		if raw == "" {
			return nil
		}
		if !filepath.IsAbs(raw) || hasParent(raw) {
			return errors.New("共享目录必须为绝对路径")
		}
		clean := filepath.Clean(raw)
		if accessible && !containsPath(c.AccessibleRoots, clean) {
			c.AccessibleRoots = append(c.AccessibleRoots, clean)
		}
		if !seenRoots[clean] {
			seenRoots[clean] = true
			c.AllowedRoots = append(c.AllowedRoots, clean)
		}
		return nil
	}
	for _, root := range filepath.SplitList(os.Getenv("TRIM_DATA_SHARE_PATHS")) {
		if err := appendRoot(root, false); err != nil {
			return Config{}, err
		}
	}
	for _, root := range filepath.SplitList(os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS")) {
		if err := appendRoot(root, true); err != nil {
			return Config{}, err
		}
	}
	c.DefaultTarget = selectDefaultTarget(c.AccessibleRoots, c.AllowedRoots)
	for _, sub := range []string{"", "db", "tdl_home", "tmp", "logs"} {
		if err := EnsurePrivateDir(filepath.Join(c.PkgVar, sub)); err != nil {
			return Config{}, err
		}
	}
	c.SecretKey, err = loadKey(filepath.Join(c.PkgVar, "secret.key"))
	if err != nil {
		return Config{}, err
	}
	return c, nil
}

// 私有文件拒绝链接、设备和过宽的权限，打开后再次校验文件身份。
func readPrivate(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	// 拒绝任何同组或其他用户访问位；兼容 fnOS @appdata 安装/升级后将私有文件规范为 0700 的行为。
	// 群晖 DSM 7 若开启 SynoACL 继承掩码，显式启用 SYNO_ACL_TOLERANT=1 时校验文件属主为当前套件专用账号。
	if !info.Mode().IsRegular() {
		return nil, errors.New("私有文件类型或权限不安全")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		if !(SynoACLTolerant() && ownedBySelf(info)) {
			return nil, errors.New("私有文件类型或权限不安全")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("私有文件身份变化")
	}
	return io.ReadAll(io.LimitReader(f, limit+1))
}

type InitConfig struct {
	AdminPassword string `json:"admin_password"`
	ProxyURL      string `json:"proxy_url"`
}

var ErrSetupRequired = errors.New("生产环境缺少安装参数，请通过安装向导或 reset-password 初始化管理员")

func (c Config) SetupAllowed(hasAdmin bool) bool { return !hasAdmin && c.AppEnv == "development" }

// ConsumeInit 读取后立即删除明文，即使参数无效也不重复消费。已有管理员不会被覆盖。
func (c Config) ConsumeInit(hasAdmin bool) (*InitConfig, error) {
	path := filepath.Join(c.PkgVar, "init.json")
	const limit = 64 << 10
	data, err := readPrivate(path, limit)
	if errors.Is(err, os.ErrNotExist) {
		if !hasAdmin && !c.SetupAllowed(false) {
			return nil, ErrSetupRequired
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer clear(data)
	if err := os.Remove(path); err != nil {
		return nil, err
	}
	if hasAdmin {
		return nil, nil
	}
	var init InitConfig
	if len(data) > limit || json.Unmarshal(data, &init) != nil || strings.TrimSpace(init.AdminPassword) == "" || len(init.AdminPassword) > 72 {
		return nil, errors.New("安装参数无效或缺少管理员密码")
	}
	if init.ProxyURL != "" {
		u, err := url.Parse(init.ProxyURL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
			return nil, errors.New("安装代理地址无效或含凭据")
		}
	}
	return &init, nil
}
