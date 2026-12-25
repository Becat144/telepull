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
	for _, name := range []string{"APP_ENV", "APP_PLATFORM", "LISTEN_ADDR", "TRIM_LISTEN_ADDR", "TRIM_GATEWAY_SOCKET", "TRIM_DATA_SHARE_PATHS", "TRIM_DATA_ACCESSIBLE_PATHS", "TRIM_SERVICE_PORT", "TDL_BIN", "ENGINE_MODE", "TLS_CERT_FILE", "TLS_KEY_FILE", "TLS_AUTO_SELF_SIGNED", "SYNO_ACL_TOLERANT"} {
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
