package server

import (
	"context"
	"encoding/json"
	"errors"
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

func TestOverwriteRedownloadDeleteProtection(t *testing.T) {
	srv, _, shareA, _ := newFullTestServer(t)
	req := authedClient(t, srv)
	ctx := context.Background()

	req("POST", "/api/telegram/dialogs/refresh", "", true)
	srcPayload, _ := json.Marshal(M{
		"peer_key":   "channel:1",
		"media_mode": "flat",
		"target_dir": shareA,
	})
	req("POST", "/api/sources", string(srcPayload), true)
	req("POST", "/api/scans", `{"source_id":1,"mode":"msg_id_range","from_id":1,"to_id":1}`, true)
	if err := srv.scanner.Step(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := srv.dl.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	orig, err := srv.db.Task(1)
	if err != nil || orig.Status != "completed" {
		t.Fatalf("orig task unexpected: %+v err=%v", orig, err)
	}

	// 发起覆盖重下并完成
	req("POST", "/api/tasks/1/redownload", `{"strategy":"overwrite"}`, true)
	if err := srv.dl.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	origAfter, _ := srv.db.Task(1)
	replaced, _ := srv.db.Task(2)
	if replaced.Status != "completed" {
		t.Fatalf("replacement task unexpected: %+v", replaced)
	}
	if origAfter.SupersededByTaskID == nil || *origAfter.SupersededByTaskID != replaced.ID {
		t.Fatalf("orig task should be marked superseded by %d: %+v", replaced.ID, origAfter)
	}

	// 尝试删除旧记录并勾选 delete_files: true -> 必须返回 409 且保留磁盘文件
	r := httptest.NewRequest("DELETE", "https://nas.local/api/tasks/1", strings.NewReader(`{"delete_files":true}`))
	r.Header.Set("Origin", "https://nas.local")
	r.Header.Set("X-Requested-With", "XMLHttpRequest")
	r.Header.Set("Content-Type", "application/json")
	loginRes := httptest.NewRequest("POST", "https://nas.local/api/auth/login", strings.NewReader(`{"password":"StrongPassword123!"}`))
	loginRes.Header.Set("Origin", "https://nas.local")
	loginRes.Header.Set("X-Requested-With", "XMLHttpRequest")
	loginRes.Header.Set("Content-Type", "application/json")
	lw := httptest.NewRecorder()
	srv.ServeHTTP(lw, loginRes)
	for _, c := range lw.Result().Cookies() {
		r.AddCookie(c)
	}
	dw := httptest.NewRecorder()
	srv.ServeHTTP(dw, r)
	if dw.Code != 409 {
		t.Fatalf("expected 409 when deleting superseded task files, got %d %s", dw.Code, dw.Body.String())
	}
	if _, err := os.Stat(replaced.FinalPath); err != nil {
		t.Fatalf("active file must remain intact after blocked delete: %v", err)
	}

	// 仅清理旧历史记录（delete_files: false）应成功且文件仍在
	req("DELETE", "/api/tasks/1", `{"delete_files":false}`, true)
	if _, err := os.Stat(replaced.FinalPath); err != nil {
		t.Fatalf("active file must remain intact after record-only delete: %v", err)
	}

	// 删除当前有效归档任务（delete_files: true）应成功并删盘
	req("DELETE", "/api/tasks/2", `{"delete_files":true}`, true)
	if _, err := os.Stat(replaced.FinalPath); !os.IsNotExist(err) {
		t.Fatalf("active file should be deleted when deleting owner task: %v", err)
	}
}

func TestArchiveReorgReadOnlyDraftAndPlanHash(t *testing.T) {
	srv, _, shareA, shareB := newFullTestServer(t)
	req := authedClient(t, srv)
	ctx := context.Background()

	req("POST", "/api/telegram/dialogs/refresh", "", true)
	srcPayload, _ := json.Marshal(M{
		"peer_key":   "channel:1",
		"media_mode": "flat",
		"target_dir": shareA,
	})
	req("POST", "/api/sources", string(srcPayload), true)
	req("POST", "/api/scans", `{"source_id":1,"mode":"msg_id_range","from_id":1,"to_id":1}`, true)
	if err := srv.scanner.Step(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := srv.dl.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	beforeTask, _ := srv.db.Task(1)
	beforeSettings := req("GET", "/api/settings", "", true)
	beforeRoutingJSON, _ := json.Marshal(beforeSettings["routing"])

	// 用草稿全局路由预览（把 #纪录片 移至 shareB/预览分类），验证设置未落库且文件未移动
	draftRouting := M{
		"routing_mode":    "custom_only",
		"tag_ingest_mode": "all",
		"rules": []M{
			{
				"name":   "草稿规则",
				"action": "download",
				"match":  M{"tags": []string{"纪录片"}, "tag_match": "any"},
				"target": M{"target_dir": shareB, "category_subdir": "预览分类", "media_mode": "flat"},
			},
		},
	}
	prevBody, _ := json.Marshal(M{"dry_run": true, "source_id": 0, "draft_routing": draftRouting})
	prev := req("POST", "/api/archive/reorg", string(prevBody), true)
	if prev["renamed"] != float64(1) {
		t.Fatalf("expected 1 renamed in draft preview, got %+v", prev)
	}
	planHash, _ := prev["plan_hash"].(string)
	if planHash == "" {
		t.Fatalf("expected plan_hash in preview response: %+v", prev)
	}
	afterPreviewSettings := req("GET", "/api/settings", "", true)
	afterRoutingJSON, _ := json.Marshal(afterPreviewSettings["routing"])
	if string(beforeRoutingJSON) != string(afterRoutingJSON) {
		t.Fatalf("dry_run preview must not persist draft routing: before=%s after=%s", beforeRoutingJSON, afterRoutingJSON)
	}
	if _, err := os.Stat(beforeTask.FinalPath); err != nil {
		t.Fatalf("dry_run preview must not move files: %v", err)
	}

	// 携带过期 plan_hash 执行时返回 409 且不修改设置与文件
	staleBody, _ := json.Marshal(M{
		"dry_run":       false,
		"source_id":     0,
		"plan_hash":     "0000stale",
		"apply_draft":   true,
		"draft_routing": draftRouting,
	})
	staleReq := httptest.NewRequest("POST", "https://nas.local/api/archive/reorg", strings.NewReader(string(staleBody)))
	staleReq.Header.Set("Origin", "https://nas.local")
	staleReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	staleReq.Header.Set("Content-Type", "application/json")
	loginReq := httptest.NewRequest("POST", "https://nas.local/api/auth/login", strings.NewReader(`{"password":"StrongPassword123!"}`))
	loginReq.Header.Set("Origin", "https://nas.local")
	loginReq.Header.Set("X-Requested-With", "XMLHttpRequest")
	loginReq.Header.Set("Content-Type", "application/json")
	lw := httptest.NewRecorder()
	srv.ServeHTTP(lw, loginReq)
	for _, c := range lw.Result().Cookies() {
		staleReq.AddCookie(c)
	}
	sw := httptest.NewRecorder()
	srv.ServeHTTP(sw, staleReq)
	if sw.Code != 409 {
		t.Fatalf("expected 409 on stale plan_hash, got %d %s", sw.Code, sw.Body.String())
	}
	stillSettings := req("GET", "/api/settings", "", true)
	stillRoutingJSON, _ := json.Marshal(stillSettings["routing"])
	if string(beforeRoutingJSON) != string(stillRoutingJSON) {
		t.Fatal("stale plan_hash must not apply draft routing")
	}

	// 携带匹配的 plan_hash + apply_draft: true 执行，应保存规则并移动文件
	execBody, _ := json.Marshal(M{
		"dry_run":       false,
		"source_id":     0,
		"plan_hash":     planHash,
		"apply_draft":   true,
		"draft_routing": draftRouting,
	})
	execRes := req("POST", "/api/archive/reorg", string(execBody), true)
	if execRes["renamed"] != float64(1) {
		t.Fatalf("expected 1 renamed on execute, got %+v", execRes)
	}
	afterTask, _ := srv.db.Task(1)
	if !strings.HasPrefix(filepath.Clean(afterTask.FinalPath), filepath.Clean(shareB)) || !strings.Contains(afterTask.FinalPath, "预览分类") {
		t.Fatalf("task not moved to draft destination: %s", afterTask.FinalPath)
	}
	finalSettings := req("GET", "/api/settings", "", true)
	finalRoutingJSON, _ := json.Marshal(finalSettings["routing"])
	if !strings.Contains(string(finalRoutingJSON), "草稿规则") {
		t.Fatalf("draft routing was not persisted on apply_draft=true: %s", finalRoutingJSON)
	}
}

func TestAuthStatusPlatformMetadata(t *testing.T) {
	srv, _, _, _ := newFullTestServer(t)
	req := authedClient(t, srv)
	st := req("GET", "/api/auth/status", "", true)
	for _, key := range []string{"platform", "edition", "gateway_active", "tls_enabled"} {
		if _, ok := st[key]; !ok {
			t.Fatalf("GET /api/auth/status missing %s: %+v", key, st)
		}
	}
	if st["platform"] != "linux" {
		t.Fatalf("expected default platform linux, got %+v", st["platform"])
	}
	if st["edition"] != "standard" && st["edition"] != "lite" {
		t.Fatalf("unexpected edition: %+v", st["edition"])
	}
}

func TestPhase3PartialQuickLinksBatchReceiptAndInitialScan(t *testing.T) {
	srv, _, shareA, _ := newFullTestServer(t)
	req := authedClient(t, srv)
	req("POST", "/api/telegram/dialogs/refresh", "", true)

	// 1. 混合有效链接 + 无效链接（allow_partial: true）应返回部分成功结果
	mixed := req("POST", "/api/quick-download", `{"links":"https://t.me/demo_channel/1 not-a-link https://t.me/demo_channel/999","allow_partial":true}`, true)
	if mixed["enqueued"] != float64(1) || mixed["failed_count"] != float64(2) {
		t.Fatalf("unexpected partial quick-download result: %+v", mixed)
	}
	if len(mixed["results"].([]any)) != 3 {
		t.Fatalf("expected 3 entry results, got %+v", mixed["results"])
	}

	// 2. 批量队列操作返回 succeeded_ids 与 failed
	batchRes := req("POST", "/api/tasks/batch", `{"ids":[1,9999],"action":"pause","immediate":true}`, true)
	if batchRes["affected"] != float64(1) {
		t.Fatalf("expected 1 affected, got %+v", batchRes)
	}
	if len(batchRes["succeeded_ids"].([]any)) != 1 || len(batchRes["failed"].([]any)) != 1 {
		t.Fatalf("expected succeeded_ids and failed arrays: %+v", batchRes)
	}

	// 3. 新建订阅指定 initial_sync_mode: recent_n 应自动创建扫描任务
	srcBody, _ := json.Marshal(M{
		"peer_key":          "channel:1",
		"media_mode":        "flat",
		"target_dir":        shareA,
		"initial_sync_mode": "recent_n",
		"initial_recent":    2,
	})
	created := req("POST", "/api/sources", string(srcBody), true)
	if created["initial_scan_id"] == nil || created["initial_scan_id"].(float64) < 1 {
		t.Fatalf("expected initial_scan_id when initial_sync_mode=recent_n: %+v", created)
	}

	// 4. 历史扫描预览返回 from_id 与 upper_bound_msg_id，并可直接透传给正式扫描
	prev := req("POST", "/api/scans/preview", `{"source_id":1,"mode":"recent_n","recent":2}`, true)
	fromID := int64(prev["from_id"].(float64))
	upperID := int64(prev["upper_bound_msg_id"].(float64))
	if fromID < 1 || upperID < fromID {
		t.Fatalf("invalid preview bounds: %+v", prev)
	}
	scanBody, _ := json.Marshal(M{
		"source_id":           1,
		"mode":                "recent_n",
		"recent":              2,
		"preview_from_id":     fromID,
		"preview_upper_bound": upperID,
	})
	started := req("POST", "/api/scans", string(scanBody), true)
	if int64(started["upper_bound_msg_id"].(float64)) != upperID {
		t.Fatalf("expected reused upper bound %d, got %+v", upperID, started)
	}
}

func TestPhase4PersistentMediaRefreshAndHealthComponents(t *testing.T) {
	srv, _, shareA, _ := newFullTestServer(t)
	req := authedClient(t, srv)
	ctx := context.Background()

	// 本地模拟媒体库刷新接收端：第一次返回 500，第二次返回 200
	var hitCount int
	mockMedia := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount++
		if hitCount == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(200)
	}))
	defer mockMedia.Close()

	// 配置媒体库刷新（batch_window_sec: 0 立即到期）
	notifyCfg, _ := json.Marshal(M{
		"config": M{
			"enabled":               true,
			"media_refresh_enabled": true,
			"media_refresh_url":     mockMedia.URL,
			"batch_window_sec":      0,
			"events":                []string{"completed"},
		},
		"keep_secrets": false,
	})
	req("PUT", "/api/notifications", string(notifyCfg), true)

	// 完成一个下载任务，应写入 media_refresh_jobs
	req("POST", "/api/telegram/dialogs/refresh", "", true)
	srcPayload, _ := json.Marshal(M{"peer_key": "channel:1", "media_mode": "flat", "target_dir": shareA})
	req("POST", "/api/sources", string(srcPayload), true)
	req("POST", "/api/scans", `{"source_id":1,"mode":"msg_id_range","from_id":1,"to_id":1}`, true)
	if err := srv.scanner.Step(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := srv.dl.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	// 第一次执行回调遇到 500 -> 任务应保持 pending 并记录错误
	srv.processDueMediaRefresh(ctx)
	t1, _ := srv.db.Task(1)
	if t1.MediaRefreshState != "pending" || t1.MediaRefreshError == "" {
		t.Fatalf("expected pending state with retry error after 500: %+v", t1)
	}

	// 通过手动重发将任务刷新置为立即可执行，第二次回调返回 200 -> 变为 sent
	req("POST", "/api/tasks/1/refresh-media", "", true)
	srv.processDueMediaRefresh(ctx)
	t1, _ = srv.db.Task(1)
	if t1.MediaRefreshState != "sent" || t1.MediaRefreshedAt == nil {
		t.Fatalf("expected sent state after successful callback: %+v", t1)
	}

	// 检查 /api/health 与 /api/dashboard 的五维健康与引导状态
	health := req("GET", "/api/health", "", true)
	comps, ok := health["components"].(M)
	if !ok {
		t.Fatalf("missing components in /api/health: %+v", health)
	}
	for _, k := range []string{"engine", "proxy", "telegram", "storage", "queue"} {
		if _, exists := comps[k]; !exists {
			t.Fatalf("missing health component %s: %+v", k, comps)
		}
	}
	dash := req("GET", "/api/dashboard", "", true)
	if _, ok := dash["onboarding"].(M); !ok {
		t.Fatalf("missing onboarding in /api/dashboard: %+v", dash)
	}
}

func TestQuickLinkAliasUsernameResolution(t *testing.T) {
	srv, m, _, _ := newFullTestServer(t)
	req := authedClient(t, srv)
	req("POST", "/api/telegram/dialogs/refresh", "", true)

	// 模拟频道同时绑定主用户名 @demo_channel 与别名 @alias_channel：
	// 本地对话缓存只有主用户名，解析别名链接时应通过 Export(ChatArg) 回退并映射回已缓存频道。
	m.ExportHook = func(_ context.Context, _ string, r engine.ExportRequest) (engine.ExportResult, error) {
		if r.PeerKey == "" && r.ChatArg == "alias_channel" {
			return engine.ExportResult{
				DialogID: 1,
				Messages: m.Messages["channel:1"],
			}, nil
		}
		return engine.ExportResult{}, errors.New("dialog not found")
	}

	parsed := req("POST", "/api/quick-download/parse", `{"links":"https://t.me/alias_channel/1?single","allow_partial":true}`, true)
	items, ok := parsed["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("expected 1 parsed item for alias username, got %+v", parsed)
	}
	item := items[0].(M)
	if item["peer_key"] != "channel:1" {
		t.Fatalf("expected resolved peer_key channel:1, got %+v", item["peer_key"])
	}
	if item["channel_title"] != m.Dialogs[0].Title {
		t.Fatalf("expected cached channel_title %q, got %+v", m.Dialogs[0].Title, item["channel_title"])
	}
	if parsed["failed_count"] != float64(0) {
		t.Fatalf("expected 0 failures, got %+v", parsed)
	}

	// 确实无法访问/不存在的用户名仍应报错
	bad := req("POST", "/api/quick-download/parse", `{"links":"https://t.me/no_such_channel/1","allow_partial":true}`, true)
	if bad["failed_count"] != float64(1) {
		t.Fatalf("expected 1 failure for inaccessible username, got %+v", bad)
	}
}
