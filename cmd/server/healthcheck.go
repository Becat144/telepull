package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const healthcheckTimeout = 3 * time.Second

func healthcheckUseTLS() bool {
	if strings.TrimSpace(os.Getenv("TLS_CERT_FILE")) != "" || strings.TrimSpace(os.Getenv("TLS_KEY_FILE")) != "" {
		return true
	}
	auto, err := strconv.ParseBool(strings.TrimSpace(os.Getenv("TLS_AUTO_SELF_SIGNED")))
	return err == nil && auto
}

func healthcheckProbeHost() string {
	raw := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("TRIM_LISTEN_ADDR"))
	}
	switch raw {
	case "", "0.0.0.0", "*":
		return "127.0.0.1"
	case "::":
		return "::1"
	default:
		return raw
	}
}

func runHealthcheck(ctx context.Context, out io.Writer) error {
	rawPort := strings.TrimSpace(os.Getenv("TRIM_SERVICE_PORT"))
	if rawPort == "" {
		rawPort = "18880"
	}
	port, err := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || port == 0 {
		return fmt.Errorf("健康检查失败: TRIM_SERVICE_PORT 端口无效 (%q)", rawPort)
	}

	probeCtx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()

	// 显式置空 Proxy 防止容器内 HTTP_PROXY/ALL_PROXY 劫持本机回环健康探针；
	// 仅针对硬编码 127.0.0.1 回环地址跳过自签 TLS 证书链校验。
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: (&net.Dialer{
			Timeout: healthcheckTimeout,
		}).DialContext,
		TLSHandshakeTimeout: healthcheckTimeout,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
		},
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   healthcheckTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	hostPort := net.JoinHostPort(healthcheckProbeHost(), strconv.FormatUint(port, 10))
	useTLS := healthcheckUseTLS()
	scheme := "http"
	if useTLS {
		scheme = "https"
	}

	status, body, err := doHealthRequest(probeCtx, client, scheme+"://"+hostPort+"/api/health")
	if err == nil && !useTLS && status == http.StatusBadRequest && strings.Contains(string(body), "HTTPS server") {
		status, body, err = doHealthRequest(probeCtx, client, "https://"+hostPort+"/api/health")
	}
	if err != nil {
		return fmt.Errorf("健康检查请求失败 (%s): %w", hostPort, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("健康检查失败: HTTP %d", status)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return fmt.Errorf("健康检查失败: 响应不是合法 JSON: %w", err)
	}
	ver, ok := payload["version"].(string)
	if !ok || strings.TrimSpace(ver) == "" {
		return errors.New("健康检查失败: 响应缺少有效的 version 字段")
	}
	if out != nil {
		_, _ = fmt.Fprintf(out, "ok %s\n", strings.TrimSpace(ver))
	}
	return nil
}

func doHealthRequest(ctx context.Context, client *http.Client, targetURL string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}
