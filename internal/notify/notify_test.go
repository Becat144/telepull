package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

func TestNotifyBatchTelegramWebhookAndRedaction(t *testing.T) {
	var mu sync.Mutex
	var tgTexts []string
	var feishuTexts []string
	var refreshCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/bot"):
			if txt, ok := body["text"].(string); ok {
				tgTexts = append(tgTexts, txt)
			}
		case r.URL.Path == "/feishu":
			if c, ok := body["content"].(map[string]any); ok {
				feishuTexts = append(feishuTexts, c["text"].(string))
			}
		case r.URL.Path == "/refresh":
			refreshCalls++
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	mgr := NewManager(func() string { return "" }, func(err error) {
		t.Errorf("unexpected notify error: %v", err)
	})
	defer mgr.Close()
	mgr.TelegramBase = srv.URL

	cfg := Config{
		Enabled:             true,
		TelegramEnabled:     true,
		TelegramBotToken:    "123456789:ABCDEF_secret_bot_token_12345",
		TelegramChatID:      "-100998877",
		TelegramUseProxy:    false,
		WebhookEnabled:      true,
		WebhookProvider:     "feishu",
		WebhookURL:          srv.URL + "/feishu",
		MediaRefreshEnabled: true,
		MediaRefreshURL:     srv.URL + "/refresh",
		BatchWindowSec:      1,
		Events:              []string{"completed", "disk_low"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	pub := cfg.PublicView()
	if pub.TelegramBotToken != "" || !pub.TelegramHasToken || pub.WebhookURL != "" || !pub.WebhookHasURL {
		t.Fatalf("PublicView leaked secrets: %+v", pub)
	}

	// 验证 URL 中 Bot Token 的脱敏
	redacted := redact.RedactString(`Post "` + srv.URL + `/bot123456789:ABCDEF_secret_bot_token_12345/sendMessage": EOF`)
	if strings.Contains(redacted, "ABCDEF_secret_bot_token") {
		t.Fatalf("Bot token leaked in error string: %s", redacted)
	}

	// 测试连通性推送
	if err := mgr.SendTest(context.Background(), cfg); err != nil {
		t.Fatalf("SendTest failed: %v", err)
	}

	// 测试批量汇总推送（2 条任务合并为 1 条推送 + 1 次媒体库回调）
	mgr.UpdateConfig(cfg)
	mgr.NotifyCompleted(CompletedItem{Title: "地球脉动", Channel: "BBC", Category: "纪录片", FinalPath: "/vol1/a.mp4", Size: 10 << 20})
	mgr.NotifyCompleted(CompletedItem{Title: "蓝色星球", Channel: "BBC", Category: "纪录片", FinalPath: "/vol1/b.mp4", Size: 20 << 20})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(tgTexts) >= 2 && len(feishuTexts) >= 2 && refreshCalls >= 2
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(tgTexts) != 2 || !strings.Contains(tgTexts[1], "已入库 2 个视频") || refreshCalls != 2 {
		t.Fatalf("batch notification mismatch: tg=%v feishu=%v refresh=%d", tgTexts, feishuTexts, refreshCalls)
	}
}

func TestUpdateConfigReceiverChangeDropsPendingBatch(t *testing.T) {
	mgr := NewManager(nil, nil)
	defer mgr.Close()
	old := Config{
		Enabled: true, TelegramEnabled: true, TelegramBotToken: "111111:old_token_aaaaaaaaaaaaaa",
		TelegramChatID: "100", BatchWindowSec: 3600, Events: []string{"completed"},
	}
	mgr.UpdateConfig(old)
	mgr.NotifyCompleted(CompletedItem{Title: "私密影片", Size: 1 << 20})
	mgr.mu.Lock()
	if len(mgr.pending) != 1 {
		mgr.mu.Unlock()
		t.Fatal("期望积累 1 条待汇总条目")
	}
	mgr.mu.Unlock()

	// 更换接收方：旧批次必须被丢弃且计时器停止
	next := old
	next.TelegramChatID = "-100999"
	mgr.UpdateConfig(next)
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	if len(mgr.pending) != 0 || mgr.flushTimer != nil {
		t.Fatalf("变更接收方后未清空待汇总批次: pending=%d timer=%v", len(mgr.pending), mgr.flushTimer != nil)
	}
}

type fakeProxyProvider struct {
	acquire func(context.Context) (*proxy.Lease, error)
}

func (f fakeProxyProvider) Acquire(ctx context.Context) (*proxy.Lease, error) {
	return f.acquire(ctx)
}

func TestNotifyProxyProviderFailClosedAndRelease(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	mgr := NewManager(nil, nil)
	defer mgr.Close()
	mgr.TelegramBase = srv.URL

	cfg := Config{
		Enabled:          true,
		TelegramEnabled:  true,
		TelegramBotToken: "123456:ABCDEF_secret_token_value",
		TelegramChatID:   "12345",
		TelegramUseProxy: true,
		Events:           []string{"completed"},
	}

	// 内置代理不可用时，必须直接失败，绝不回退直连
	mgr.SetProxyProvider(fakeProxyProvider{
		acquire: func(context.Context) (*proxy.Lease, error) {
			return nil, proxy.ErrProxyUnavailable
		},
	})
	if err := mgr.sendTelegram(context.Background(), cfg, "hi"); err == nil {
		t.Fatal("expected error when proxy provider unavailable")
	}
	if hits.Load() != 0 {
		t.Fatal("notify fell back to direct connection when proxy unavailable")
	}

	// 返回直连 Lease 时，必须调用一次 Release
	var released atomic.Int32
	mgr.SetProxyProvider(fakeProxyProvider{
		acquire: func(context.Context) (*proxy.Lease, error) {
			return &proxy.Lease{
				URL:     "",
				Mode:    proxy.ModeDirect,
				Release: func() { released.Add(1) },
			}, nil
		},
	})
	if err := mgr.sendTelegram(context.Background(), cfg, "hi"); err != nil {
		t.Fatalf("unexpected sendTelegram error: %v", err)
	}
	if released.Load() != 1 || hits.Load() != 1 {
		t.Fatalf("expected 1 hit and 1 release, got hits=%d released=%d", hits.Load(), released.Load())
	}
}
