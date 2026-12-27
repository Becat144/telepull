package server

import (
	"os"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

func TestDockerSetupTokenLifecycle(t *testing.T) {
	t.Setenv("APP_PLATFORM", config.PlatformDocker)
	f := newFixture(t, "production")
	token, err := readExistingSetupToken(f.setupTokenPath())
	if err != nil || !validSetupToken(token) {
		t.Fatal("未生成有效令牌", err)
	}
	status := f.request("GET", "auth/status", "", 200)
	if !strings.Contains(status, `"setup_token_required":true`) || strings.Contains(status, token) {
		t.Fatal("初始化状态错误或泄露令牌")
	}
	f.request("POST", "auth/setup", creds, 403)
	body := func(value string) string { return strings.TrimSuffix(creds, "}") + `,"setup_token":"` + value + `"}` }
	f.request("POST", "auth/setup", body("wrong"), 403)
	f.request("POST", "auth/setup", body(token), 200)
	if _, err := os.Stat(f.setupTokenPath()); !os.IsNotExist(err) || f.verifySetupToken(token) {
		t.Fatal("初始化后令牌仍有效")
	}
	f.request("POST", "auth/setup", body(token), 403)
	f.login()
}
