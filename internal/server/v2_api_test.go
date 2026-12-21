package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func newFullTestServer(t *testing.T) (*Server, *mock.Engine, string, string) {
	t.Helper()
	pkgVar := t.TempDir()
	shareA := t.TempDir()
	shareB := t.TempDir()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cfg := config.Config{
		AppEnv:        "development",
		EngineMode:    "mock",
		PkgVar:        pkgVar,
		DefaultTarget: shareA,
		AllowedRoots:  []string{shareA, shareB},
		SecretKey:     key,
	}
	db, err := store.Open(filepath.Join(pkgVar, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := mock.New()
	m.Dialogs[0].Username = "demo_channel"
	m.Messages["channel:1"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{MsgID: 1, Date: 1767225601, Video: true, FileName: "doc1.mp4", Caption: "宇宙时空之旅 #纪录片 #4K", Size: 6 << 20, DurationSec: 60, Width: 3840, Height: 2160, DCID: 5, DocumentID: 1001}},
		{RawMessage: ruleengine.RawMessage{MsgID: 2, Date: 1767225602, Video: true, FileName: "ad.mp4", Caption: "赞助推广 #纪录片 #广告", Size: 6 << 20, DurationSec: 30, Width: 1920, Height: 1080, DCID: 5, DocumentID: 1002}},
		{RawMessage: ruleengine.RawMessage{MsgID: 3, Date: 1767225603, Video: true, FileName: "vlog.mp4", Caption: "周末做饭记录 #美食", Size: 6 << 20, DurationSec: 45, Width: 1920, Height: 1080, DCID: 5, DocumentID: 1003}},
	}
	m.Messages["saved:42"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{MsgID: 10, Date: 1767226000, Caption: "#健身"}},
		{RawMessage: ruleengine.RawMessage{MsgID: 11, Date: 1767226120, Video: true, FileName: "workout.mp4", Caption: "", Size: 6 << 20, DurationSec: 40, Width: 1920, Height: 1080, DCID: 5, DocumentID: 2001}},
		{RawMessage: ruleengine.RawMessage{MsgID: 12, Date: 1767226180, Caption: "#结束"}},
		{RawMessage: ruleengine.RawMessage{MsgID: 13, Date: 1767226200, Video: true, FileName: "untagged.mp4", Caption: "", Size: 6 << 20, DurationSec: 40, Width: 1920, Height: 1080, DCID: 5, DocumentID: 2002}},
	}
	srv, err := New(context.Background(), cfg, db, m)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	// 停止后台并发自动循环以便在测试中确定性单步触发
	srv.mu.Lock()
	srv.stopWorkers()
	srv.dl.Reserve = 0
	srv.dl.Assets = media.New(db, filepath.Join(pkgVar, "no-ffmpeg"))
	srv.mu.Unlock()
	return srv, m, shareA, shareB
}

func authedClient(t *testing.T, srv *Server) func(method, path, body string, wantOK bool) M {
	t.Helper()
	call := func(cookie []*http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://nas.local"+path, strings.NewReader(body))
		r.Header.Set("Origin", "https://nas.local")
		r.Header.Set("X-Requested-With", "XMLHttpRequest")
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for _, c := range cookie {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	if w := call(nil, "POST", "/api/auth/setup", `{"password":"StrongPassword123!"}`); w.Code != 200 {
		t.Fatalf("setup failed: %d %s", w.Code, w.Body.String())
	}
	loginRes := call(nil, "POST", "/api/auth/login", `{"password":"StrongPassword123!"}`)
	if loginRes.Code != 200 {
		t.Fatalf("login failed: %d %s", loginRes.Code, loginRes.Body.String())
	}
	cookies := loginRes.Result().Cookies()
	return func(method, path, body string, wantOK bool) M {
		t.Helper()
		w := call(cookies, method, path, body)
		if (w.Code/100 == 2) != wantOK {
			t.Fatalf("%s %s code=%d body=%s", method, path, w.Code, w.Body.String())
		}
		var out M
		if w.Body.Len() > 0 {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("invalid json: %s (%v)", w.Body.String(), err)
			}
		}
		return out
	}
}

func TestV2AccountRoutingSavedRemoteAndQuickDownload(t *testing.T) {
	srv, _, shareA, shareB := newFullTestServer(t)
	req := authedClient(t, srv)

	// 1. M1: 账号画像与一键应用会员高速档预设
	tg := req("GET", "/api/telegram/status", "", true)
	prof := tg["profile"].(M)
	if prof["display_name"] != "飞牛影音玩家" || prof["primary_dc"] != float64(5) {
		t.Fatalf("unexpected profile: %+v", prof)
	}
	presetRes := req("PUT", "/api/telegram/profile/premium", `{"is_premium":true,"preset":"premium"}`, true)
	if presetRes["limit"] != float64(4) || presetRes["threads"] != float64(12) {
		t.Fatalf("preset not applied: %+v", presetRes)
	}

	// 刷新对话缓存
	req("POST", "/api/telegram/dialogs/refresh", "", true)

	// 2. M2: 订阅级 #标签 白名单自动下载 + 跨共享目录路由 + 黑名单排除 + 热门标签嗅探 + 试跑预览
	srcPayload, _ := json.Marshal(M{
		"peer_key":   "channel:1",
		"media_mode": "flat",
		"target_dir": shareA,
		"routing": M{
			"routing_mode":    "custom_only",
			"tag_ingest_mode": "whitelist_only",
			"exclude_tags":    []string{"广告"},
			"rules": []M{
				{
					"name":   "4K纪录片",
					"action": "download",
					"match":  M{"tags": []string{"纪录片", "4K"}, "tag_match": "all"},
					"target": M{"target_dir": shareB, "category_subdir": "精选4K", "media_mode": "flat"},
				},
			},
		},
	})
	srcCreated := req("POST", "/api/sources", string(srcPayload), true)
	srcID := int64(srcCreated["id"].(float64))

	// 热门标签嗅探
	disc := req("POST", "/api/sources/1/discover-tags", `{"sample_size":100}`, true)
	if len(disc["tags"].([]any)) < 3 {
		t.Fatalf("expected discovered tags, got %+v", disc)
	}
	// 规则试跑预览：3 条消息应只命中 1 条（msg 1），msg 2 被黑名单 #广告 拦截，msg 3 未命中白名单
	prev := req("POST", "/api/sources/1/routing/preview", `{"sample_size":100}`, true)
	if prev["matched"] != float64(1) || prev["skipped"].(M)["excluded_tag"] != float64(1) || prev["skipped"].(M)["tag_not_matched"] != float64(1) {
		t.Fatalf("routing preview mismatch: %+v", prev)
	}

	// 真实历史扫描并下载落盘，验证跨共享盘直投到 shareB/演示频道/精选4K/
	req("POST", "/api/scans", `{"source_id":1,"mode":"all"}`, true)
	if err := srv.scanner.Step(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if err := srv.dl.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	task1, err := srv.db.Task(1)
	if err != nil || task1.Status != "completed" || !strings.HasPrefix(filepath.Clean(task1.FinalPath), filepath.Clean(shareB)) || !strings.Contains(task1.FinalPath, "精选4K") {
		t.Fatalf("cross-directory routed task failed: %+v err=%v", task1, err)
	}

	// 验证活跃队列 vs 历史队列 scope 过滤
	if req("GET", "/api/tasks?scope=active", "", true)["total"] != float64(0) {
		t.Fatal("expected 0 active tasks")
	}
	if req("GET", "/api/tasks?scope=history", "", true)["total"] != float64(1) {
		t.Fatal("expected 1 history task")
	}

	// 3. M2: 收藏夹 #标签 遥控器（上下文标签窗口）
	savedPayload, _ := json.Marshal(M{
		"peer_key":   "saved:42",
		"media_mode": "flat",
		"target_dir": shareA,
		"routing": M{
			"routing_mode":      "custom_only",
			"tag_ingest_mode":   "whitelist_only",
			"saved_context_tag": M{"enabled": true, "ttl_minutes": 10},
			"rules": []M{
				{
					"name":  "健身课程",
					"match": M{"tags": []string{"健身"}, "tag_match": "any"},
				},
			},
		},
	})
	savedSrc := req("POST", "/api/sources", string(savedPayload), true)
	savedID := int64(savedSrc["id"].(float64))
	_ = srcID
	req("POST", "/api/scans", `{"source_id":2,"mode":"all"}`, true)
	if err := srv.scanner.Step(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	// msg 10 (#健身) -> 激活上下文；msg 11 (无文案视频) -> 继承 #健身 入队；msg 12 (#结束) -> 清空；msg 13 -> 被白名单跳过
	scanList := req("GET", "/api/scans", "", true)["items"].([]any)[0].(M)
	if scanList["matched_count"] != float64(1) {
		t.Fatalf("saved context tag remote mismatch: %+v", scanList)
	}
	_ = savedID

	// 4. M3: 单链接随手下 + 外部快捷指令 Bearer API Token
	parsed := req("POST", "/api/quick-download/parse", `{"links":"https://t.me/demo_channel/3"}`, true)
	if parsed["total"] != float64(1) {
		t.Fatalf("quick link parse failed: %+v", parsed)
	}
	tok := req("POST", "/api/quick-download/token", "", true)
	secret := tok["plain_secret"].(string)
	if !strings.HasPrefix(secret, "tgdl_") {
		t.Fatalf("unexpected token format: %s", secret)
	}

	// 模拟外部 iOS 快捷指令无 Cookie / 无 Origin 携带 Bearer Token 调用 Webhook
	callWebhook := func(bearer string) int {
		r := httptest.NewRequest("POST", "https://nas.local/api/quick-download/webhook", strings.NewReader(`{"links":"https://t.me/demo_channel/3"}`))
		r.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w.Code
	}
	if code := callWebhook("wrong_token"); code != 401 {
		t.Fatalf("expected 401 for bad token, got %d", code)
	}
	if code := callWebhook(secret); code != 200 {
		t.Fatalf("expected 200 for valid quick token, got %d", code)
	}
	req("DELETE", "/api/quick-download/token", "", true)
	if code := callWebhook(secret); code != 401 {
		t.Fatalf("expected 401 after revoking token, got %d", code)
	}

	// 5. M1: 删除记录并同时删除本地物理文件与伴生 .nfo
	if _, err := os.Stat(task1.FinalPath); err != nil {
		t.Fatalf("expected archived file before delete: %v", err)
	}
	req("DELETE", "/api/tasks/1", `{"delete_files":true,"clear_dedup":true}`, true)
	if _, err := os.Stat(task1.FinalPath); !os.IsNotExist(err) {
		t.Fatalf("expected physical video file removed, got err=%v", err)
	}
}
