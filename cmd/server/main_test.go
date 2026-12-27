package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestVersionWithoutConfig(t *testing.T) {
	t.Setenv("TRIM_PKGVAR", "")
	var out bytes.Buffer
	if err := run(context.Background(), []string{"version"}, nil, &out); err != nil || !strings.Contains(out.String(), tdl.Version) || !strings.Contains(out.String(), "go1.") {
		t.Fatal(err, out.String())
	}
}

func TestServeInitTLSAndShutdown(t *testing.T) {
	root := cliEnv(t)
	t.Setenv("LISTEN_ADDR", "127.0.0.1")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	t.Setenv("TRIM_SERVICE_PORT", port)
	t.Setenv("TLS_AUTO_SELF_SIGNED", "true")
	path := filepath.Join(root, "init.json")
	if err = os.WriteFile(path, []byte(`{"admin_password":"test-setup","proxy_url":"socks5://127.0.0.1:1080"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, nil, nil, io.Discard) }()
	// 本次进程生成的自签证书不在系统信任链内，只探测回环地址。
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(12 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatal("服务提前退出", err)
		default:
		}
		res, e := client.Get("https://127.0.0.1:" + port + "/api/health")
		if e == nil {
			res.Body.Close()
			if res.TLS == nil || res.StatusCode != 200 {
				t.Fatal("HTTPS 不可用")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(e)
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("服务未优雅退出")
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("残留安装明文")
	}
	db, err := store.Open(filepath.Join(root, "db", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash, err := db.Setting("admin_password_hash")
	if err != nil || !auth.CheckPassword(hash.Value, "test-setup") {
		t.Fatal("初始化密码错误", err)
	}
	proxy, err := db.Setting("proxy_url")
	if err != nil || !proxy.Encrypted || strings.Contains(proxy.Value, "127.0.0.1") {
		t.Fatal("代理未加密", err)
	}
}

func TestProductionAndReset(t *testing.T) {
	root := cliEnv(t)
	t.Setenv("LISTEN_ADDR", "127.0.0.1")
	ctx := context.Background()
	if err := run(ctx, nil, nil, io.Discard); !errors.Is(err, config.ErrSetupRequired) {
		t.Fatal("生产模式未阻止无管理员启动", err)
	}
	for _, tc := range []struct {
		args        []string
		stdin, want string
	}{
		{nil, "sample one \r\n", "sample one "},
		{[]string{"--password", "sample two"}, "", "sample two"},
		{[]string{"sample three"}, "", "sample three"},
	} {
		var out bytes.Buffer
		if err := run(ctx, append([]string{"reset-password"}, tc.args...), strings.NewReader(tc.stdin), &out); err != nil || strings.Contains(out.String(), tc.want) {
			t.Fatal(err, out.String())
		}
		db, err := store.Open(filepath.Join(root, "db", "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		hash, err := db.Setting("admin_password_hash")
		db.Close()
		if err != nil || !auth.CheckPassword(hash.Value, tc.want) {
			t.Fatal("重置密码未写入", err)
		}
	}
	if err := run(ctx, []string{"reset-password"}, strings.NewReader(strings.Repeat("p", 73)), io.Discard); err == nil {
		t.Fatal("接受了超长密码")
	}
}

func TestResetPasswordRemovesSetupToken(t *testing.T) {
	root := cliEnv(t)
	tokenPath := filepath.Join(root, "setup.token")
	if err := os.WriteFile(tokenPath, []byte("stale-token"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(context.Background(), []string{"reset-password", "--password", "new-password"}, nil, &out); err != nil {
		t.Fatalf("重置密码失败: %v", err)
	}
	if _, err := os.Stat(tokenPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("重置密码后应清理 setup.token: %v", err)
	}
}
