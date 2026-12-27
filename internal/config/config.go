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

const (
	PlatformFnOS     = "fnos"
	PlatformSynology = "synology"
	PlatformLinux    = "linux"
	PlatformDocker   = "docker"
	PlatformWindows  = "windows"
	PlatformDarwin   = "darwin"
)

type LoadOptions struct {
	Desktop bool
}

type Config struct {
	PkgVar                                 string
	AllowedRoots                           []string
	AccessibleRoots                        []string
	DefaultTarget                          string
	ListenAddr                             string
	Platform                               string
	Desktop                                bool
	ServicePort                            int
	GatewaySocket                          string
	GatewayPrefix                          string
	AppEnv, TDLBin, SingBoxBin, EngineMode string
	TLSCertFile, TLSKeyFile                string
	TLSAutoSelfSigned                      bool
	SecretKey                              []byte `json:"-"`
}

func (c Config) IsDesktop() bool {
	return c.Desktop || c.Platform == PlatformWindows || c.Platform == PlatformDarwin
}

func hasLegacyNASEnv() bool {
	for _, key := range []string{
		"TRIM_PKGVAR",
		"TRIM_DATA_SHARE_PATHS",
		"TRIM_DATA_ACCESSIBLE_PATHS",
		"TRIM_SERVICE_PORT",
		"TRIM_LISTEN_ADDR",
		"TRIM_GATEWAY_SOCKET",
		"TRIM_GATEWAY_PREFIX",
		"SYNO_ACL_TOLERANT",
	} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return true
		}
	}
	return false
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
	return LoadWithOptions(LoadOptions{})
}

func LoadDesktop() (Config, error) {
	return LoadWithOptions(LoadOptions{Desktop: true})
}

func LoadWithOptions(opts LoadOptions) (Config, error) {
	c := Config{
		PkgVar:        os.Getenv("TRIM_PKGVAR"),
		Desktop:       opts.Desktop,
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
	if c.ListenAddr == "" && opts.Desktop {
		c.ListenAddr = "127.0.0.1"
	}
	if c.ListenAddr != "" && c.ListenAddr != "localhost" && net.ParseIP(c.ListenAddr) == nil {
		return Config{}, errors.New("LISTEN_ADDR 必须为合法 IP 地址或 localhost")
	}
	if opts.Desktop && c.ListenAddr != "" && c.ListenAddr != "localhost" {
		ip := net.ParseIP(c.ListenAddr)
		if ip == nil || !ip.IsLoopback() {
			return Config{}, errors.New("桌面模式 LISTEN_ADDR 仅允许本机回环地址")
		}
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
			platform = PlatformFnOS
		case SynoACLTolerant():
			platform = PlatformSynology
		case (opts.Desktop || !hasLegacyNASEnv()) && (runtime.GOOS == PlatformWindows || runtime.GOOS == PlatformDarwin):
			platform = runtime.GOOS
		default:
			platform = PlatformLinux
		}
	}
	switch platform {
	case PlatformFnOS, PlatformSynology, PlatformLinux, PlatformDocker, PlatformWindows, PlatformDarwin:
		c.Platform = platform
	default:
		return Config{}, errors.New("APP_PLATFORM 必须为 fnos、synology、linux、docker、windows 或 darwin")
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
	rawSharePaths := os.Getenv("TRIM_DATA_SHARE_PATHS")
	rawAccessiblePaths := os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS")
	var defaultDownloadRoot string
	if c.Platform == PlatformDocker || c.Platform == PlatformWindows || c.Platform == PlatformDarwin {
		needPkgVar := strings.TrimSpace(c.PkgVar) == ""
		needDownloadRoot := strings.TrimSpace(rawSharePaths) == "" && strings.TrimSpace(rawAccessiblePaths) == ""
		if needPkgVar || needDownloadRoot {
			defPkg, defDL, err := defaultPlatformPathsFn(c.Platform)
			if err != nil {
				return Config{}, err
			}
			if needPkgVar && defPkg != "" {
				c.PkgVar = defPkg
			}
			if needDownloadRoot && defDL != "" {
				defaultDownloadRoot = defDL
			}
		}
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
	for _, root := range filepath.SplitList(rawSharePaths) {
		if err := appendRoot(root, false); err != nil {
			return Config{}, err
		}
	}
	for _, root := range filepath.SplitList(rawAccessiblePaths) {
		if err := appendRoot(root, true); err != nil {
			return Config{}, err
		}
	}
	if defaultDownloadRoot != "" && len(c.AllowedRoots) == 0 {
		if !filepath.IsAbs(defaultDownloadRoot) || hasParent(defaultDownloadRoot) {
			return Config{}, errors.New("共享目录必须为绝对路径")
		}
		if err := os.MkdirAll(defaultDownloadRoot, defaultSharedDirPerm); err != nil {
			return Config{}, err
		}
		if err := appendRoot(defaultDownloadRoot, true); err != nil {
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

func (c Config) SetupAllowed(hasAdmin bool) bool {
	if hasAdmin {
		return false
	}
	return c.AppEnv == "development" || c.Platform == PlatformDocker || c.IsDesktop()
}

func validateInitConfig(init *InitConfig) error {
	if strings.TrimSpace(init.AdminPassword) == "" || len(init.AdminPassword) > 72 {
		return errors.New("安装参数无效或缺少管理员密码")
	}
	if init.ProxyURL != "" {
		u, err := url.Parse(init.ProxyURL)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
			return errors.New("安装代理地址无效或含凭据")
		}
	}
	return nil
}

func readAdminPasswordFile(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New("读取 ADMIN_PASSWORD_FILE 失败")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return "", errors.New("ADMIN_PASSWORD_FILE 不是有效文件")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		clear(raw)
		return "", errors.New("ADMIN_PASSWORD_FILE 内容无效或过大")
	}
	defer clear(raw)
	line, _, _ := strings.Cut(string(raw), "\n")
	line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if line == "" {
		return "", errors.New("安装参数无效或缺少管理员密码")
	}
	return line, nil
}

func consumeInitFromEnv(limit int64) (*InitConfig, error) {
	pwFile := strings.TrimSpace(os.Getenv("ADMIN_PASSWORD_FILE"))
	pwEnv := os.Getenv("ADMIN_PASSWORD")
	if pwFile == "" && pwEnv == "" {
		return nil, nil
	}
	var pw string
	if pwFile != "" {
		var err error
		pw, err = readAdminPasswordFile(pwFile, limit)
		if err != nil {
			return nil, err
		}
	} else {
		pw = pwEnv
	}
	init := &InitConfig{
		AdminPassword: pw,
		ProxyURL:      strings.TrimSpace(os.Getenv("INIT_PROXY_URL")),
	}
	if err := validateInitConfig(init); err != nil {
		return nil, err
	}
	return init, nil
}

// ConsumeInit 读取后立即删除明文，即使参数无效也不重复消费。已有管理员不会被覆盖。
func (c Config) ConsumeInit(hasAdmin bool) (*InitConfig, error) {
	path := filepath.Join(c.PkgVar, "init.json")
	const limit = 64 << 10
	data, err := readPrivate(path, limit)
	if errors.Is(err, os.ErrNotExist) {
		if hasAdmin {
			return nil, nil
		}
		// 仅开发环境、Docker 与桌面端允许通过环境变量或密码文件完成首次初始化，
		// fnos/synology/linux 生产安装必须依赖受限权限的 init.json。
		if c.AppEnv == "development" || c.Platform == PlatformDocker || c.IsDesktop() {
			init, envErr := consumeInitFromEnv(limit)
			if envErr != nil || init != nil {
				return init, envErr
			}
		}
		if !c.SetupAllowed(false) {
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
	if len(data) > limit || json.Unmarshal(data, &init) != nil {
		return nil, errors.New("安装参数无效或缺少管理员密码")
	}
	if err := validateInitConfig(&init); err != nil {
		return nil, err
	}
	return &init, nil
}
