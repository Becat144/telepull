package main

import (
	"bytes"
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/server"
)

func packageFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFPKManifest(t *testing.T) {
	b := packageFile(t, "fpk/manifest")
	if bytes.ContainsRune(b, '\r') {
		t.Fatal("manifest 必须使用 LF")
	}
	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || values[k] != "" || strings.TrimSpace(v) == "" {
			t.Fatalf("无效或重复的字段 %q", line)
		}
		values[k] = strings.TrimSpace(v)
	}
	for k, want := range map[string]string{
		"appname": "tg-fnos-dl", "version": "2.0.0", "display_name": "TG 视频下载器",
		"desc":   "飞牛 NAS 原生免 API 凭证 Telegram 视频自动同步、历史批量下载与飞牛影视归档工具",
		"source": "thirdparty", "platform": "x86", "os_min_version": "1.2.0",
		"reloadui": "yes", "service_port": "18880", "checkport": "true", "ctl_stop": "true",
		"desktop_uidir": "ui", "desktop_applaunchname": "tg-fnos-dl.main",
	} {
		if values[k] != want {
			t.Errorf("%s = %q，期望 %q", k, values[k], want)
		}
	}
	// fpk 元数据由打包脚本独立维护，此处校验其为合法语义化版本，并保持 CLI 与服务默认版本一致。
	if !regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`).MatchString(values["version"]) ||
		version != server.Version || !regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`).MatchString(version) {
		t.Fatal("包版本必须符合语义化版本且 CLI 与服务默认版本必须一致")
	}
}

func TestFPKConfig(t *testing.T) {
	read := func(path string, dst any) {
		t.Helper()
		if err := json.Unmarshal(packageFile(t, "fpk/"+path), dst); err != nil {
			t.Fatal(path, err)
		}
	}
	var privilege struct{ Defaults map[string]string }
	read("config/privilege", &privilege)
	if privilege.Defaults["run-as"] != "package" {
		t.Fatal("必须使用应用用户")
	}
	var resource map[string]struct{ Shares []struct{ Name string } }
	read("config/resource", &resource)
	if s := resource["data-share"].Shares; len(s) == 0 || s[0].Name != "tg-fnos-dl" {
		t.Fatal("缺少默认共享目录")
	}
	var ui map[string]map[string]struct {
		Title, Icon, Type, Protocol, GatewayPrefix, GatewaySocket, URL string
		AllUsers                                                       *bool
		Control                                                        struct{ AccessPerm string }
	}
	read("app/ui/config", &ui)
	e := ui[".url"]["tg-fnos-dl.main"]
	if e.Title != "TG 视频下载器" || e.Icon != "images/icon_{0}.png" || e.Type != "iframe" || e.Protocol != "" || e.GatewayPrefix != "/app/tg-fnos-dl" || e.GatewaySocket != "app.sock" || e.URL != "/app/tg-fnos-dl/" || e.AllUsers == nil || *e.AllUsers || e.Control.AccessPerm != "readonly" {
		t.Fatalf("入口配置无效 %+v", e)
	}
	var wizard []struct {
		StepTitle string
		Items     []struct {
			Type, Field, Label string
			Rules              []struct {
				Required bool
				Message  string
			}
		}
	}
	read("wizard/install", &wizard)
	fields := map[string]string{"wizard_admin_password": "password", "wizard_proxy_url": "text"}
	for _, step := range wizard {
		if step.StepTitle == "" {
			t.Fatal("缺少向导标题")
		}
		for _, item := range step.Items {
			if item.Type == "tips" {
				continue
			}
			required := false
			for _, rule := range item.Rules {
				if rule.Message == "" {
					t.Fatal("缺少校验提示")
				}
				required = required || rule.Required
			}
			if item.Type == "" || fields[item.Field] != item.Type || item.Label == "" || required != (item.Type == "password") {
				t.Fatalf("向导字段不符合要求 %q", item.Field)
			}
			delete(fields, item.Field)
		}
	}
	if len(fields) != 0 {
		t.Fatalf("缺少向导字段 %v", fields)
	}
}

func TestFPKScripts(t *testing.T) {
	paths := []string{"scripts/build-fpk.sh", "fpk/cmd/main"}
	for _, phase := range []string{"install", "upgrade", "uninstall", "config"} {
		paths = append(paths, "fpk/cmd/"+phase+"_init", "fpk/cmd/"+phase+"_callback")
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			b := packageFile(t, path)
			if !bytes.HasPrefix(b, []byte("#!/bin/bash\n")) || bytes.ContainsRune(b, '\r') {
				t.Fatal("脚本必须使用 Bash 和 LF")
			}
		})
	}
}

func TestFPKInstallCallback(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if runtime.GOOS == "windows" {
		// Windows 的系统 bash 可能是没有安装发行版的 WSL 启动器。
		if git, e := exec.LookPath("git"); e == nil {
			bash = filepath.Join(filepath.Dir(git), "..", "bin", "bash.exe")
			_, err = os.Stat(bash)
		}
	}
	if err != nil {
		t.Skip("没有可用的 Bash")
	}
	root := t.TempDir()
	script := packageFile(t, "fpk/cmd/install_callback")
	run := func(pw, proxy string) error {
		t.Helper()
		t.Setenv("wizard_admin_password", pw)
		t.Setenv("wizard_proxy_url", proxy)
		t.Setenv("TRIM_TEMP_LOGFILE", "")
		cmd := exec.Command(bash, "-s")
		cmd.Dir = root
		cmd.Stdin = bytes.NewReader(append([]byte("export TRIM_PKGVAR=\"$PWD\"\n"), script...))
		out, err := cmd.CombinedOutput()
		if pw != "" && bytes.Contains(out, []byte(pw)) {
			t.Fatal("向导输入泄露到命令输出")
		}
		return err
	}
	pw := "引号\"},\"x\":\"\\\n\t\x01$(false)"
	proxy := "socks5://[::1]:1080"
	if err := run(pw, proxy); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{{"", ""}, {strings.Repeat("密", 25), ""}, {"strong", "http://u:p@host:80"}, {"strong", "http://host:65536"}} {
		if run(bad[0], bad[1]) == nil {
			t.Fatal("接受了无效的安装参数")
		}
	}
	// 用真实生产读取逻辑核验转义、文件权限、失败时保留旧值及一次性消费。
	cfg := config.Config{PkgVar: root, AppEnv: "production"}
	init, err := cfg.ConsumeInit(false)
	if err != nil || init == nil || init.AdminPassword != pw || init.ProxyURL != proxy {
		t.Fatal("安装参数未正确传递", err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("安装明文或临时文件残留", err)
	}
}

func TestFPKIcons(t *testing.T) {
	for path, size := range map[string]int{"ICON.PNG": 64, "ICON_256.PNG": 256, "app/ui/images/icon_64.png": 64, "app/ui/images/icon_256.png": 256} {
		t.Run(path, func(t *testing.T) {
			b := packageFile(t, "fpk/"+path)
			img, err := png.Decode(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds().Dx() != size || img.Bounds().Dy() != size || b[24] != 8 || b[25] != 6 {
				t.Fatalf("需要 %d×%d 的 8 位 RGBA PNG", size, size)
			}
		})
	}
}

func TestFPKLicenses(t *testing.T) {
	const dir = "fpk/THIRD_PARTY_LICENSES/"
	license := string(packageFile(t, dir+"tdl-LICENSE"))
	if !strings.Contains(license, "GNU AFFERO GENERAL PUBLIC LICENSE") || !strings.Contains(license, "Version 3, 19 November 2007") || !strings.Contains(license, "END OF TERMS AND CONDITIONS") {
		t.Fatal("缺少 AGPL v3 正文")
	}
	sbLicense := string(packageFile(t, dir+"sing-box-LICENSE"))
	for _, s := range []string{
		"Copyright (C) 2022 by nekohasekai",
		"GNU General Public License",
		"version 3 of the License",
		"no derivative work may use the name or imply association",
	} {
		if !strings.Contains(sbLicense, s) {
			t.Errorf("sing-box-LICENSE 缺少 %q", s)
		}
	}
	gpl := string(packageFile(t, dir+"GPL-3.0.txt"))
	if !strings.Contains(gpl, "GNU GENERAL PUBLIC LICENSE") || !strings.Contains(gpl, "Version 3, 29 June 2007") || !strings.Contains(gpl, "END OF TERMS AND CONDITIONS") {
		t.Fatal("缺少 GPL v3 正文")
	}
	notice := string(packageFile(t, dir+"NOTICE.txt"))
	for _, s := range []string{
		"GNU AGPL v3", "https://github.com/iyear/tdl/releases/tag/v0.20.4", "对应源码", "SHA-256",
		"be251adca3ff96c14fd0417f179e9ff119b8073ed3b3c0ac6fe43ec05ebbda77  tdl_Linux_64bit.tar.gz",
		"d51f9f5d018a5dde6e208dbf27f61439aec30fc61b349e1363af5a3a576ec357  tdl_Linux_arm64.tar.gz",
		"SagerNet/sing-box v1.14.11", "sing-box-LICENSE", "GPL-3.0.txt",
		"https://github.com/SagerNet/sing-box/releases/tag/v1.14.11",
		"4ee312005becc6cdb9315508f42238d2908eac62cde895d2000aa278ec7feeec  sing-box-1.14.11-linux-amd64.tar.gz",
		"ec4d676f4f92b6f75065eb9b8e5ea9a3f4181d0624ba1517b5bebd4409bf4182  sing-box-1.14.11-linux-arm64.tar.gz",
	} {
		if !strings.Contains(notice, s) {
			t.Errorf("公告缺少 %q", s)
		}
	}
}

func TestFPKMainExportsSingBoxBin(t *testing.T) {
	mainScript := string(packageFile(t, "fpk/cmd/main"))
	if !strings.Contains(mainScript, `SING_BOX_BIN="${TRIM_APPDEST}/bin/sing-box"`) {
		t.Fatal("fpk/cmd/main 必须导出 SING_BOX_BIN=\"${TRIM_APPDEST}/bin/sing-box\"")
	}
	bash, err := exec.LookPath("bash")
	if runtime.GOOS == "windows" {
		if git, e := exec.LookPath("git"); e == nil {
			bash = filepath.Join(filepath.Dir(git), "..", "bin", "bash.exe")
			_, err = os.Stat(bash)
		}
	}
	if err != nil {
		t.Skip("没有可用的 Bash")
	}
	// 使用最小化命令语法验证
	cmd := exec.Command(bash, "-n")
	cmd.Stdin = strings.NewReader(mainScript)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fpk/cmd/main 语法检查失败: %v\n%s", err, out)
	}
	if !strings.Contains(mainScript, `[[ -z ${SING_BOX_BIN:-} && -x "${TRIM_APPDEST}/bin/sing-box" ]]`) {
		t.Fatal("fpk/cmd/main 必须在文件存在且可执行且未外部覆写时导出 SING_BOX_BIN")
	}
}

func TestThirdPartyAssetsAndPythonScripts(t *testing.T) {
	raw := packageFile(t, "scripts/third_party_assets.json")
	var manifest map[string]struct {
		Version          string `json:"version"`
		Repository       string `json:"repository"`
		License          string `json:"license"`
		ReleaseURL       string `json:"release_url"`
		SourceArchiveURL string `json:"source_archive_url"`
		BinaryName       string `json:"binary_name"`
		Assets           map[string]struct {
			Filename      string `json:"filename"`
			URL           string `json:"url"`
			ArchiveMember string `json:"archive_member"`
			SHA256        string `json:"sha256"`
			ELFMachine    int    `json:"elf_machine"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("third_party_assets.json 解析失败: %v", err)
	}
	shaRe := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, comp := range []string{"tdl", "sing-box"} {
		item, ok := manifest[comp]
		if !ok {
			t.Fatalf("资产清单缺少组件 %s", comp)
		}
		if item.Version == "" || item.Repository == "" || item.BinaryName == "" || item.License == "" {
			t.Fatalf("组件 %s 基础字段不完整: %+v", comp, item)
		}
		for plat, wantMachine := range map[string]int{"linux-amd64": 62, "linux-arm64": 183} {
			asset, ok := item.Assets[plat]
			if !ok {
				t.Fatalf("组件 %s 缺少平台 %s", comp, plat)
			}
			if !strings.HasPrefix(asset.URL, "https://") || asset.Filename == "" || asset.ArchiveMember == "" {
				t.Fatalf("组件 %s/%s 字段不合法: %+v", comp, plat, asset)
			}
			if !shaRe.MatchString(asset.SHA256) {
				t.Fatalf("组件 %s/%s SHA-256 格式不合法: %q", comp, plat, asset.SHA256)
			}
			if asset.ELFMachine != wantMachine {
				t.Fatalf("组件 %s/%s elf_machine=%d, 期望 %d", comp, plat, asset.ELFMachine, wantMachine)
			}
		}
	}

	var py string
	for _, candidate := range []string{"python3", "python"} {
		if p, err := exec.LookPath(candidate); err == nil {
			py = p
			break
		}
	}
	if py == "" {
		t.Skip("没有可用的 Python")
	}
	root := filepath.Join("..", "..")
	cmd := exec.Command(py, "-m", "py_compile",
		filepath.Join(root, "scripts", "binary_assets.py"),
		filepath.Join(root, "scripts", "build_fpk.py"),
		filepath.Join(root, "scripts", "build_spk.py"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Python 脚本语法检查失败: %v\n%s", err, out)
	}
}
