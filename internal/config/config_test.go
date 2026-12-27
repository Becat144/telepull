package config

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func env(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	for _, name := range []string{"APP_ENV", "APP_PLATFORM", "LISTEN_ADDR", "TRIM_LISTEN_ADDR", "TRIM_GATEWAY_SOCKET", "TRIM_GATEWAY_PREFIX", "TRIM_DATA_SHARE_PATHS", "TRIM_DATA_ACCESSIBLE_PATHS", "TRIM_SERVICE_PORT", "TDL_BIN", "ENGINE_MODE", "TLS_CERT_FILE", "TLS_KEY_FILE", "TLS_AUTO_SELF_SIGNED", "SYNO_ACL_TOLERANT", "ADMIN_PASSWORD", "ADMIN_PASSWORD_FILE", "INIT_PROXY_URL", "UMASK"} {
		t.Setenv(name, "")
	}
	t.Setenv("TRIM_PKGVAR", root)
	return root
}

func TestLoadListenAddrAndPlatform(t *testing.T) {
	env(t)
	c := mustLoad(t)
	if c.ListenAddr != "" || c.Platform != "linux" {
		t.Fatalf("默认值不符: listen=%q platform=%q", c.ListenAddr, c.Platform)
	}
	t.Setenv("LISTEN_ADDR", "127.0.0.1")
	t.Setenv("APP_PLATFORM", "fnos")
	c = mustLoad(t)
	if c.ListenAddr != "127.0.0.1" || c.Platform != "fnos" {
		t.Fatalf("显式配置不符: listen=%q platform=%q", c.ListenAddr, c.Platform)
	}
	t.Setenv("LISTEN_ADDR", "localhost")
	t.Setenv("APP_PLATFORM", "")
	t.Setenv("SYNO_ACL_TOLERANT", "1")
	c = mustLoad(t)
	if c.ListenAddr != "localhost" || c.Platform != "synology" {
		t.Fatalf("群晖推断不符: listen=%q platform=%q", c.ListenAddr, c.Platform)
	}
	t.Setenv("LISTEN_ADDR", "not-an-ip")
	if _, err := Load(); err == nil {
		t.Fatal("应拒绝无效 LISTEN_ADDR")
	}
	t.Setenv("LISTEN_ADDR", "")
	t.Setenv("APP_PLATFORM", "windows-unknown")
	if _, err := Load(); err == nil {
		t.Fatal("应拒绝无效 APP_PLATFORM")
	}
}

func TestLoadTLS(t *testing.T) {
	root := env(t)
	c := mustLoad(t)
	if c.TLSAutoSelfSigned || c.TLSCertFile != "" || c.TLSKeyFile != "" {
		t.Fatal("默认不启用 TLS")
	}
	t.Setenv("TLS_AUTO_SELF_SIGNED", "true")
	if !mustLoad(t).TLSAutoSelfSigned {
		t.Fatal("未启用自签证书")
	}
	t.Setenv("TLS_AUTO_SELF_SIGNED", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("接受了无效布尔值")
	}
	t.Setenv("TLS_AUTO_SELF_SIGNED", "0")
	cert, key := filepath.Join(root, "tls.crt"), filepath.Join(root, "tls.key")
	t.Setenv("TLS_CERT_FILE", cert)
	if _, err := Load(); err == nil {
		t.Fatal("缺少密钥时不能按 HTTP 启动")
	}
	t.Setenv("TLS_KEY_FILE", key)
	c = mustLoad(t)
	if c.TLSCertFile != cert || c.TLSKeyFile != key || c.TLSAutoSelfSigned {
		t.Fatal("未读到证书路径")
	}
}

func mustLoad(t *testing.T) Config {
	t.Helper()
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDefaultsAndKey(t *testing.T) {
	root := env(t)
	c := mustLoad(t)
	if c.PkgVar != root || c.ServicePort != 18880 || c.AppEnv != "production" || c.EngineMode != "tdl" || c.TDLBin != "tdl" || len(c.SecretKey) != 32 || c.SetupAllowed(false) {
		t.Fatal("默认配置有误")
	}
	for _, sub := range []string{"", "db", "tdl_home", "tmp", "logs", "secret.key"} {
		info, err := os.Lstat(filepath.Join(root, sub))
		if err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0700)
		if sub == "secret.key" {
			mode = 0600
		} else if !info.IsDir() {
			t.Errorf("%s 必须为目录", sub)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != mode {
			t.Errorf("%s 权限为 %v", sub, info.Mode())
		}
	}
	if !bytes.Equal(c.SecretKey, mustLoad(t).SecretKey) {
		t.Fatal("重启丢失密钥")
	}
	keyPath := filepath.Join(root, "secret.key")
	write(t, keyPath, "short")
	if _, err := Load(); err == nil {
		t.Fatal("不能替换损坏密钥")
	}
	if b, _ := os.ReadFile(keyPath); string(b) != "short" {
		t.Fatal("错误覆盖现有密钥")
	}
}

func TestLoadOverridesAndInvalidValues(t *testing.T) {
	env(t)
	roots := []string{t.TempDir(), t.TempDir()}
	t.Setenv("TRIM_DATA_SHARE_PATHS", strings.Join(roots, string(os.PathListSeparator)))
	t.Setenv("TRIM_SERVICE_PORT", "9999")
	t.Setenv("APP_ENV", "development")
	t.Setenv("TDL_BIN", "custom")
	t.Setenv("ENGINE_MODE", "mock")
	c := mustLoad(t)
	if !slices.Equal(c.AllowedRoots, roots) || c.DefaultTarget != roots[0] || c.ServicePort != 9999 || !c.SetupAllowed(false) || c.SetupAllowed(true) || c.EngineMode != "mock" || c.TDLBin != "custom" {
		t.Fatal("覆盖配置错误")
	}
	for _, tc := range [][2]string{{"APP_ENV", "debug"}, {"ENGINE_MODE", "dev"}, {"TRIM_SERVICE_PORT", "0"}, {"TRIM_SERVICE_PORT", "65536"}, {"TRIM_SERVICE_PORT", "port"}, {"TRIM_PKGVAR", ""}, {"TRIM_PKGVAR", "."}, {"TRIM_DATA_SHARE_PATHS", "."}} {
		t.Run(tc[0]+tc[1], func(t *testing.T) {
			t.Setenv(tc[0], tc[1])
			if _, err := Load(); err == nil {
				t.Error("应拒绝无效环境变量")
			}
		})
	}
}

func TestEncryptDecrypt(t *testing.T) {
	env(t)
	key := mustLoad(t).SecretKey
	data := []byte("代理凭据")
	a, err := Encrypt(key, data)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encrypt(key, data)
	if err != nil || bytes.Equal(a, b) || bytes.Contains(a, data) {
		t.Fatal("随机数或加密不正确")
	}
	plain, err := Decrypt(key, a)
	if err != nil || !bytes.Equal(plain, data) {
		t.Fatal("解密失败")
	}
	if _, err := Encrypt(key[:16], data); err == nil {
		t.Error("不应使用短密钥")
	}
	if _, err := Decrypt(key[:16], a); err == nil {
		t.Error("不应使用短密钥")
	}
	if _, err := Decrypt(key, a[:8]); err == nil {
		t.Error("未拒绝截断密文")
	}
	a[len(a)-1] ^= 1
	if _, err := Decrypt(key, a); err == nil {
		t.Error("未识别篡改")
	}
}

func TestConsumeInit(t *testing.T) {
	root := env(t)
	c := mustLoad(t)
	if _, err := c.ConsumeInit(false); !errors.Is(err, ErrSetupRequired) {
		t.Fatalf("未初始化的生产启动应报告缺失 %v", err)
	}
	if init, err := c.ConsumeInit(true); err != nil || init != nil {
		t.Errorf("老用户启动失败 %v", err)
	}
	p := filepath.Join(root, "init.json")
	write(t, p, `{"admin_password":"`+strings.Repeat("界", 25)+`"}`)
	if _, err := c.ConsumeInit(false); err == nil {
		t.Error("不应接受 bcrypt 无法处理的超长密码")
	}
	write(t, p, `{"admin_password":"{{PASSWORD_4lqxofow}}","proxy_url":"http://localhost:444"}`)
	init, err := c.ConsumeInit(false)
	if err != nil || init == nil || init.AdminPassword != "{{PASSWORD_4lqxofow}}" || init.ProxyURL != "http://localhost:444" {
		t.Fatalf("首次消费失败 %v", err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("残留明文文件")
	}
	write(t, p, `{"admin_password":"{{PASSWORD_8xfpf754}}"}`)
	if init, err := c.ConsumeInit(true); err != nil || init != nil {
		t.Fatal("已有管理员时安装文件不应触发改密")
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("已有管理员时不应保留明文安装文件")
	}
	for _, text := range []string{`{"admin_password":"秘密",`, `{}`, `{"admin_password":"秘密","proxy_url":"http://u:pw@localhost:444"}`} {
		write(t, p, text)
		if _, err := c.ConsumeInit(false); err == nil || strings.Contains(err.Error(), "秘密") {
			t.Error("没有安全处理非法输入")
		}
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Error("解析失败后仍残留明文")
		}
	}
	c.AppEnv = "development"
	if init, err := c.ConsumeInit(false); err != nil || init != nil {
		t.Fatal("开发环境应允许无初始文件")
	}
}

func TestPrivateFilesAndDirectoryLinks(t *testing.T) {
	root := env(t)
	c := mustLoad(t)
	p := filepath.Join(root, "init.json")
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ConsumeInit(false); err == nil {
		t.Error("目录不能当作安装文件")
	}
	if runtime.GOOS != "windows" {
		key := filepath.Join(root, "secret.key")
		if err := os.Chmod(key, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(); err == nil {
			t.Error("密钥不能对其他用户可读")
		}
	}
	root = env(t)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	dirLink(t, t.TempDir(), filepath.Join(root, "db"))
	if _, err := Load(); err == nil {
		t.Error("应用私有目录不应跟随目录链接")
	}
}

func TestValidateAllowedPathAndProbe(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "share")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	allowed := []string{root}
	for _, path := range []string{root, filepath.Join(root, "未建", "目录")} {
		got, err := ValidateAllowedPath(path, allowed)
		real, _ := filepath.EvalSymlinks(root)
		rel, _ := filepath.Rel(root, path)
		if err != nil || got != filepath.Join(real, rel) {
			t.Errorf("合法路径 %q 被拒绝 %q %v", path, got, err)
		}
	}
	for _, path := range []string{"", parent, "relative", root + "-other", root + "/sub/../video", root + "/../share/abc"} {
		if _, err := ValidateAllowedPath(path, allowed); err == nil {
			t.Errorf("未拒绝越界 %q", path)
		}
	}
	existing := filepath.Join(root, ".write_test")
	write(t, existing, "用户文件")
	if err := ProbeWritable(root, allowed); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(existing); string(data) != "用户文件" {
		t.Fatal("破坏现有文件")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Fatal("遗留探针")
	}
	if err := ProbeWritable(parent, allowed); err == nil {
		t.Fatal("越界探针")
	}
	if err := ProbeWritable(filepath.Join(root, "missing"), allowed); err == nil {
		t.Fatal("探针不应创建目录")
	}
}

func dirLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err == nil {
		return
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	// Windows 未启用开发者模式时用目录联接实测重解析点。
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `New-Item -ItemType Junction -Path $env:TEST_LINK -Target $env:TEST_TARGET -ErrorAction Stop | Out-Null`)
	cmd.Env = append(os.Environ(), "TEST_LINK="+link, "TEST_TARGET="+target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("目录联接创建失败 %v %s", err, out)
	}
	t.Log("已使用 Windows 目录联接")
}

func TestSymlinkEscapeAndDangling(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(root, "escape")
	dirLink(t, outside, link)
	check := func() {
		for _, target := range []string{link, filepath.Join(link, "未建", "目录")} {
			if got, err := ValidateAllowedPath(target, []string{root}); err == nil {
				t.Errorf("越界路径 %q 被解析为 %q", target, got)
			}
		}
	}
	check()
	if err := ProbeWritable(link, []string{root}); err == nil {
		t.Error("探针允许越界")
	}
	if err := os.Remove(outside); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestDiscoverFFmpeg(t *testing.T) {
	dir := t.TempDir()
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	p := filepath.Join(dir, name)
	write(t, p, "测试文件")
	for _, bad := range []string{dir, "relative", filepath.Join(dir, "missing")} {
		if _, err := DiscoverFFmpeg(bad); err == nil {
			t.Errorf("未拒绝 %q", bad)
		}
	}
	if runtime.GOOS != "windows" {
		if _, err := DiscoverFFmpeg(p); err == nil {
			t.Error("未拒绝不可执行文件")
		}
		if err := os.Chmod(p, 0777); err != nil {
			t.Fatal(err)
		}
		if _, err := DiscoverFFmpeg(p); err == nil {
			t.Error("未拒绝全局可写文件")
		}
		if err := os.Chmod(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := DiscoverFFmpeg(p); err != nil || !strings.EqualFold(filepath.Base(got), name) {
		t.Errorf("合法文件被拒绝 %q %v", got, err)
	}
	t.Setenv("PATH", dir)
	if got, err := DiscoverFFmpeg(""); err != nil || got == "" {
		t.Fatalf("自动探测失败 %v", err)
	}
	for _, want := range []string{
		"/var/packages/ffmpeg7/target/bin/ffmpeg",
		"/var/packages/ffmpeg6/target/bin/ffmpeg",
		"/var/packages/VideoStation/target/bin/ffmpeg",
	} {
		if !slices.Contains(defaultFFmpegCandidates, want) {
			t.Errorf("缺少群晖 FFmpeg 候选路径 %s", want)
		}
	}
}

func TestSynoACLTolerant(t *testing.T) {
	root := env(t)
	if SynoACLTolerant() {
		t.Fatal("默认不应开启群晖 ACL 容错模式")
	}
	t.Setenv("SYNO_ACL_TOLERANT", "1")
	if !SynoACLTolerant() {
		t.Fatal("应识别 SYNO_ACL_TOLERANT=1")
	}
	c := mustLoad(t)
	sub := filepath.Join(root, "syno_sub")
	if err := EnsurePrivateDir(sub); err != nil {
		t.Fatalf("EnsurePrivateDir 失败: %v", err)
	}
	p := filepath.Join(root, "init.json")
	write(t, p, `{"admin_password":"syno-acl-password"}`)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(p, 0644); err != nil {
			t.Fatal(err)
		}
	}
	init, err := c.ConsumeInit(false)
	if err != nil || init == nil || init.AdminPassword != "syno-acl-password" {
		t.Fatalf("群晖 ACL 模式下应允许读取当前用户所有的私有文件: %v", err)
	}
}

func TestAccessibleRootsDefaultTargetAndSharedPerm(t *testing.T) {
	env(t)
	defaultShare := t.TempDir()
	authorizedDir := t.TempDir()
	t.Setenv("TRIM_DATA_SHARE_PATHS", strings.Join([]string{defaultShare, authorizedDir}, string(os.PathListSeparator)))
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", authorizedDir)

	c := mustLoad(t)
	if c.DefaultTarget != authorizedDir {
		t.Fatalf("应优先选用已授权文件夹作为默认目标目录，实际=%q 期望=%q", c.DefaultTarget, authorizedDir)
	}
	if !slices.Equal(c.AccessibleRoots, []string{authorizedDir}) {
		t.Fatalf("AccessibleRoots 不符: %v", c.AccessibleRoots)
	}
	if len(c.AllowedRoots) != 2 || c.AllowedRoots[0] != defaultShare || c.AllowedRoots[1] != authorizedDir {
		t.Fatalf("AllowedRoots 去重或顺序异常: %v", c.AllowedRoots)
	}

	nested := filepath.Join(authorizedDir, "频道A", "Season 2026")
	if err := EnsureSharedDir(nested, authorizedDir); err != nil {
		t.Fatalf("EnsureSharedDir 失败: %v", err)
	}
	video := filepath.Join(nested, "ep01.mp4")
	if err := os.WriteFile(video, []byte("demo"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSharedFile(video); err != nil {
		t.Fatalf("EnsureSharedFile 失败: %v", err)
	}
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(nested)
		if err != nil {
			t.Fatal(err)
		}
		if dirInfo.Mode().Perm()&0755 != 0755 {
			t.Fatalf("共享子目录权限应至少为 0755，实际 %o", dirInfo.Mode().Perm())
		}
		fileInfo, err := os.Stat(video)
		if err != nil {
			t.Fatal(err)
		}
		if fileInfo.Mode().Perm()&0644 != 0644 {
			t.Fatalf("共享媒体文件权限应至少为 0644，实际 %o", fileInfo.Mode().Perm())
		}
	}
}

func isolateUserDirs(t *testing.T) (configBase string, homeDir string) {
	t.Helper()
	base := t.TempDir()
	homeDir = filepath.Join(base, "home")
	appData := filepath.Join(base, "appdata", "Roaming")
	xdgConfig := filepath.Join(base, "xdg-config")
	for _, d := range []string{homeDir, appData, xdgConfig, filepath.Join(homeDir, "Library", "Application Support")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("USERPROFILE", homeDir)
	t.Setenv("HOME", homeDir)
	t.Setenv("AppData", appData)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return cfgDir, homeDir
}

func TestDefaultPlatformPaths(t *testing.T) {
	pkgVar, dlRoot, err := DefaultPlatformPaths(PlatformDocker)
	if err != nil || pkgVar != "/data" || dlRoot != "/downloads" {
		t.Fatalf("docker 默认路径不符: pkgVar=%q dlRoot=%q err=%v", pkgVar, dlRoot, err)
	}
	cfgBase := filepath.Join(t.TempDir(), "CfgBase")
	home := filepath.Join(t.TempDir(), "Home")
	for _, plat := range []string{PlatformWindows, PlatformDarwin} {
		pkgVar, dlRoot, err = defaultPlatformPathsWith(plat, cfgBase, home)
		if err != nil {
			t.Fatalf("%s 默认路径报错: %v", plat, err)
		}
		if pkgVar != filepath.Join(cfgBase, "TelePull") || dlRoot != filepath.Join(home, "Downloads", "TelePull") {
			t.Fatalf("%s 默认路径不符: pkgVar=%q dlRoot=%q", plat, pkgVar, dlRoot)
		}
	}
	for _, plat := range []string{PlatformFnOS, PlatformSynology, PlatformLinux} {
		pkgVar, dlRoot, err = DefaultPlatformPaths(plat)
		if err != nil || pkgVar != "" || dlRoot != "" {
			t.Fatalf("%s 不应隐式回填路径: pkgVar=%q dlRoot=%q err=%v", plat, pkgVar, dlRoot, err)
		}
	}
	if _, _, err := defaultPlatformPathsWith(PlatformWindows, "", home); err == nil {
		t.Fatal("缺少配置目录时应返回错误")
	}
	if _, _, err := defaultPlatformPathsWith(PlatformDarwin, cfgBase, ""); err == nil {
		t.Fatal("缺少主目录时应返回错误")
	}
	if _, _, err := DefaultPlatformPaths("unknown-os"); err == nil {
		t.Fatal("未知平台应返回错误")
	}
}

func TestDockerZeroConfigDesktopAndLegacyCompatibility(t *testing.T) {
	// 1. Docker 平台零配置自动创建默认状态目录与下载目录，生产环境下允许首次网页引导初始化
	env(t)
	t.Setenv("TRIM_PKGVAR", "")
	t.Setenv("APP_PLATFORM", PlatformDocker)
	tmp := t.TempDir()
	mockData := filepath.Join(tmp, "data")
	mockDownloads := filepath.Join(tmp, "downloads")
	origFn := defaultPlatformPathsFn
	defaultPlatformPathsFn = func(platform string) (string, string, error) {
		if platform == PlatformDocker {
			return mockData, mockDownloads, nil
		}
		return origFn(platform)
	}
	t.Cleanup(func() { defaultPlatformPathsFn = origFn })

	c, err := Load()
	if err != nil {
		t.Fatalf("docker 零配置加载失败: %v", err)
	}
	if c.Platform != PlatformDocker || c.IsDesktop() {
		t.Fatalf("docker 平台属性异常: platform=%q desktop=%v", c.Platform, c.IsDesktop())
	}
	if c.PkgVar != mockData || c.DefaultTarget != mockDownloads {
		t.Fatalf("docker 默认目录回填异常: pkgVar=%q defaultTarget=%q", c.PkgVar, c.DefaultTarget)
	}
	if !slices.Equal(c.AllowedRoots, []string{mockDownloads}) || !slices.Equal(c.AccessibleRoots, []string{mockDownloads}) {
		t.Fatalf("docker 授权根目录不符: allowed=%v accessible=%v", c.AllowedRoots, c.AccessibleRoots)
	}
	if !c.SetupAllowed(false) || c.SetupAllowed(true) {
		t.Fatal("docker 生产环境在无管理员时应允许 SetupAllowed(false)==true，已有管理员时为 false")
	}
	if init, err := c.ConsumeInit(false); err != nil || init != nil {
		t.Fatalf("docker 无 init.json 且无环境变量时不应报 ErrSetupRequired: init=%+v err=%v", init, err)
	}

	// 2. 显式传入全部新平台值校验，并核对生产环境 SetupAllowed 矩阵
	for _, tc := range []struct {
		platform  string
		wantSetup bool
		wantDesk  bool
	}{
		{PlatformFnOS, false, false},
		{PlatformSynology, false, false},
		{PlatformLinux, false, false},
		{PlatformDocker, true, false},
		{PlatformWindows, true, true},
		{PlatformDarwin, true, true},
	} {
		root := env(t)
		share := t.TempDir()
		t.Setenv("TRIM_PKGVAR", root)
		t.Setenv("TRIM_DATA_SHARE_PATHS", share)
		t.Setenv("APP_PLATFORM", tc.platform)
		got := mustLoad(t)
		if got.Platform != tc.platform || got.SetupAllowed(false) != tc.wantSetup || got.SetupAllowed(true) || got.IsDesktop() != tc.wantDesk {
			t.Fatalf("平台 %s 校验不符: got=%+v setup=%v desk=%v", tc.platform, got.Platform, got.SetupAllowed(false), got.IsDesktop())
		}
	}

	// 3. hasLegacyNASEnv 保护：任一传统 NAS 环境变量非空时，Load() 在未显式传 APP_PLATFORM 时保持推断为 linux/fnos/synology
	root := env(t)
	if !hasLegacyNASEnv() {
		t.Fatal("设置了 TRIM_PKGVAR 时 hasLegacyNASEnv 应为 true")
	}
	if got := mustLoad(t); got.Platform != PlatformLinux {
		t.Fatalf("存在 TRIM_PKGVAR 时默认平台应保持 linux，实际为 %q", got.Platform)
	}
	t.Setenv("TRIM_PKGVAR", "")
	if hasLegacyNASEnv() {
		t.Fatal("清空全部传统 NAS 变量后 hasLegacyNASEnv 应为 false")
	}
	t.Setenv("TRIM_PKGVAR", root)
	t.Setenv("TRIM_GATEWAY_PREFIX", "/app/tg-fnos-dl")
	if !hasLegacyNASEnv() {
		t.Fatal("设置了 TRIM_GATEWAY_PREFIX 时 hasLegacyNASEnv 应为 true")
	}

	// 4. LoadDesktop() 默认绑定 127.0.0.1、启用桌面模式与零配置用户目录
	env(t)
	defaultPlatformPathsFn = origFn
	cfgDir, homeDir := isolateUserDirs(t)
	t.Setenv("TRIM_PKGVAR", "")
	if runtime.GOOS != PlatformWindows && runtime.GOOS != PlatformDarwin {
		t.Setenv("APP_PLATFORM", PlatformWindows)
	}
	deskCfg, err := LoadDesktop()
	if err != nil {
		t.Fatalf("LoadDesktop 失败: %v", err)
	}
	wantPlat := runtime.GOOS
	if wantPlat != PlatformWindows && wantPlat != PlatformDarwin {
		wantPlat = PlatformWindows
	}
	if deskCfg.ListenAddr != "127.0.0.1" || deskCfg.Platform != wantPlat || !deskCfg.IsDesktop() || !deskCfg.SetupAllowed(false) {
		t.Fatalf("LoadDesktop 属性不符: listen=%q platform=%q isDesktop=%v setupAllowed=%v", deskCfg.ListenAddr, deskCfg.Platform, deskCfg.IsDesktop(), deskCfg.SetupAllowed(false))
	}
	wantPkgVar := filepath.Join(cfgDir, "TelePull")
	wantDL := filepath.Join(homeDir, "Downloads", "TelePull")
	if deskCfg.PkgVar != wantPkgVar || deskCfg.DefaultTarget != wantDL {
		t.Fatalf("LoadDesktop 默认路径不符: pkgVar=%q (期望 %q), defaultTarget=%q (期望 %q)", deskCfg.PkgVar, wantPkgVar, deskCfg.DefaultTarget, wantDL)
	}
}

func TestConsumeInitFromAdminPasswordEnvAndFile(t *testing.T) {
	env(t)

	// 除开发环境、Docker 和桌面端外，生产安装不得通过环境变量/密码文件完成首次初始化
	for _, platform := range []string{PlatformLinux, PlatformFnOS, PlatformSynology} {
		t.Setenv("TRIM_PKGVAR", t.TempDir())
		t.Setenv("APP_PLATFORM", platform)
		t.Setenv("APP_ENV", "production")
		prodCfg := mustLoad(t)
		t.Setenv("ADMIN_PASSWORD", "env-should-be-ignored")
		if init, err := prodCfg.ConsumeInit(false); err == nil || init != nil {
			t.Fatalf("平台 %s 生产模式不应消费 ADMIN_PASSWORD: init=%+v err=%v", platform, init, err)
		}
		t.Setenv("ADMIN_PASSWORD", "")
	}

	t.Setenv("TRIM_PKGVAR", t.TempDir())
	shareDir := t.TempDir()
	t.Setenv("TRIM_DATA_SHARE_PATHS", shareDir)
	t.Setenv("TRIM_DATA_ACCESSIBLE_PATHS", shareDir)
	t.Setenv("APP_PLATFORM", PlatformDocker)
	t.Setenv("APP_ENV", "production")
	c := mustLoad(t)

	// ADMIN_PASSWORD + INIT_PROXY_URL 首启消费
	t.Setenv("ADMIN_PASSWORD", "docker-first-boot-pw")
	t.Setenv("INIT_PROXY_URL", "socks5://127.0.0.1:1080")
	init, err := c.ConsumeInit(false)
	if err != nil || init == nil || init.AdminPassword != "docker-first-boot-pw" || init.ProxyURL != "socks5://127.0.0.1:1080" {
		t.Fatalf("ADMIN_PASSWORD 首启消费失败: init=%+v err=%v", init, err)
	}
	// 已有管理员时忽略残留环境变量
	if init, err := c.ConsumeInit(true); err != nil || init != nil {
		t.Fatalf("已有管理员时应忽略 ADMIN_PASSWORD: init=%+v err=%v", init, err)
	}

	// ADMIN_PASSWORD_FILE 读取首行并裁剪首尾空白与 CRLF
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("INIT_PROXY_URL", "")
	pwFile := filepath.Join(t.TempDir(), "admin_password.secret")
	if err := os.WriteFile(pwFile, []byte("  file-secret-pw \r\nignored-second-line\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ADMIN_PASSWORD_FILE", pwFile)
	init, err = c.ConsumeInit(false)
	if err != nil || init == nil || init.AdminPassword != "file-secret-pw" || init.ProxyURL != "" {
		t.Fatalf("ADMIN_PASSWORD_FILE 首启消费失败: init=%+v err=%v", init, err)
	}
	if init, err := c.ConsumeInit(true); err != nil || init != nil {
		t.Fatalf("已有管理员时应忽略 ADMIN_PASSWORD_FILE: init=%+v err=%v", init, err)
	}

	// 异常值拒绝且不泄露密码内容
	t.Setenv("INIT_PROXY_URL", "http://user:leakpw@127.0.0.1:8080")
	if _, err := c.ConsumeInit(false); err == nil || strings.Contains(err.Error(), "leakpw") || strings.Contains(err.Error(), "file-secret-pw") {
		t.Fatalf("带凭据代理应被拒绝且不泄露敏感信息: %v", err)
	}
	t.Setenv("INIT_PROXY_URL", "")
	emptyFile := filepath.Join(t.TempDir(), "empty.secret")
	if err := os.WriteFile(emptyFile, []byte("  \r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ADMIN_PASSWORD_FILE", emptyFile)
	if _, err := c.ConsumeInit(false); err == nil {
		t.Fatal("空密码文件应返回错误")
	}
	t.Setenv("ADMIN_PASSWORD_FILE", filepath.Join(t.TempDir(), "missing.secret"))
	if _, err := c.ConsumeInit(false); err == nil {
		t.Fatal("不存在的 ADMIN_PASSWORD_FILE 应返回错误")
	}
}

func TestMediaPermExplicitUmask(t *testing.T) {
	ref := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(ref, 0755); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		umask    string
		wantDir  os.FileMode
		wantFile os.FileMode
	}{
		{"002", 0775, 0664},
		{"0002", 0775, 0664},
		{"022", 0755, 0644},
		{"0022", 0755, 0644},
		{"077", 0700, 0600},
		{"000", 0777, 0666},
	} {
		t.Run("UMASK="+tc.umask, func(t *testing.T) {
			t.Setenv("UMASK", tc.umask)
			if _, ok := ParseUmask(tc.umask); !ok {
				t.Fatalf("ParseUmask(%q) 应成功", tc.umask)
			}
			gotDir, gotFile := sharedModesFromRef(ref)
			if gotDir.Perm() != tc.wantDir || gotFile.Perm() != tc.wantFile {
				t.Fatalf("UMASK=%s 权限计算错误: dir=%04o (期望 %04o), file=%04o (期望 %04o)", tc.umask, gotDir.Perm(), tc.wantDir, gotFile.Perm(), tc.wantFile)
			}
			sub := filepath.Join(ref, "umask_"+tc.umask, "sub")
			if err := EnsureSharedDir(sub, ref); err != nil {
				t.Fatalf("EnsureSharedDir 失败: %v", err)
			}
			f := filepath.Join(sub, "demo.mp4")
			if err := os.WriteFile(f, []byte("video"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := EnsureSharedFile(f); err != nil {
				t.Fatalf("EnsureSharedFile 失败: %v", err)
			}
			if runtime.GOOS != "windows" {
				di, err := os.Stat(sub)
				if err != nil || di.Mode().Perm() != tc.wantDir {
					t.Fatalf("目录实际权限不符: %v %04o != %04o", err, di.Mode().Perm(), tc.wantDir)
				}
				fi, err := os.Stat(f)
				if err != nil || fi.Mode().Perm() != tc.wantFile {
					t.Fatalf("文件实际权限不符: %v %04o != %04o", err, fi.Mode().Perm(), tc.wantFile)
				}
			}
		})
	}

	for _, bad := range []string{"", "invalid", "088", "-022", "00022", "755", "777"} {
		if _, ok := ParseUmask(bad); ok {
			t.Fatalf("ParseUmask(%q) 应拒绝非法掩码", bad)
		}
	}
}

func TestBundledBinaryDiscoveryAndDiscoverTDL(t *testing.T) {
	winCands := bundledBinaryCandidatesFromDir(`C:\TelePull`, PlatformWindows, "tdl")
	if len(winCands) != 2 || !strings.HasSuffix(strings.ToLower(winCands[0]), "tdl.exe") || !strings.HasSuffix(strings.ToLower(winCands[1]), filepath.Join("bin", "tdl.exe")) {
		t.Fatalf("Windows 捆绑二进制候选不符: %v", winCands)
	}
	macCands := bundledBinaryCandidatesFromDir("/Applications/TelePull.app/Contents/MacOS", PlatformDarwin, "tdl")
	if len(macCands) != 3 || !strings.HasSuffix(strings.ReplaceAll(macCands[2], `\`, "/"), "Resources/bin/tdl") {
		t.Fatalf("macOS 捆绑二进制候选不符: %v", macCands)
	}
	for _, want := range []string{"/opt/homebrew/bin/tdl", "/usr/local/bin/tdl", "/usr/bin/tdl"} {
		if !slices.Contains(defaultTDLCandidates, want) {
			t.Errorf("缺少 tdl 默认候选 %s", want)
		}
	}
	if !slices.Contains(defaultSingBoxCandidates, "/opt/homebrew/bin/sing-box") {
		t.Error("缺少 sing-box homebrew 候选")
	}
	if !slices.Contains(defaultFFmpegCandidates, "/opt/homebrew/bin/ffmpeg") {
		t.Error("缺少 ffmpeg homebrew 候选")
	}

	dir := t.TempDir()
	tdlName := "tdl"
	sbName := "sing-box"
	if runtime.GOOS == "windows" {
		tdlName += ".exe"
		sbName += ".exe"
	}
	tdlFile := filepath.Join(dir, tdlName)
	sbFile := filepath.Join(dir, sbName)
	write(t, tdlFile, "binary")
	write(t, sbFile, "binary")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tdlFile, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(sbFile, 0755); err != nil {
			t.Fatal(err)
		}
	}

	// 显式指定无效路径时必须立即报错（禁止回退 PATH，确保 TestVerifyOffline 语义不变）
	t.Setenv("PATH", dir)
	for _, explicit := range []string{"relative-tdl", filepath.Join(dir, "no-tdl"), dir} {
		if _, err := DiscoverTDL(explicit); err == nil {
			t.Fatalf("显式无效路径 %q 应立即失败", explicit)
		}
	}
	if got, err := DiscoverTDL(tdlFile); err != nil || !strings.EqualFold(filepath.Base(got), tdlName) {
		t.Fatalf("显式有效 tdl 失败: %q %v", got, err)
	}
	for _, defName := range []string{"", "tdl", "tdl.exe", "TDL.EXE"} {
		if got, err := DiscoverTDL(defName); err != nil || !strings.EqualFold(filepath.Base(got), tdlName) {
			t.Fatalf("默认名 %q 自动探测 tdl 失败: %q %v", defName, got, err)
		}
	}
	for _, defSB := range []string{"", "sing-box", "sing-box.exe"} {
		if got, err := DiscoverSingBox(defSB); err != nil || !strings.EqualFold(filepath.Base(got), sbName) {
			t.Fatalf("默认名 %q 自动探测 sing-box 失败: %q %v", defSB, got, err)
		}
	}
}

func TestLoadDesktopRejectsNonLoopbackListenAddr(t *testing.T) {
	env(t)
	t.Setenv("TRIM_PKGVAR", t.TempDir())
	for _, addr := range []string{"0.0.0.0", "::", "192.168.1.10", "8.8.8.8"} {
		t.Setenv("LISTEN_ADDR", addr)
		if _, err := LoadDesktop(); err == nil || !strings.Contains(err.Error(), "桌面模式 LISTEN_ADDR 仅允许本机回环地址") {
			t.Fatalf("桌面模式非回环 LISTEN_ADDR=%q 应被拒绝，实际 err=%v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1", "::1", "localhost"} {
		t.Setenv("LISTEN_ADDR", addr)
		if _, err := LoadDesktop(); err != nil {
			t.Fatalf("桌面模式回环 LISTEN_ADDR=%q 应通过，实际 err=%v", addr, err)
		}
	}
}

func TestValidateDynamicRootRejectsSymlinkAndRuntimeReplacement(t *testing.T) {
	base := t.TempDir()
	pkgVar := filepath.Join(base, "pkgvar")
	realDir := filepath.Join(base, "real")
	linkDir := filepath.Join(base, "link")
	for _, d := range []string{pkgVar, realDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}
	if _, err := ValidateDynamicRoot(linkDir, pkgVar); err == nil {
		t.Fatal("动态根目录自身为符号链接应被拒绝")
	}
	if _, err := ValidateAllowedPath(filepath.Join(realDir, "a.txt"), []string{linkDir}); err == nil {
		t.Fatal("允许根目录自身为符号链接时不应授权其下路径")
	}
	validated, err := ValidateDynamicRoot(realDir, pkgVar)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateDynamicRootRuntime(validated, pkgVar); err != nil {
		t.Fatalf("合法动态根目录运行期复核失败: %v", err)
	}
	// 运行期把已授权目录替换为指向攻击者目录的符号链接
	evilDir := filepath.Join(base, "evil")
	if err := os.MkdirAll(evilDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(validated); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evilDir, validated); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDynamicRootRuntime(validated, pkgVar); err == nil {
		t.Fatal("动态根目录运行期被替换为符号链接应立即失效")
	}
	if _, err := ValidateAllowedPath(filepath.Join(evilDir, "a.txt"), []string{validated}); err == nil {
		t.Fatal("被替换为符号链接的根目录不应继续授权")
	}
}

func TestValidateDynamicRoot(t *testing.T) {
	base := t.TempDir()
	pkgVar := filepath.Join(base, "pkgvar")
	goodDir := filepath.Join(base, "Videos", "TelePull")
	fileTarget := filepath.Join(base, "plain.txt")
	for _, d := range []string{pkgVar, filepath.Join(pkgVar, "sub"), goodDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, fileTarget, "x")

	got, err := ValidateDynamicRoot(goodDir, pkgVar)
	if err != nil {
		t.Fatalf("合法动态目录被拒绝: %v", err)
	}
	realGood, _ := filepath.EvalSymlinks(goodDir)
	if got != filepath.Clean(realGood) {
		t.Fatalf("返回真实路径不符: got=%q want=%q", got, realGood)
	}

	// 相对路径、包含 ..、文件、不存在目录、与 pkgVar 重叠或父子包含均拒绝
	for _, bad := range []string{
		"",
		"relative/dir",
		goodDir + string(filepath.Separator) + ".." + string(filepath.Separator) + "TelePull",
		fileTarget,
		filepath.Join(base, "missing"),
		pkgVar,
		filepath.Join(pkgVar, "sub"),
		base, // 包含 pkgVar 的父目录
	} {
		if _, err := ValidateDynamicRoot(bad, pkgVar); err == nil {
			t.Errorf("应拒绝非法动态目录 %q", bad)
		}
	}

	// 跨平台策略矩阵（Windows & macOS 敏感系统目录拦截）
	winEnv := map[string]string{
		"SystemRoot":        `C:\Windows`,
		"ProgramFiles":      `C:\Program Files`,
		"ProgramFiles(x86)": `C:\Program Files (x86)`,
		"ProgramData":       `C:\ProgramData`,
		"USERPROFILE":       `C:\Users\Alice`,
		"APPDATA":           `C:\Users\Alice\AppData\Roaming`,
		"LOCALAPPDATA":      `C:\Users\Alice\AppData\Local`,
	}
	winGet := func(k string) string { return winEnv[k] }
	winPkg := `C:\Users\Alice\AppData\Roaming\TelePull`
	for _, bad := range []string{
		`C:\`,
		`d:\`,
		`C:\Windows`,
		`c:\windows\System32`,
		`C:\Program Files`,
		`c:\program files\App`,
		`C:\Program Files (x86)\Tool`,
		`C:\ProgramData\Sub`,
		`C:\Users\Alice`,
		`c:\users\alice`,
		`C:\Users\Alice\AppData`,
		`C:\Users\Alice\AppData\Roaming`,
		`C:\Users\Alice\AppData\Local`,
		winPkg,
		winPkg + `\db`,
	} {
		if err := validateDynamicRootPolicy(PlatformWindows, bad, winPkg, winGet, `C:\Users\Alice`, `C:\Users\Alice\AppData\Local\Temp`); err == nil {
			t.Errorf("Windows 策略未拦截 %q", bad)
		}
	}
	for _, okPath := range []string{
		`C:\Users\Alice\Videos`,
		`C:\Users\Alice\Downloads\TelePull`,
		`D:\MediaLibrary`,
		`E:\TelegramVideos`,
	} {
		if err := validateDynamicRootPolicy(PlatformWindows, okPath, winPkg, winGet, `C:\Users\Alice`, `C:\Users\Alice\AppData\Local\Temp`); err != nil {
			t.Errorf("Windows 策略误拦合法路径 %q: %v", okPath, err)
		}
	}

	macEnv := map[string]string{"HOME": "/Users/alice"}
	macGet := func(k string) string { return macEnv[k] }
	macPkg := "/Users/alice/Library/Application Support/TelePull"
	for _, bad := range []string{
		"/",
		"/System",
		"/system/Library",
		"/Library",
		"/Library/Preferences",
		"/Applications",
		"/Applications/TelePull.app",
		"/bin",
		"/sbin",
		"/usr/local",
		"/etc",
		"/private",
		"/private/etc",
		"/private/var/db",
		"/var",
		"/var/log",
		"/dev",
		"/Users",
		"/Volumes",
		"/Users/alice",
		"/Users/alice/Library",
		macPkg,
		macPkg + "/db",
	} {
		if err := validateDynamicRootPolicy(PlatformDarwin, bad, macPkg, macGet, "/Users/alice", "/private/var/folders/xx/yy/T"); err == nil {
			t.Errorf("macOS 策略未拦截 %q", bad)
		}
	}
	for _, okPath := range []string{
		"/Users/alice/Movies",
		"/Users/alice/Downloads/TelePull",
		"/Volumes/ExternalSSD",
		"/Volumes/ExternalSSD/Telegram",
	} {
		if err := validateDynamicRootPolicy(PlatformDarwin, okPath, macPkg, macGet, "/Users/alice", "/private/var/folders/xx/yy/T"); err != nil {
			t.Errorf("macOS 策略误拦合法路径 %q: %v", okPath, err)
		}
	}
}
