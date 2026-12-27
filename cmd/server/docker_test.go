package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func findPOSIXBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if runtime.GOOS == "windows" {
		// Windows 的系统 bash 可能是没有安装发行版的 WSL 启动器，优先复用 Git Bash。
		if git, e := exec.LookPath("git"); e == nil {
			bash = filepath.Join(filepath.Dir(git), "..", "bin", "bash.exe")
			_, err = os.Stat(bash)
		}
	}
	if err != nil {
		t.Skip("没有可用的 Bash")
	}
	return bash
}

func TestDockerfileAndGitAttributes(t *testing.T) {
	for _, rel := range []string{"Dockerfile", ".dockerignore", ".gitattributes", "docker/entrypoint.sh"} {
		b := packageFile(t, rel)
		if bytes.ContainsRune(b, '\r') {
			t.Fatalf("%s 必须使用纯 LF 换行符，不能包含 CR (\\r)", rel)
		}
	}

	gitAttr := string(packageFile(t, ".gitattributes"))
	for _, rule := range []string{"*.sh text eol=lf", "Dockerfile text eol=lf"} {
		if !strings.Contains(gitAttr, rule) {
			t.Fatalf(".gitattributes 缺少规则 %q", rule)
		}
	}

	dockerfile := string(packageFile(t, "Dockerfile"))
	for _, stage := range []string{
		`(?m)^FROM\s+.+\s+AS\s+web-builder$`,
		`(?m)^FROM\s+.+\s+AS\s+go-builder$`,
		`(?m)^FROM\s+.+\s+AS\s+assets-fetcher$`,
		`(?m)^FROM\s+.+\s+AS\s+runtime-base$`,
		`(?m)^FROM\s+runtime-base\s+AS\s+lite$`,
		`(?m)^FROM\s+runtime-base\s+AS\s+full$`,
	} {
		if !regexp.MustCompile(stage).MatchString(dockerfile) {
			t.Fatalf("Dockerfile 缺少预期构建阶段正则: %s", stage)
		}
	}

	// 验证最后一个构建阶段必须是默认目标 full
	matches := regexp.MustCompile(`(?m)^FROM\s+\S+(?:\s+\S+)*\s+AS\s+([A-Za-z0-9_-]+)$`).FindAllStringSubmatch(dockerfile, -1)
	if len(matches) == 0 || matches[len(matches)-1][1] != "full" {
		t.Fatalf("Dockerfile 默认最终 target 必须为 full，实际阶段序列: %v", matches)
	}

	for _, mustContain := range []string{
		"HEALTHCHECK",
		`"/usr/local/bin/tg-fnos-dl", "healthcheck"`,
		`ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/docker-entrypoint.sh"]`,
		"APP_PLATFORM=docker",
		"scripts/binary_assets.py",
		"SING_BOX_BIN=/usr/local/bin/sing-box",
	} {
		if !strings.Contains(dockerfile, mustContain) {
			t.Errorf("Dockerfile 缺少关键指令 %q", mustContain)
		}
	}
}

func TestDockerEntrypointScript(t *testing.T) {
	raw := packageFile(t, "docker/entrypoint.sh")
	if !bytes.HasPrefix(raw, []byte("#!/bin/bash\n")) {
		t.Fatal("docker/entrypoint.sh 必须以 #!/bin/bash\\n 开头")
	}
	if bytes.ContainsRune(raw, '\r') {
		t.Fatal("docker/entrypoint.sh 包含 CRLF (\\r)")
	}
	script := string(raw)
	for _, token := range []string{"PUID", "PGID", "UMASK", "TZ", "telepull-volume state", "telepull-volume media", "gosu", "find -P"} {
		if !strings.Contains(script, token) {
			t.Errorf("docker/entrypoint.sh 缺少关键逻辑标识 %q", token)
		}
	}
	volume := string(packageFile(t, "cmd/volume/main_linux.go"))
	for _, token := range []string{"unix.O_NOFOLLOW", "unix.Openat(", "unix.Fchmod(fd, 0700)", "unix.Fchown("} {
		if !strings.Contains(volume, token) {
			t.Errorf("挂载初始化程序缺少安全检查 %q", token)
		}
	}
	// 严禁对下载目录或任何挂载卷执行危险的递归 chown -R
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "chown -R") || strings.Contains(trimmed, "chown -hR") {
			t.Fatalf("docker/entrypoint.sh 不应包含递归 chown: %s", trimmed)
		}
	}

	bash := findPOSIXBash(t)
	entrypointPath := filepath.Join("..", "..", "docker", "entrypoint.sh")
	cmd := exec.Command(bash, "-n", entrypointPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("bash -n docker/entrypoint.sh 语法检查失败: %v\n%s", err, out)
	}
}
