// Package notify 提供下载完成汇总、异常告警推送及飞牛影视/媒体库刷新回调。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

type Config struct {
	Enabled             bool     `json:"enabled"`
	TelegramEnabled     bool     `json:"telegram_enabled"`
	TelegramBotToken    string   `json:"telegram_bot_token,omitempty"`
	TelegramHasToken    bool     `json:"telegram_has_token,omitempty"`
	TelegramChatID      string   `json:"telegram_chat_id"`
	TelegramUseProxy    bool     `json:"telegram_use_proxy"`
	WebhookEnabled      bool     `json:"webhook_enabled"`
	WebhookProvider     string   `json:"webhook_provider"`
	WebhookURL          string   `json:"webhook_url,omitempty"`
	WebhookHasURL       bool     `json:"webhook_has_url,omitempty"`
	MediaRefreshEnabled bool     `json:"media_refresh_enabled"`
	MediaRefreshURL     string   `json:"media_refresh_url,omitempty"`
	MediaRefreshHasURL  bool     `json:"media_refresh_has_url,omitempty"`
	BatchWindowSec      int      `json:"batch_window_sec"`
	Events              []string `json:"events"`
}

func DefaultConfig() Config {
	return Config{
		Enabled:          false,
		TelegramUseProxy: true,
		WebhookProvider:  "generic",
		BatchWindowSec:   60,
		Events:           []string{"completed", "failed", "disk_low", "auth_expired", "flood_wait"},
	}
}

func (c Config) Normalize() Config {
	out := c
	out.TelegramBotToken = strings.TrimSpace(out.TelegramBotToken)
	out.TelegramChatID = strings.TrimSpace(out.TelegramChatID)
	out.WebhookProvider = strings.TrimSpace(out.WebhookProvider)
	if out.WebhookProvider == "" {
		out.WebhookProvider = "generic"
	}
	out.WebhookURL = strings.TrimSpace(out.WebhookURL)
	out.MediaRefreshURL = strings.TrimSpace(out.MediaRefreshURL)
	if out.BatchWindowSec < 0 {
		out.BatchWindowSec = 0
	}
	if out.BatchWindowSec > 3600 {
		out.BatchWindowSec = 3600
	}
	if out.Events == nil {
		out.Events = []string{"completed", "failed", "disk_low", "auth_expired", "flood_wait"}
	}
	return out
}

func (c Config) Validate() error {
	norm := c.Normalize()
	switch norm.WebhookProvider {
	case "generic", "feishu", "wecom", "bark":
	default:
		return errors.New("Webhook 类型无效，仅支持 generic、feishu、wecom 或 bark")
	}
	if norm.TelegramEnabled {
		if norm.TelegramBotToken == "" || norm.TelegramChatID == "" {
			return errors.New("启用 Telegram Bot 通知时须填写 Bot Token 与目标 Chat ID")
		}
	}
	if norm.WebhookEnabled {
		if err := validateHTTPURL(norm.WebhookURL); err != nil {
			return fmt.Errorf("Webhook 地址无效: %w", err)
		}
	}
	if norm.MediaRefreshEnabled {
		if err := validateHTTPURL(norm.MediaRefreshURL); err != nil {
			return fmt.Errorf("媒体库刷新回调地址无效: %w", err)
		}
	}
	for _, ev := range norm.Events {
		switch ev {
		case "completed", "failed", "disk_low", "auth_expired", "flood_wait":
		default:
			return fmt.Errorf("未知通知事件类型 %q", ev)
		}
	}
	return nil
}

func validateHTTPURL(raw string) error {
	if raw == "" {
		return errors.New("地址不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("仅支持 http 或 https 完整地址")
	}
	return nil
}

func (c Config) PublicView() Config {
	out := c.Normalize()
	out.TelegramHasToken = out.TelegramBotToken != ""
	out.TelegramBotToken = ""
	out.WebhookHasURL = out.WebhookURL != ""
	out.WebhookURL = ""
	out.MediaRefreshHasURL = out.MediaRefreshURL != ""
	out.MediaRefreshURL = ""
	return out
}

func (c Config) MergeSecrets(prev Config, keepSecrets bool) Config {
	out := c.Normalize()
	if keepSecrets {
		if out.TelegramBotToken == "" {
			out.TelegramBotToken = prev.TelegramBotToken
		}
		if out.WebhookURL == "" {
			out.WebhookURL = prev.WebhookURL
		}
		if out.MediaRefreshURL == "" {
			out.MediaRefreshURL = prev.MediaRefreshURL
		}
	}
	return out
}

type CompletedItem struct {
	Title     string
	Channel   string
	Category  string
	FinalPath string
	Size      int64
}

type Manager struct {
	mu               sync.Mutex
	cfg              Config
	proxyProvider    func() string
	provider         proxy.Provider
	onError          func(error)
	TelegramBase     string // 测试可覆写，默认 https://api.telegram.org
	SkipMediaRefresh bool   // 启用持久化刷新队列时由服务端统一调度 media_refresh_jobs
	pending          []CompletedItem
	flushTimer       *time.Timer
	cooldowns        map[string]time.Time
	closed           bool
}

// TriggerMediaRefresh 暴露媒体库刷新回调供持久化队列 worker 调用。
func (m *Manager) TriggerMediaRefresh(ctx context.Context, rawURL string, items []CompletedItem) error {
	return m.triggerMediaRefresh(ctx, rawURL, items)
}

// SetProxyProvider 注入运行时代理提供器（Acquire + Release）。
// 注入后在 TelegramUseProxy=true 时优先使用 Provider，不可用时直接返回错误，绝不回退直连。
func (m *Manager) SetProxyProvider(p proxy.Provider) {
	m.mu.Lock()
	m.provider = p
	m.mu.Unlock()
}

func NewManager(proxyProvider func() string, onError func(error)) *Manager {
	return &Manager{
		cfg:           DefaultConfig(),
		proxyProvider: proxyProvider,
		onError:       onError,
		TelegramBase:  "https://api.telegram.org",
		cooldowns:     make(map[string]time.Time),
	}
}

func (m *Manager) UpdateConfig(c Config) {
	m.mu.Lock()
	next := c.Normalize()
	prev := m.cfg
	// 接收方或渠道开关变化时，旧配置期间积累的待汇总批次不得发往新接收方。
	if next.TelegramEnabled != prev.TelegramEnabled || next.TelegramBotToken != prev.TelegramBotToken ||
		next.TelegramChatID != prev.TelegramChatID || next.WebhookEnabled != prev.WebhookEnabled ||
		next.WebhookURL != prev.WebhookURL {
		if m.flushTimer != nil {
			m.flushTimer.Stop()
			m.flushTimer = nil
		}
		m.pending = nil
	}
	m.cfg = next
	m.mu.Unlock()
}

func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	if m.flushTimer != nil {
		m.flushTimer.Stop()
		m.flushTimer = nil
	}
	m.pending = nil
	m.mu.Unlock()
}

func (m *Manager) hasEvent(cfg Config, event string) bool {
	return cfg.Enabled && slices.Contains(cfg.Events, event)
}

func (m *Manager) NotifyCompleted(item CompletedItem) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	cfg := m.cfg
	wantPush := m.hasEvent(cfg, "completed") && (cfg.TelegramEnabled || cfg.WebhookEnabled)
	wantMedia := !m.SkipMediaRefresh && cfg.MediaRefreshEnabled && cfg.MediaRefreshURL != ""
	if !wantPush && !wantMedia {
		m.mu.Unlock()
		return
	}
	if cfg.BatchWindowSec <= 0 {
		m.mu.Unlock()
		go m.dispatchCompleted(cfg, []CompletedItem{item})
		return
	}
	m.pending = append(m.pending, item)
	if m.flushTimer == nil {
		m.flushTimer = time.AfterFunc(time.Duration(cfg.BatchWindowSec)*time.Second, m.flushCompleted)
	}
	m.mu.Unlock()
}

func (m *Manager) flushCompleted() {
	m.mu.Lock()
	if m.closed || len(m.pending) == 0 {
		m.flushTimer = nil
		m.mu.Unlock()
		return
	}
	items := slices.Clone(m.pending)
	cfg := m.cfg
	m.pending = nil
	m.flushTimer = nil
	m.mu.Unlock()
	m.dispatchCompleted(cfg, items)
}

func (m *Manager) dispatchCompleted(cfg Config, items []CompletedItem) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !m.SkipMediaRefresh && cfg.MediaRefreshEnabled && cfg.MediaRefreshURL != "" {
		if err := m.triggerMediaRefresh(ctx, cfg.MediaRefreshURL, items); err != nil && m.onError != nil {
			m.onError(fmt.Errorf("媒体库刷新回调失败: %w", err))
		}
	}
	if !m.hasEvent(cfg, "completed") {
		return
	}
	var totalBytes int64
	for _, it := range items {
		totalBytes += it.Size
	}
	title := fmt.Sprintf("TG 视频下载器 · 已入库 %d 个视频（%s）", len(items), humanBytes(totalBytes))
	var lines []string
	for i, it := range items {
		if i >= 6 {
			lines = append(lines, fmt.Sprintf("…等共 %d 个文件", len(items)))
			break
		}
		cat := ""
		if it.Category != "" {
			cat = "[" + it.Category + "] "
		}
		lines = append(lines, fmt.Sprintf("• %s%s (%s)", cat, it.Title, humanBytes(it.Size)))
	}
	body := strings.Join(lines, "\n")
	if err := m.sendAll(ctx, cfg, "completed", title, body); err != nil && m.onError != nil {
		m.onError(err)
	}
}

func (m *Manager) NotifyAlert(event, title, detail string, cooldown time.Duration) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	cfg := m.cfg
	if !m.hasEvent(cfg, event) || (!cfg.TelegramEnabled && !cfg.WebhookEnabled) {
		m.mu.Unlock()
		return
	}
	if cooldown > 0 {
		if until, ok := m.cooldowns[event]; ok && time.Now().Before(until) {
			m.mu.Unlock()
			return
		}
		m.cooldowns[event] = time.Now().Add(cooldown)
	}
	m.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := m.sendAll(ctx, cfg, event, title, redact.RedactString(detail)); err != nil && m.onError != nil {
			m.onError(err)
		}
	}()
}

func (m *Manager) SendTest(ctx context.Context, cfg Config) error {
	norm := cfg.Normalize()
	if err := norm.Validate(); err != nil {
		return err
	}
	if !norm.TelegramEnabled && !norm.WebhookEnabled && !norm.MediaRefreshEnabled {
		return errors.New("请至少启用一种通知渠道或媒体库回调")
	}
	var errs []error
	title := "TG 视频下载器 · 通知连通性测试"
	body := "这是一条来自飞牛 NAS TG 视频下载器的测试通知，当前推送链路正常。"
	if norm.TelegramEnabled {
		if err := m.sendTelegram(ctx, norm, title+"\n"+body); err != nil {
			errs = append(errs, fmt.Errorf("Telegram Bot: %w", err))
		}
	}
	if norm.WebhookEnabled {
		if err := m.sendWebhook(ctx, norm, "test", title, body); err != nil {
			errs = append(errs, fmt.Errorf("Webhook: %w", err))
		}
	}
	if norm.MediaRefreshEnabled {
		if err := m.triggerMediaRefresh(ctx, norm.MediaRefreshURL, nil); err != nil {
			errs = append(errs, fmt.Errorf("媒体库回调: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) sendAll(ctx context.Context, cfg Config, event, title, body string) error {
	var errs []error
	if cfg.TelegramEnabled && cfg.TelegramBotToken != "" && cfg.TelegramChatID != "" {
		text := title
		if body != "" {
			text += "\n" + body
		}
		if err := m.sendTelegram(ctx, cfg, text); err != nil {
			errs = append(errs, err)
		}
	}
	if cfg.WebhookEnabled && cfg.WebhookURL != "" {
		if err := m.sendWebhook(ctx, cfg, event, title, body); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) sendTelegram(ctx context.Context, cfg Config, text string) error {
	proxyURL := ""
	release := func() {}
	if cfg.TelegramUseProxy {
		m.mu.Lock()
		provider := m.provider
		legacy := m.proxyProvider
		m.mu.Unlock()
		if provider != nil {
			lease, err := provider.Acquire(ctx)
			if err != nil {
				return err
			}
			if lease == nil {
				return proxy.ErrProxyUnavailable
			}
			proxyURL = lease.URL
			if lease.Release != nil {
				release = lease.Release
			}
		} else if legacy != nil {
			proxyURL = legacy()
		}
	}
	defer release()
	base := strings.TrimRight(m.TelegramBase, "/")
	if base == "" {
		base = "https://api.telegram.org"
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", base, cfg.TelegramBotToken)
	payload, _ := json.Marshal(map[string]any{
		"chat_id":                  cfg.TelegramChatID,
		"text":                     text,
		"disable_web_page_preview": true,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return errors.New("构造 Telegram 请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := tdl.NewProxyHTTPClient(proxyURL, 12*time.Second).Do(req)
	if err != nil {
		return errors.New(redact.RedactString(err.Error()))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Telegram 接口返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

func (m *Manager) sendWebhook(ctx context.Context, cfg Config, event, title, body string) error {
	full := title
	if body != "" {
		full += "\n" + body
	}
	var payload any
	switch cfg.WebhookProvider {
	case "feishu":
		payload = map[string]any{"msg_type": "text", "content": map[string]string{"text": full}}
	case "wecom":
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": full}}
	case "bark":
		payload = map[string]any{"title": title, "body": firstNonEmpty(body, title), "group": "tg-fnos-dl"}
	default:
		payload = map[string]any{"event": event, "title": title, "message": body, "text": full, "timestamp": time.Now().Unix()}
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(b))
	if err != nil {
		return errors.New("构造 Webhook 请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return errors.New(redact.RedactString(err.Error()))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Webhook 返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

func (m *Manager) triggerMediaRefresh(ctx context.Context, rawURL string, items []CompletedItem) error {
	var paths []string
	for _, it := range items {
		if it.FinalPath != "" {
			paths = append(paths, it.FinalPath)
		}
	}
	b, _ := json.Marshal(map[string]any{"event": "library_refresh", "paths": paths, "timestamp": time.Now().Unix()})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(b))
	if err != nil {
		return errors.New("构造媒体刷新请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return errors.New(redact.RedactString(err.Error()))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("媒体库回调返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.2f %s", v, units[i])
}
