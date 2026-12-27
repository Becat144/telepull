package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func cliEnv(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"APP_PLATFORM", "LISTEN_ADDR", "TRIM_LISTEN_ADDR", "TLS_CERT_FILE", "TLS_KEY_FILE", "TLS_AUTO_SELF_SIGNED", "TRIM_SERVICE_PORT", "TRIM_DATA_SHARE_PATHS", "MOCK_VIDEO_PATH", "VERIFY_TDL_PROXY", "ADMIN_PASSWORD", "ADMIN_PASSWORD_FILE", "INIT_PROXY_URL", "UMASK"} {
		t.Setenv(name, "")
	}
	root := t.TempDir()
	t.Setenv("TRIM_PKGVAR", root)
	t.Setenv("APP_ENV", "production")
	t.Setenv("ENGINE_MODE", "mock")
	t.Setenv("TDL_BIN", filepath.Join(root, "no-tdl"))
	return root
}

func TestRotateAndRedact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	w, err := openLog(path, 125)
	if err != nil {
		t.Fatal(err)
	}
	log := newLogger(w)
	for i := range 9 {
		log.Info(fmt.Sprint("记录", i), slog.String("password", "SENSITIVE"))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		name := path
		if i > 0 {
			name += fmt.Sprint(".", i)
		}
		b, err := os.ReadFile(name)
		if err != nil || bytes.Contains(b, []byte("SENSITIVE")) || !bytes.Contains(b, []byte(fmt.Sprint("记录", 8-i))) {
			t.Fatal(name, string(b), err)
		}
	}
	if _, err := os.Stat(path + ".6"); !os.IsNotExist(err) {
		t.Fatal("轮转超出保留份数")
	}
}

func TestHealthcheckCommand(t *testing.T) {
	cliEnv(t)
	// 设置不可达代理环境变量，验证 healthcheck 显式绕过 HTTP 代理直连 127.0.0.1
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1")

	var mode atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte(`{"version":"2.0.0","engine_mode":"mock","engine_ready":true}`))
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"starting"}`))
		case 2:
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			_, _ = w.Write([]byte(`not-json`))
		}
	})

	srv := httptest.NewServer(handler)
	defer srv.Close()
	port := strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	t.Setenv("TRIM_SERVICE_PORT", port)

	var out bytes.Buffer
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err != nil {
		t.Fatalf("HTTP healthcheck 应成功: %v", err)
	}
	if !strings.Contains(out.String(), "2.0.0") {
		t.Fatalf("healthcheck 输出缺少版本号: %q", out.String())
	}

	mode.Store(1)
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("HTTP 503 应返回明确状态码错误，实际: %v", err)
	}

	mode.Store(2)
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("缺少 version 字段应失败，实际: %v", err)
	}

	mode.Store(3)
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err == nil {
		t.Fatal("非法 JSON 响应应失败")
	}

	// 测试自签 TLS 回环探测
	mode.Store(0)
	tlsSrv := httptest.NewTLSServer(handler)
	defer tlsSrv.Close()
	tlsPort := strconv.Itoa(tlsSrv.Listener.Addr().(*net.TCPAddr).Port)
	t.Setenv("TRIM_SERVICE_PORT", tlsPort)
	t.Setenv("TLS_AUTO_SELF_SIGNED", "true")
	out.Reset()
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err != nil {
		t.Fatalf("自签 TLS healthcheck 应成功: %v", err)
	}

	// 关闭服务后连接被拒绝应返回错误
	tlsSrv.Close()
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err == nil {
		t.Fatal("端口关闭后 healthcheck 应失败")
	}

	// 非法端口与多余参数应拒绝
	t.Setenv("TRIM_SERVICE_PORT", "invalid")
	if err := run(context.Background(), []string{"healthcheck"}, nil, &out); err == nil {
		t.Fatal("非法端口应返回错误")
	}
	t.Setenv("TRIM_SERVICE_PORT", port)
	t.Setenv("TLS_AUTO_SELF_SIGNED", "false")
	if err := run(context.Background(), []string{"healthcheck", "--extra"}, nil, &out); err == nil {
		t.Fatal("多余参数应返回错误")
	}
}
