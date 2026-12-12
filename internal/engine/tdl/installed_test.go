package tdl

import (
	"context"
	"os"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
)

// 可选的离线发行版冒烟测试，不访问管理员的 HOME 或现有 Telegram 会话。
func TestInstalledVersion(t *testing.T) {
	bin := os.Getenv("TG_TEST_TDL_BIN")
	if bin == "" {
		return
	}
	a, err := New(config.Config{PkgVar: t.TempDir(), TDLBin: bin}, "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := a.Version(context.Background())
	if err != nil || v != Version {
		t.Fatal(v, err)
	}
	t.Log("已验证发行版", v)
}
