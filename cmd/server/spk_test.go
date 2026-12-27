package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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

func TestSPKInfo(t *testing.T) {
	b := packageFile(t, "spk/INFO")
	if bytes.ContainsRune(b, '\r') {
		t.Fatal("spk/INFO 必须使用 LF 换行符")
	}
	values := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || k == "" || values[k] != "" || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
			t.Fatalf("INFO 字段格式不合法: %q", line)
		}
		values[k] = v[1 : len(v)-1]
	}
	if !regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)-\d+$`).MatchString(values["version"]) {
		t.Fatalf("spk INFO version 必须为带构建号的语义化版本: %q", values["version"])
	}
	for k, want := range map[string]string{
		"package":     "tg-syno-dl",
		"displayname": "TG 视频下载器",
		"os_min_ver":  "7.0-40000",
		"dsmuidir":    "ui",
		"dsmappname":  "SYNO.SDS._ThirdParty.App.tg_syno_dl",
		"adminport":   "18880",
		"ctl_stop":    "yes",
		"startable":   "yes",
		"thirdparty":  "yes",
	} {
		if values[k] != want {
			t.Errorf("INFO %s = %q, 期望 %q", k, values[k], want)
		}
	}
	if server.Version != version {
		t.Fatal("服务版本号不一致")
	}
}

func TestSPKConfigAndWizard(t *testing.T) {
	readJSON := func(rel string, dst any) {
		t.Helper()
		raw := packageFile(t, "spk/"+rel)
		if bytes.ContainsRune(raw, '\r') {
			t.Fatalf("spk/%s 必须使用 LF", rel)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatalf("spk/%s JSON 无效: %v", rel, err)
		}
	}

	var priv struct {
		Defaults  map[string]string `json:"defaults"`
		Username  string            `json:"username"`
		Groupname string            `json:"groupname"`
	}
	readJSON("conf/privilege", &priv)
	if priv.Defaults["run-as"] != "package" || priv.Username != "sc-tg-syno-dl" || priv.Groupname != "sc-tg-syno-dl" {
		t.Fatalf("DSM 7 privilege 配置异常: %+v", priv)
	}

	var res struct {
		DataShare struct {
			Shares []struct {
				Name       string              `json:"name"`
				Permission map[string][]string `json:"permission"`
			} `json:"shares"`
		} `json:"data-share"`
		PortConfig struct {
			ProtocolFile string `json:"protocol-file"`
		} `json:"port-config"`
	}
	readJSON("conf/resource", &res)
	if len(res.DataShare.Shares) != 1 || res.DataShare.Shares[0].Name != "{{wizard_download_share}}" {
		t.Fatalf("data-share 共享目录占位异常: %+v", res.DataShare)
	}
	rw := res.DataShare.Shares[0].Permission["rw"]
	if len(rw) != 1 || rw[0] != "sc-tg-syno-dl" {
		t.Fatalf("data-share 读写授权用户异常: %v", rw)
	}
	if res.PortConfig.ProtocolFile != "conf/tg-syno-dl.sc" {
		t.Fatalf("port-config 协议文件路径异常: %s", res.PortConfig.ProtocolFile)
	}

	sc := packageFile(t, "spk/conf/tg-syno-dl.sc")
	if bytes.ContainsRune(sc, '\r') || !bytes.Contains(sc, []byte(`dst.ports="18880/tcp"`)) {
		t.Fatal("防火墙 .sc 文件必须为 LF 且声明 18880/tcp")
	}

	var ui map[string]map[string]struct {
		Type     string `json:"type"`
		AllUsers *bool  `json:"allUsers"`
		Title    string `json:"title"`
		Icon     string `json:"icon"`
		Protocol string `json:"protocol"`
		Port     string `json:"port"`
		URL      string `json:"url"`
	}
	readJSON("app/ui/config", &ui)
	entry := ui[".url"]["SYNO.SDS._ThirdParty.App.tg_syno_dl"]
	if entry.Type != "url" || entry.AllUsers == nil || *entry.AllUsers || entry.Title != "TG 视频下载器" ||
		entry.Icon != "images/icon_{0}.png" || entry.Protocol != "http" || entry.Port != "18880" || entry.URL != "/" {
		t.Fatalf("群晖桌面入口配置异常: %+v", entry)
	}

	var wizard []struct {
		StepTitle string `json:"step_title"`
		Items     []struct {
			Type     string `json:"type"`
			Desc     string `json:"desc"`
			Subitems []struct {
				Key          string `json:"key"`
				Desc         string `json:"desc"`
				DefaultValue string `json:"defaultValue"`
				Validator    struct {
					AllowBlank *bool `json:"allowBlank"`
				} `json:"validator"`
			} `json:"subitems"`
		} `json:"items"`
	}
	readJSON("WIZARD_UIFILES/install_uifile", &wizard)
	if len(wizard) != 1 || wizard[0].StepTitle == "" {
		t.Fatal("向导步骤定义异常")
	}
	wantKeys := map[string]bool{
		"wizard_admin_password": false,
		"wizard_download_share": false,
		"wizard_proxy_url":      true,
	}
	for _, item := range wizard[0].Items {
		if len(item.Subitems) != 1 {
			t.Fatalf("向导项 subitems 数量异常: %+v", item)
		}
		sub := item.Subitems[0]
		allowBlank, ok := wantKeys[sub.Key]
		if !ok {
			t.Fatalf("未知向导键: %s", sub.Key)
		}
		if sub.Validator.AllowBlank == nil || *sub.Validator.AllowBlank != allowBlank {
			t.Fatalf("向导键 %s allowBlank 配置错误", sub.Key)
		}
		delete(wantKeys, sub.Key)
	}
	if len(wantKeys) != 0 {
		t.Fatalf("缺少向导字段: %v", wantKeys)
	}
}

func TestSPKScripts(t *testing.T) {
	bash, bashErr := exec.LookPath("bash")
	if runtime.GOOS == "windows" {
		if git, e := exec.LookPath("git"); e == nil {
			bash = filepath.Join(filepath.Dir(git), "..", "bin", "bash.exe")
			_, bashErr = os.Stat(bash)
		}
	}
	paths := []string{
		"scripts/build-spk.sh",
		"spk/scripts/preinst",
		"spk/scripts/postinst",
		"spk/scripts/preuninst",
		"spk/scripts/postuninst",
		"spk/scripts/preupgrade",
		"spk/scripts/postupgrade",
		"spk/scripts/start-stop-status",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			b := packageFile(t, path)
			if !bytes.HasPrefix(b, []byte("#!/bin/bash\n")) || bytes.ContainsRune(b, '\r') {
				t.Fatalf("%s 必须使用 #!/bin/bash 且为 LF 换行", path)
			}
			if bashErr == nil {
				cmd := exec.Command(bash, "-n")
				cmd.Stdin = bytes.NewReader(b)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s Bash 语法检查失败: %v\n%s", path, err, out)
				}
			}
		})
	}
}

func TestSPKInstallWizardFlow(t *testing.T) {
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

	pkgvar := t.TempDir()
	preinst := packageFile(t, "spk/scripts/preinst")
	postinst := packageFile(t, "spk/scripts/postinst")

	runPhase := func(script []byte, status, pw, share, proxy string) error {
		t.Helper()
		t.Setenv("SYNOPKG_PKG_STATUS", status)
		t.Setenv("wizard_admin_password", pw)
		t.Setenv("wizard_download_share", share)
		t.Setenv("wizard_proxy_url", proxy)
		t.Setenv("SYNOPKG_TEMP_LOGFILE", "")
		cmd := exec.Command(bash, "-s")
		cmd.Dir = pkgvar
		cmd.Stdin = bytes.NewReader(append([]byte("export SYNOPKG_PKGVAR=\"$PWD\"\n"), script...))
		out, err := cmd.CombinedOutput()
		if pw != "" && bytes.Contains(out, []byte(pw)) {
			t.Fatal("安装向导密码泄露到标准输出或错误输出")
		}
		return err
	}

	for _, bad := range [][3]string{
		{"", "tg-downloads", ""},
		{strings.Repeat("密", 25), "tg-downloads", ""},
		{"strongPass123", "../escape", ""},
		{"strongPass123", "homes", ""},
		{"strongPass123", "tg-downloads", "http://user:pass@127.0.0.1:8080"},
		{"strongPass123", "tg-downloads", "socks5://127.0.0.1:70000"},
	} {
		if runPhase(preinst, "INSTALL", bad[0], bad[1], bad[2]) == nil {
			t.Fatalf("preinst 应当拒绝非法参数: %v", bad)
		}
	}

	pw := "群晖密码\"},\"x\":\"\\\n\t\x01$(false)"
	proxy := "socks5://192.168.1.10:1080"
	if err := runPhase(preinst, "INSTALL", pw, "tg-downloads", proxy); err != nil {
		t.Fatalf("preinst 拒绝了合法输入: %v", err)
	}
	if err := runPhase(postinst, "INSTALL", pw, "tg-downloads", proxy); err != nil {
		t.Fatalf("postinst 执行失败: %v", err)
	}

	stateDir := filepath.Join(pkgvar, "state")
	shareBytes, err := os.ReadFile(filepath.Join(stateDir, "default_share"))
	if err != nil || strings.TrimSpace(string(shareBytes)) != "tg-downloads" {
		t.Fatalf("default_share 未正确写入: %v %q", err, string(shareBytes))
	}

	cfg := config.Config{PkgVar: stateDir, AppEnv: "production"}
	init, err := cfg.ConsumeInit(false)
	if err != nil || init == nil || init.AdminPassword != pw || init.ProxyURL != proxy {
		t.Fatalf("ConsumeInit 解析群晖向导参数失败: %v %+v", err, init)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "init.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("init.json 消费后必须立即销毁")
	}

	// 验证套件中心升级（UPGRADE 阶段无向导密码输入）不会报错且保留原共享目录配置。
	if err := runPhase(preinst, "UPGRADE", "", "", ""); err != nil {
		t.Fatalf("UPGRADE 阶段 preinst 不应要求重新输入密码: %v", err)
	}
	if err := runPhase(postinst, "UPGRADE", "", "", ""); err != nil {
		t.Fatalf("UPGRADE 阶段 postinst 执行失败: %v", err)
	}

	// 验证 start-stop-status 的群晖共享文件夹发现与系统隐藏目录（@appstore、#recycle、homes）过滤逻辑。
	volRoot := t.TempDir()
	for _, rel := range []string{
		"volume1/@appstore",
		"volume1/@appdata",
		"volume1/#recycle",
		"volume1/homes",
		"volume1/video",
		"volume1/tg-downloads",
		"volume2/media",
	} {
		if err := os.MkdirAll(filepath.Join(volRoot, rel), 0755); err != nil {
			t.Fatal(err)
		}
	}
	sss := string(packageFile(t, "spk/scripts/start-stop-status"))
	idx := strings.Index(sss, "case ${1:-} in")
	if idx <= 0 {
		t.Fatal("未找到 start-stop-status 入口分支")
	}
	probeScript := "export SYNOPKG_PKGVAR=\"$PWD\" SYNOPKG_PKGDEST=\"$PWD\" SYNO_VOLUME_ROOT=\"$(cd \"$WIN_VOL_ROOT\" && pwd)\"\n" + sss[:idx] + "\ndiscover_shares\n"
	cmd := exec.Command(bash, "-s")
	cmd.Dir = pkgvar
	cmd.Env = append(os.Environ(), "WIN_VOL_ROOT="+volRoot)
	cmd.Stdin = strings.NewReader(probeScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("discover_shares 执行失败: %v\n%s", err, out)
	}
	parts := strings.Split(strings.TrimSpace(string(out)), ":")
	if len(parts) != 3 || !strings.HasSuffix(parts[0], "/volume1/tg-downloads") {
		t.Fatalf("默认共享目录必须在首位且仅包含 3 个合法共享目录，实际输出: %q", string(out))
	}
	for _, forbidden := range []string{"@appstore", "@appdata", "#recycle", "homes"} {
		if strings.Contains(string(out), forbidden) {
			t.Fatalf("不应暴露群晖系统目录 %s: %q", forbidden, string(out))
		}
	}
}

func TestBuiltSPKArchivesIfPresent(t *testing.T) {
	for _, arch := range []string{"x86_64", "arm64"} {
		spkPath := filepath.Join("..", "..", "dist", "tg-syno-dl-"+version+"-"+arch+".spk")
		if _, err := os.Stat(spkPath); errors.Is(err, os.ErrNotExist) {
			continue
		}
		t.Run(arch, func(t *testing.T) {
			f, err := os.Open(spkPath)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()

			tr := tar.NewReader(f)
			first, err := tr.Next()
			if err != nil || first.Name != "INFO" {
				t.Fatalf(".spk 首个条目必须是 INFO，实际为 %v %v", first, err)
			}
			infoBytes, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			infoText := string(infoBytes)

			var pkgMD5 string
			seen := map[string]int64{"INFO": first.Mode & 0o777}
			for {
				hdr, err := tr.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(hdr.Name, "PaxHeader") {
					t.Fatalf("发现非法 PAX 扩展头: %s", hdr.Name)
				}
				seen[hdr.Name] = hdr.Mode & 0o777
				if hdr.Name == "package.tgz" {
					rawPkg, err := io.ReadAll(tr)
					if err != nil {
						t.Fatal(err)
					}
					sum := md5.Sum(rawPkg)
					pkgMD5 = hex.EncodeToString(sum[:])

					gz, err := gzip.NewReader(bytes.NewReader(rawPkg))
					if err != nil {
						t.Fatal(err)
					}
					inner := tar.NewReader(gz)
					innerSeen := map[string]int64{}
					for {
						ih, err := inner.Next()
						if errors.Is(err, io.EOF) {
							break
						}
						if err != nil {
							t.Fatal(err)
						}
						innerSeen[ih.Name] = ih.Mode & 0o777
					}
					_ = gz.Close()
					for _, bin := range []string{"bin/tg-fnos-dl", "bin/tdl"} {
						if innerSeen[bin] != 0o755 {
							t.Fatalf("%s 权限必须为 0755，实际为 %o", bin, innerSeen[bin])
						}
					}
					for _, asset := range []string{
						"conf/tg-syno-dl.sc",
						"ui/config",
						"ui/images/icon_72.png",
						"ui/images/icon_256.png",
						"THIRD_PARTY_LICENSES/NOTICE.txt",
						"THIRD_PARTY_LICENSES/tdl-LICENSE",
					} {
						if _, ok := innerSeen[asset]; !ok {
							t.Fatalf("package.tgz 缺少文件 %s", asset)
						}
					}
					if mode, ok := innerSeen["bin/sing-box"]; ok {
						if mode != 0o755 {
							t.Fatalf("bin/sing-box 权限必须为 0755，实际为 %o", mode)
						}
						for _, lic := range []string{
							"THIRD_PARTY_LICENSES/sing-box-LICENSE",
							"THIRD_PARTY_LICENSES/GPL-3.0.txt",
							"THIRD_PARTY_LICENSES/tg-fnos-dl-LICENSE",
						} {
							if _, ok := innerSeen[lic]; !ok {
								t.Fatalf("包含 bin/sing-box 的 package.tgz 缺少许可文件 %s", lic)
							}
						}
					}
				}
			}
			if pkgMD5 == "" || !strings.Contains(infoText, `checksum="`+pkgMD5+`"`) {
				t.Fatalf("INFO checksum 校验不匹配: %s", pkgMD5)
			}
			for _, script := range []string{"scripts/preinst", "scripts/postinst", "scripts/start-stop-status"} {
				if seen[script] != 0o755 {
					t.Fatalf("%s 权限必须为 0755，实际为 %o", script, seen[script])
				}
			}
		})
	}
}

func TestSPKLicensesAndSingBoxEnv(t *testing.T) {
	lic := string(packageFile(t, "spk/LICENSE"))
	for _, want := range []string{
		"iyear/tdl v0.20.4",
		"SagerNet/sing-box v1.14.11",
		"sing-box-LICENSE",
		"GPL-3.0.txt",
		"NOTICE.txt",
	} {
		if !strings.Contains(lic, want) {
			t.Errorf("spk/LICENSE 缺少 %q", want)
		}
	}

	sss := string(packageFile(t, "spk/scripts/start-stop-status"))
	if !strings.Contains(sss, `SING_BOX_BIN="${SYNOPKG_PKGDEST:-$pkgdest}/bin/sing-box"`) {
		t.Fatal("start-stop-status 必须按条件导出 SING_BOX_BIN")
	}
	if !strings.Contains(sss, `stop_orphan_singbox`) {
		t.Fatal("start-stop-status stop() 应包含孤儿 sing-box 子进程清理")
	}
}
