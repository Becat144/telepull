// Package server 提供 Wave 2B-2 的收藏夹指令配置与 Telegram Bot 遥控接口（#17/#18）。
package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// telegramBotAPIBase 可在单元测试中替换为本地桩服务。
var telegramBotAPIBase = "https://api.telegram.org"

// botStateKey 是 Bot 遥控运行时在 extState 中的键。
const botStateKey = "wave2b2_bot_worker"

// botOffsetKey 持久化 getUpdates 游标，重启后不重复消费旧指令。
const botOffsetKey = "bot_offset_v1"

// botTicketTTL 是 /retry 确认票据的有效期。
const botTicketTTL = 5 * time.Minute

// waveBotRuntime 保存 Bot 长轮询运行时，配置变更时先取消旧实例。
type waveBotRuntime struct {
	worker *waveBotWorker
}

type waveSavedConfig struct {
	Enabled     bool  `json:"enabled"`
	AllowPause  bool  `json:"allow_pause"`
	AllowResume bool  `json:"allow_resume"`
	AllowStatus bool  `json:"allow_status"`
	MinMsgID    int64 `json:"min_msg_id"`
}

func defaultWaveSavedConfig() waveSavedConfig {
	return waveSavedConfig{AllowPause: true, AllowResume: true, AllowStatus: true}
}

// waveBotConfig 持久化到 app_settings；Token 为 base64(Encrypt(...)) 密文。
type waveBotConfig struct {
	Enabled         bool    `json:"enabled"`
	Token           string  `json:"token"`
	AllowedUserIDs  []int64 `json:"allowed_user_ids"`
	AllowWrite      bool    `json:"allow_write"`
	ProfileBinding  string  `json:"profile_binding"`
	WebhookConflict bool    `json:"webhook_conflict"`
	LastError       string  `json:"last_error"`
	BotUsername     string  `json:"bot_username"`
}

// botTicket 是 /retry 内联键盘的一次性确认票据。
type botTicket struct {
	userID    int64
	action    string
	expiresAt time.Time
	taskIDs   []int64
}

type waveBotWorker struct {
	server  *Server
	cfg     waveBotConfig
	token   string
	botID   string
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	offset  int64
	tickets map[string]botTicket
	done    chan struct{}
}

func (s *Server) registerWave2B2Commands(m *http.ServeMux) {
	m.HandleFunc("GET /api/commands/saved", s.getSavedCommands)
	m.HandleFunc("PUT /api/commands/saved", s.putSavedCommands)
	m.HandleFunc("GET /api/commands/bot/status", s.getBotStatus)
	m.HandleFunc("PUT /api/commands/bot", s.putBotConfig)
}

// wave2b2ReceiptViews 把指令回执展开为前端 SavedCommandReceipt 字段。
func wave2b2ReceiptViews(rows []store.CommandReceipt) []M {
	items := make([]M, 0, len(rows))
	for _, row := range rows {
		var result M
		_ = json.Unmarshal([]byte(row.ResultJSON), &result)
		view := M{"id": row.ID, "command": row.Action, "action": row.Action, "text": row.Action, "created_at": row.CreatedAt}
		if ok, exists := result["ok"].(bool); exists {
			view["ok"] = ok
			if ok {
				view["state"], view["status"] = "ok", "ok"
			} else {
				view["state"], view["status"] = "error", "error"
			}
		}
		if msg, exists := result["error"].(string); exists && msg != "" {
			view["error"], view["message"] = msg, msg
		}
		items = append(items, view)
	}
	return items
}

func (s *Server) savedCommandReceipts(channel string) []M {
	rows, err := s.db.ListCommandReceipts(channel, 50)
	if err != nil {
		return []M{}
	}
	return wave2b2ReceiptViews(rows)
}

func (s *Server) savedConfigView(cfg waveSavedConfig, receipts []M) M {
	return M{"enabled": cfg.Enabled, "allow_pause": cfg.AllowPause, "allow_resume": cfg.AllowResume,
		"allow_status": cfg.AllowStatus, "min_msg_id": cfg.MinMsgID, "recent_receipts": receipts}
}

func (s *Server) getSavedCommands(w http.ResponseWriter, r *http.Request) {
	cfg := defaultWaveSavedConfig()
	if err := wave2b2SettingJSON(s, "saved_commands_v1", &cfg); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, s.savedConfigView(cfg, s.savedCommandReceipts("saved")), nil)
}

func (s *Server) putSavedCommands(w http.ResponseWriter, r *http.Request) {
	var in waveSavedConfig
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	if in.Enabled && in.MinMsgID <= 0 {
		baseline, err := s.db.MaxSourceWatermark(s.extAccountID())
		if err != nil {
			fail(w, 400, err)
			return
		}
		in.MinMsgID = baseline
	}
	err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: "saved_commands_v1", Value: string(wave2b2JSON(in))})
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, s.savedConfigView(in, s.savedCommandReceipts("saved")), nil)
}

func (s *Server) botConfigSnapshot() (waveBotConfig, error) {
	var cfg waveBotConfig
	err := wave2b2SettingJSON(s, "bot_remote_v1", &cfg)
	return cfg, err
}

func (s *Server) botStatusView(cfg waveBotConfig) M {
	if cfg.AllowedUserIDs == nil {
		cfg.AllowedUserIDs = []int64{}
	}
	return M{"enabled": cfg.Enabled, "has_token": cfg.Token != "", "allowed_user_ids": cfg.AllowedUserIDs,
		"allow_write": cfg.AllowWrite, "profile_binding": cfg.ProfileBinding, "running": s.botRunning(),
		"webhook_conflict": cfg.WebhookConflict, "last_error": cfg.LastError, "bot_username": cfg.BotUsername,
		"recent_receipts": s.savedCommandReceipts("bot")}
}

func (s *Server) getBotStatus(w http.ResponseWriter, r *http.Request) {
	s.wave2b2EnsureBotWorker()
	cfg, err := s.botConfigSnapshot()
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, s.botStatusView(cfg), nil)
}

// botTokenPlain 在内存中解密 Bot Token，绝不明文落库或写日志。
func (s *Server) botTokenPlain(encrypted string) (string, error) {
	if strings.TrimSpace(encrypted) == "" {
		return "", errors.New("未配置 Bot Token")
	}
	raw, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return "", errors.New("Bot Token 密文格式无效")
	}
	plain, err := config.Decrypt(s.cfg.SecretKey, raw)
	if err != nil {
		return "", errors.New("Bot Token 解密失败，请重新填写")
	}
	return string(plain), nil
}

func (s *Server) putBotConfig(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled        bool    `json:"enabled"`
		BotToken       string  `json:"bot_token"`
		KeepToken      bool    `json:"keep_token"`
		AllowedUserIDs []int64 `json:"allowed_user_ids"`
		AllowWrite     bool    `json:"allow_write"`
		ProfileBinding string  `json:"profile_binding"`
	}
	if err := decode(r, &in); err != nil {
		fail(w, 400, err)
		return
	}
	if in.AllowedUserIDs == nil {
		in.AllowedUserIDs = []int64{}
	}
	cfg, err := s.botConfigSnapshot()
	if err != nil {
		fail(w, 400, err)
		return
	}
	tokenCipher := cfg.Token
	// 用户显式提供新 Token 时始终替换；keep_token 只表示未输入时沿用已保存密文。
	if strings.TrimSpace(in.BotToken) != "" {
		cipher, e := config.Encrypt(s.cfg.SecretKey, []byte(strings.TrimSpace(in.BotToken)))
		if e != nil {
			fail(w, 400, errors.New("Bot Token 加密失败"))
			return
		}
		tokenCipher = base64.StdEncoding.EncodeToString(cipher)
	}
	if in.Enabled && tokenCipher == "" {
		fail(w, 400, errors.New("启用 Bot 遥控前请先填写 Bot Token"))
		return
	}
	if in.Enabled && len(in.AllowedUserIDs) == 0 {
		fail(w, 400, errors.New("请至少配置一个允许遥控的私聊用户数字 ID"))
		return
	}
	next := waveBotConfig{Enabled: in.Enabled, Token: tokenCipher, AllowedUserIDs: in.AllowedUserIDs,
		AllowWrite: in.AllowWrite, ProfileBinding: in.ProfileBinding, BotUsername: cfg.BotUsername}
	// Webhook 探测是网络 I/O，必须在数据库写事务之外执行。
	if next.Enabled && next.Token != "" {
		token, e := s.botTokenPlain(next.Token)
		if e != nil {
			fail(w, 400, e)
			return
		}
		raw, e := s.telegramAPI(r.Context(), "getWebhookInfo", token, nil)
		if e != nil {
			if r.Context().Err() != nil {
				return
			}
			next.LastError = redact.RedactString(e.Error())
		} else {
			var info struct {
				URL string `json:"url"`
			}
			_ = json.Unmarshal(raw, &info)
			next.WebhookConflict = info.URL != ""
			if !next.WebhookConflict {
				if me, e := s.telegramAPI(r.Context(), "getMe", token, nil); e == nil {
					var user struct {
						Username string `json:"username"`
					}
					if json.Unmarshal(me, &user) == nil && user.Username != "" {
						next.BotUsername = user.Username
					}
				}
			}
		}
	}
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: "bot_remote_v1", Value: string(wave2b2JSON(next))})
	})
	if err != nil {
		fail(w, 400, err)
		return
	}
	s.stopBotWorker()
	s.wave2b2EnsureBotWorker()
	respond(w, s.botStatusView(next), nil)
}

func (s *Server) botRunning() bool {
	if runtime, ok := s.extState.Load(botStateKey); ok {
		return runtime.(*waveBotRuntime).worker != nil
	}
	return false
}

func (s *Server) stopBotWorker() {
	if runtime, ok := s.extState.Load(botStateKey); ok {
		worker := runtime.(*waveBotRuntime).worker
		if worker != nil {
			worker.cancel()
			s.extState.Store(botStateKey, &waveBotRuntime{})
			if worker.done != nil {
				select {
				case <-worker.done:
				case <-time.After(3 * time.Second):
				}
			}
		}
	}
}

// telegramAPI 调用 Telegram Bot API 并返回原始 Result，对象与数组响应均可解码。
func (s *Server) telegramAPI(ctx context.Context, method, token string, body map[string]any) (json.RawMessage, error) {
	transport := http.DefaultTransport
	if s.proxyMgr != nil && s.proxyMgr.Status().Mode != proxy.ModeDirect {
		lease, err := s.proxyMgr.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer lease.Release()
		if proxyURL, err := url.Parse(lease.URL); err == nil && proxyURL.Scheme != "" {
			transport = &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/bot%s/%s", telegramBotAPIBase, token, method), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 35 * time.Second, Transport: transport}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var payload struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("Bot API 响应解析失败: %w", err)
	}
	if !payload.OK {
		return nil, errors.New(redact.RedactString("Telegram Bot API 错误: " + payload.Description))
	}
	return payload.Result, nil
}

func (s *Server) recordBotError(message string) {
	cfg, err := s.botConfigSnapshot()
	if err != nil {
		return
	}
	cfg.LastError = redact.RedactString(message)
	_ = s.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: "bot_remote_v1", Value: string(wave2b2JSON(cfg))})
	})
}

// recordReceiptOnce 幂等登记指令回执；重复 update 返回 false。
func (w *waveBotWorker) recordReceiptOnce(action, externalID string, result any) bool {
	body, _ := json.Marshal(result)
	fresh := false
	_ = w.server.db.Write(w.ctx, func(tx *store.Tx) error {
		var err error
		fresh, err = tx.RecordCommandReceiptOnce(store.CommandReceipt{
			Channel: "bot", ExternalID: externalID, AccountID: w.server.extAccountID(), Action: action, ResultJSON: string(body),
		})
		return err
	})
	return fresh
}

func (w *waveBotWorker) finishReceipt(action, externalID string, result any) {
	body, _ := json.Marshal(result)
	_ = w.server.db.Write(w.ctx, func(tx *store.Tx) error {
		return tx.UpdateCommandReceiptResult("bot", externalID, string(body))
	})
}

func (w *waveBotWorker) persistOffset(offset int64) {
	_ = w.server.db.Write(w.ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: botOffsetKey, Value: string(wave2b2JSON(M{"offset": offset}))})
	})
}

func (w *waveBotWorker) run() {
	if w.done != nil {
		defer close(w.done)
	}
	var saved struct {
		Offset int64 `json:"offset"`
	}
	_ = wave2b2SettingJSON(w.server, botOffsetKey, &saved)
	w.mu.Lock()
	w.offset = saved.Offset
	w.mu.Unlock()
	for {
		if w.ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		offset := w.offset
		w.mu.Unlock()
		raw, err := w.server.telegramAPI(w.ctx, "getUpdates", w.token, map[string]any{
			"offset": offset, "timeout": 25, "allowed_updates": []string{"message", "callback_query"},
		})
		if err != nil {
			if w.ctx.Err() != nil {
				return
			}
			w.server.recordBotError(err.Error())
			select {
			case <-w.ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		var updates []map[string]any
		if err := json.Unmarshal(raw, &updates); err != nil {
			w.server.recordBotError("getUpdates 响应格式无效: " + err.Error())
			select {
			case <-w.ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		next := offset
		for _, update := range updates {
			updateID := int64(0)
			if v, ok := update["update_id"].(float64); ok {
				updateID = int64(v)
			}
			if updateID <= 0 || updateID < offset {
				continue
			}
			// 回执先落库再推进游标，重启重放时按回执去重。
			w.handleUpdate(update, updateID)
			if updateID >= next {
				next = updateID + 1
			}
		}
		if next > offset {
			w.mu.Lock()
			w.offset = next
			w.mu.Unlock()
			w.persistOffset(next)
		}
	}
}

func (w *waveBotWorker) handleUpdate(raw map[string]any, updateID int64) {
	if raw == nil || updateID <= 0 {
		return
	}
	externalID := w.botID + ":" + strconv.FormatInt(updateID, 10)
	if callback, ok := raw["callback_query"].(map[string]any); ok {
		w.handleCallback(callback, externalID)
		return
	}
	message, _ := raw["message"].(map[string]any)
	if message == nil {
		return
	}
	chat, _ := message["chat"].(map[string]any)
	from, _ := message["from"].(map[string]any)
	if chat == nil || from == nil || chat["type"] != "private" {
		return
	}
	userID, _ := from["id"].(float64)
	if !slices.Contains(w.cfg.AllowedUserIDs, int64(userID)) {
		return
	}
	chatID := int64(0)
	if v, ok := chat["id"].(float64); ok {
		chatID = int64(v)
	}
	text, _ := message["text"].(string)
	action, args := parseBotCommand(text)
	if action == "" {
		return
	}
	if !w.recordReceiptOnce(action, externalID, M{"ok": true, "received": action}) {
		return
	}
	var result M
	var markup map[string]any
	switch action {
	case "status", "queue", "disk", "today", "proxy":
		result = w.readStatus(action)
	case "pause":
		if result = w.writeGuard(); result == nil {
			result = w.writeResult(w.server.setDownloadPaused(w.ctx, true, false, 0))
		}
	case "resume":
		if result = w.writeGuard(); result == nil {
			result = w.writeResult(w.server.setDownloadPaused(w.ctx, false, false, 0))
		}
	case "download":
		if !w.cfg.AllowWrite {
			result = M{"ok": false, "error": "写操作未授权"}
		} else if strings.TrimSpace(args) == "" {
			result = M{"ok": false, "error": "请在 /download 后附上 Telegram 消息链接"}
		} else {
			result = w.downloadLinks(args)
		}
	case "retry":
		result, markup = w.retryTicket(int64(userID), chatID)
	default:
		result = M{"ok": false, "error": "未知指令，支持 /status /queue /disk /today /proxy /pause /resume /download /retry"}
	}
	w.finishReceipt(action, externalID, result)
	w.reply(chatID, botResultText(action, result), markup)
}

// retryTicket 生成一次性确认票据并附带内联确认键盘。
func (w *waveBotWorker) retryTicket(userID, chatID int64) (M, map[string]any) {
	if !w.cfg.AllowWrite {
		return M{"ok": false, "error": "写操作未授权"}, nil
	}
	failed, err := w.server.db.Tasks("failed", 20)
	if err != nil {
		return M{"ok": false, "error": err.Error()}, nil
	}
	if len(failed) == 0 {
		return M{"ok": true, "message": "当前没有失败任务"}, nil
	}
	ids := make([]int64, 0, len(failed))
	for _, task := range failed {
		ids = append(ids, task.ID)
	}
	ticket := wave2b2Hash([]byte(fmt.Sprintf("%d:%d:%d", userID, chatID, time.Now().UnixNano())))[:16]
	now := time.Now()
	w.mu.Lock()
	for key, item := range w.tickets {
		if now.After(item.expiresAt) {
			delete(w.tickets, key)
		}
	}
	w.tickets[ticket] = botTicket{userID: userID, action: "retry", expiresAt: now.Add(botTicketTTL), taskIDs: ids}
	w.mu.Unlock()
	markup := M{"inline_keyboard": [][]M{{{"text": fmt.Sprintf("确认重试 %d 个失败任务", len(ids)), "callback_data": "retry:" + ticket}}}}
	return M{"ok": true, "confirm": "retry", "ticket": ticket, "pending": len(ids)}, markup
}

func (w *waveBotWorker) handleCallback(query map[string]any, externalID string) {
	callbackID, _ := query["id"].(string)
	data, _ := query["data"].(string)
	from, _ := query["from"].(map[string]any)
	userID := int64(0)
	if from != nil {
		if v, ok := from["id"].(float64); ok {
			userID = int64(v)
		}
	}
	chatID := int64(0)
	if message, ok := query["message"].(map[string]any); ok {
		if chat, ok := message["chat"].(map[string]any); ok {
			if v, ok := chat["id"].(float64); ok {
				chatID = int64(v)
			}
		}
	}
	answer := func(text string) {
		if callbackID != "" {
			_, _ = w.server.telegramAPI(w.ctx, "answerCallbackQuery", w.token, M{"callback_query_id": callbackID, "text": text})
		}
	}
	if !slices.Contains(w.cfg.AllowedUserIDs, userID) {
		answer("你没有遥控权限")
		return
	}
	parts := strings.SplitN(data, ":", 2)
	if len(parts) != 2 || parts[0] != "retry" {
		answer("未知操作")
		return
	}
	if !w.recordReceiptOnce("callback", externalID, M{"ok": true, "received": data}) {
		answer("该确认已处理")
		return
	}
	result := w.confirmRetryTicket(parts[1], userID)
	w.finishReceipt("callback", externalID, result)
	if ok, _ := result["ok"].(bool); ok {
		answer(fmt.Sprintf("已重试 %v 个任务", result["retried"]))
	} else {
		msg, _ := result["error"].(string)
		answer(msg)
	}
	if chatID != 0 {
		w.reply(chatID, botResultText("retry", result), nil)
	}
}

// confirmRetryTicket 消费一次性票据并对失败任务逐个执行重试。
func (w *waveBotWorker) confirmRetryTicket(ticket string, userID int64) M {
	if !w.cfg.AllowWrite {
		return M{"ok": false, "error": "写操作未授权"}
	}
	w.mu.Lock()
	item, exists := w.tickets[ticket]
	if exists {
		delete(w.tickets, ticket)
	}
	w.mu.Unlock()
	if !exists {
		return M{"ok": false, "error": "确认票据不存在或已使用"}
	}
	if time.Now().After(item.expiresAt) {
		return M{"ok": false, "error": "确认票据已过期，请重新发送 /retry"}
	}
	if item.userID != userID {
		return M{"ok": false, "error": "确认票据不属于当前用户"}
	}
	if w.server.dl == nil {
		return M{"ok": false, "error": engine.ErrOffline.Error()}
	}
	retried, failed := 0, 0
	var lastErr string
	for _, taskID := range item.taskIDs {
		if err := w.server.changeTask(w.ctx, taskID, "retry", taskOptions{}); err != nil {
			failed++
			lastErr = err.Error()
		} else {
			retried++
		}
	}
	result := M{"ok": true, "action": "retry", "retried": retried, "failed": failed}
	if lastErr != "" {
		result["last_error"] = redact.RedactString(lastErr)
	}
	return result
}

func (w *waveBotWorker) writeGuard() M {
	if w.cfg.AllowWrite {
		return nil
	}
	return M{"ok": false, "error": "写操作未授权"}
}

func (w *waveBotWorker) writeResult(err error) M {
	if err != nil {
		return M{"ok": false, "error": err.Error()}
	}
	return M{"ok": true}
}

func (w *waveBotWorker) readStatus(kind string) M {
	switch kind {
	case "proxy":
		if w.server.proxyMgr == nil {
			return M{"ok": true, "mode": "direct", "state": "running"}
		}
		status := w.server.proxyMgr.Status()
		return M{"ok": true, "mode": string(status.Mode), "state": string(status.State)}
	case "disk":
		return M{"ok": true, "min_free_mb": int64(w.server.settings.MinFreeMB)}
	case "today":
		now := time.Now()
		dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
		counts, err := w.server.db.TaskCountsByAccount(w.server.extAccountID(), dayStart)
		if err != nil {
			return M{"ok": false, "error": err.Error()}
		}
		return M{"ok": true, "today": counts}
	default:
		counts, err := w.server.db.TaskCountsByAccount(w.server.extAccountID(), 0)
		if err != nil {
			return M{"ok": false, "error": err.Error()}
		}
		return M{"ok": true, "counts": counts, "download_paused": w.server.paused.Load(), "speed_bps": w.server.speed.Load()}
	}
}

// downloadLinks 复用随手下载的解析与入队管道，网络解析在写事务之外完成。
func (w *waveBotWorker) downloadLinks(links string) M {
	s := w.server
	items, _, results, err := s.resolveQuickItemsDetailed(w.ctx, quickLinkRequest{Links: links, AllowPartial: true})
	if err != nil {
		return M{"ok": false, "error": err.Error()}
	}
	s.mu.RLock()
	ss := s.sessions
	defaultTarget := s.settings.DefaultTarget
	defaultMode := firstStr(s.settings.MediaMode, "flat")
	defaultTpl := s.settings.NamingTemplate
	allowedRoots := slices.Clone(s.cfg.AllowedRoots)
	s.mu.RUnlock()
	if ss == nil {
		return M{"ok": false, "error": engine.ErrOffline.Error()}
	}
	if defaultTarget == "" && len(allowedRoots) > 0 {
		defaultTarget = allowedRoots[0]
	}
	var taskIDs []int64
	skippedDup := 0
	if len(items) > 0 {
		err = s.db.Write(w.ctx, func(tx *store.Tx) error {
			for _, it := range items {
				src, err := tx.EnsureQuickSource(store.Source{
					AccountID: ss.UserID(), PeerKey: it.dialog.PeerKey, PeerType: it.dialog.PeerType,
					RawPeerID: it.dialog.RawPeerID, TDLChatArg: it.dialog.TDLChatArg,
					Title: firstStr(it.dialog.Title, "单链接下载"), Username: it.dialog.Username,
					TargetDir: defaultTarget, MediaMode: defaultMode, NamingTemplate: defaultTpl, PollIntervalSec: 300,
				})
				if err != nil {
					return err
				}
				task := poller.TaskFromDecision(src, it.result, it.rawJSON, it.decision, allowedRoots)
				id, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: task})
				if errors.Is(err, store.ErrDuplicate) {
					skippedDup++
					continue
				}
				if err != nil {
					return err
				}
				taskIDs = append(taskIDs, id)
			}
			return nil
		})
		if err != nil {
			return M{"ok": false, "error": err.Error()}
		}
		if counts, e := s.db.TaskCounts(); e == nil {
			s.hub.broadcast("task_status", M{"counts": counts})
		}
	}
	return M{"ok": true, "enqueued": len(taskIDs), "skipped_duplicate": skippedDup,
		"failed_count": countFailedQuickResults(results), "task_ids": taskIDs}
}

// reply 通过 sendMessage 回复私聊；失败只记录，不影响指令回执。
func (w *waveBotWorker) reply(chatID int64, text string, markup map[string]any) {
	if chatID == 0 || strings.TrimSpace(text) == "" {
		return
	}
	if len(text) > 3500 {
		text = text[:3500] + "…"
	}
	body := M{"chat_id": chatID, "text": text}
	if markup != nil {
		body["reply_markup"] = markup
	}
	if _, err := w.server.telegramAPI(w.ctx, "sendMessage", w.token, body); err != nil && w.ctx.Err() == nil {
		w.server.recordBotError(err.Error())
	}
}

// botResultText 把指令结果渲染为私聊可读文本。
func botResultText(action string, result M) string {
	if ok, exists := result["ok"].(bool); exists && !ok {
		msg, _ := result["error"].(string)
		return "指令 /" + action + " 执行失败：" + msg
	}
	switch action {
	case "status", "queue":
		return "队列状态：" + botCountsText(result["counts"]) + fmt.Sprintf(" · 暂停=%v", result["download_paused"])
	case "today":
		return "今日任务：" + botCountsText(result["today"])
	case "disk":
		return fmt.Sprintf("磁盘保留阈值：%v MB", result["min_free_mb"])
	case "proxy":
		return fmt.Sprintf("代理模式：%v · 状态：%v", result["mode"], result["state"])
	case "pause":
		return "已暂停领取新任务。"
	case "resume":
		return "已恢复领取任务。"
	case "download":
		return fmt.Sprintf("已入队 %v 条 · 重复跳过 %v 条 · 解析失败 %v 条", result["enqueued"], result["skipped_duplicate"], result["failed_count"])
	case "retry":
		if pending, exists := result["pending"]; exists {
			return fmt.Sprintf("发现 %v 个失败任务，请在 5 分钟内点击下方按钮确认重试。", pending)
		}
		if retried, exists := result["retried"]; exists {
			return fmt.Sprintf("重试完成：成功 %v 个 · 失败 %v 个", retried, result["failed"])
		}
		if msg, exists := result["message"].(string); exists {
			return msg
		}
	}
	body, _ := json.Marshal(result)
	return string(body)
}

func botCountsText(value any) string {
	counts, ok := value.(map[string]int64)
	if !ok {
		body, _ := json.Marshal(value)
		return string(body)
	}
	return fmt.Sprintf("等待 %d · 下载中 %d · 归档 %d · 暂停 %d · 失败 %d · 完成 %d",
		counts["pending"], counts["downloading"], counts["moving"], counts["paused"], counts["failed"], counts["completed"])
}

func parseBotCommand(text string) (string, string) {
	parts := strings.Fields(strings.TrimSpace(text))
	if len(parts) == 0 {
		return "", ""
	}
	command := strings.TrimPrefix(parts[0], "/")
	if index := strings.Index(command, "@"); index >= 0 {
		command = command[:index]
	}
	return strings.ToLower(command), strings.Join(parts[1:], " ")
}
