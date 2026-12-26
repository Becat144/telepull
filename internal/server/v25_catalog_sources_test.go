package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func newV25CatalogFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, "development")
	f.setup()
	// 停止后台自动轮询与下载循环，保证测试按显式单步确定性验证。
	f.mu.Lock()
	f.stopWorkers()
	f.mu.Unlock()
	return f
}

func (f *fixture) reqJSON(method, path string, payload any, wantStatus int) M {
	f.Helper()
	body := ""
	if payload != nil {
		switch v := payload.(type) {
		case string:
			body = v
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				f.Fatalf("marshal %s %s: %v", method, path, err)
			}
			body = string(raw)
		}
	}
	resBody := f.request(method, path, body, wantStatus)
	var out M
	if strings.TrimSpace(resBody) != "" {
		if err := json.Unmarshal([]byte(resBody), &out); err != nil {
			f.Fatalf("unmarshal %s %s (%s): %v", method, path, resBody, err)
		}
	}
	return out
}

func waitForJobCompleted(t *testing.T, f *fixture, jobID string) M {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		res := f.reqJSON("GET", "jobs/"+jobID, nil, 200)
		state, _ := res["state"].(string)
		switch state {
		case "completed":
			return res
		case "failed", "cancelled":
			t.Fatalf("job %s ended in %s: %+v", jobID, state, res)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s", jobID)
	return nil
}

func waitForSelectionPlanReady(t *testing.T, f *fixture, planID string) M {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		res := f.reqJSON("GET", "selection-plans/"+planID, nil, 200)
		state, _ := res["state"].(string)
		switch state {
		case "ready":
			return res
		case "failed":
			t.Fatalf("selection plan %s failed: %+v", planID, res)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for selection plan %s", planID)
	return nil
}

// TestV25CatalogSources_TopicsSendersAdPolicyAndSkips 覆盖 #11 话题链接解析与范围、#12 发送人过滤、
// #24/#26 物理过滤原因、#28 已跳过视频列表与放宽补下、#30 广告策略保存与只读试跑。
func TestV25CatalogSources_TopicsSendersAdPolicyAndSkips(t *testing.T) {
	f := newV25CatalogFixture(t)

	// 1. #11 话题消息链接解析与非法链接拦截
	parsed := f.reqJSON("POST", "sources/parse-topic", M{"link": "https://t.me/c/123456/77/889"}, 200)
	if parsed["peer_hint"] != "channel:123456" || parsed["topic_id"] != float64(77) || parsed["msg_id"] != float64(889) {
		t.Fatalf("unexpected private topic parse result: %+v", parsed)
	}
	pubParsed := f.reqJSON("POST", "sources/parse-topic", M{"link": "https://t.me/fnos_forum/18/456"}, 200)
	if pubParsed["peer_hint"] != "fnos_forum" || pubParsed["topic_id"] != float64(18) || pubParsed["msg_id"] != float64(456) {
		t.Fatalf("unexpected public topic parse result: %+v", pubParsed)
	}
	for _, bad := range []string{"", "https://example.com/c/123456/77/889", "https://t.me/c/notnum/77/889", "https://t.me/c/123456/-5/10"} {
		f.reqJSON("POST", "sources/parse-topic", M{"link": bad}, 400)
	}

	// 2. #11/#12/#24/#26 创建并更新带话题与发送人范围及格式/横竖屏过滤的订阅源
	f.mock.Dialogs = append(f.mock.Dialogs, engine.Dialog{
		PeerKey: "chat:202", PeerType: "chat", RawPeerID: 202, TDLChatArg: "202", Title: "论坛资源群",
	})
	f.reqJSON("POST", "telegram/dialogs/refresh", M{}, 200)

	// 非法 scope 字段应被 400 拦截
	f.reqJSON("POST", "sources", M{
		"peer_key": "chat:202",
		"scope":    M{"topic_ids": []int64{77}, "unknown_topic_policy": "invalid_policy"},
	}, 400)
	f.reqJSON("POST", "sources", M{
		"peer_key": "chat:202",
		"scope":    M{"allow_senders": []string{"invalid_sender_key"}},
	}, 400)

	createdSrc := f.reqJSON("POST", "sources", M{
		"peer_key":          "chat:202",
		"title":             "论坛资源群",
		"target_dir":        f.cfg.DefaultTarget,
		"media_mode":        "flat",
		"poll_interval_sec": 120,
		"filter_rules": M{
			"min_size_mb":      5,
			"min_duration_sec": 120,
			"orientation":      "landscape",
			"extensions_deny":  []string{"avi"},
		},
		"scope": M{
			"topic_ids":            []int64{77, 88},
			"include_general":      false,
			"unknown_topic_policy": "skip",
			"allow_senders":        []string{"user:101", "user:777"},
			"deny_senders":         []string{"user:999"},
		},
	}, 200)
	srcID := int64(createdSrc["id"].(float64))
	if srcID <= 0 {
		t.Fatalf("expected valid source id: %+v", createdSrc)
	}

	// 更新 scope 验证持久化
	updatedSrc := f.reqJSON("PUT", fmt.Sprintf("sources/%d", srcID), M{
		"scope": M{
			"topic_ids":            []int64{77},
			"include_general":      false,
			"unknown_topic_policy": "skip",
			"allow_senders":        []string{"user:101", "user:777"},
			"deny_senders":         []string{"user:999"},
		},
	}, 200)
	scopeOut := updatedSrc["scope"].(M)
	if scopeOut["unknown_topic_policy"] != "skip" || len(scopeOut["topic_ids"].([]any)) != 1 {
		t.Fatalf("scope not persisted properly: %+v", scopeOut)
	}

	// 3. #30 广告策略保存与试跑预览（推广词+外链命中 review/skip，可信发送人与可信域名豁免）
	now := time.Now().Unix()
	f.mock.Messages["chat:202"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{
			MsgID: 10, Date: now - 30, Video: true, FileName: "promo_deal.mp4",
			Caption:     "限时秒杀福利 https://spam-shop.example.net/deal",
			Size:        12 << 20, DurationSec: 180, Width: 1920, Height: 1080,
			TopicID:     77, SenderKind: "user", SenderID: 101, SenderName: "普通成员",
			DCID:        5, DocumentID: 20210,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 11, Date: now - 25, Video: true, FileName: "vip_notice.mp4",
			Caption:     "限时秒杀内部回放 https://spam-shop.example.net/vip",
			Size:        12 << 20, DurationSec: 180, Width: 1920, Height: 1080,
			TopicID:     77, SenderKind: "user", SenderID: 777, SenderName: "置顶助教",
			DCID:        5, DocumentID: 20211,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 12, Date: now - 20, Video: true, FileName: "lecture01.mp4",
			Caption:     "第一章公开课讲义 https://docs.trusted.org/course/1",
			Size:        16 << 20, DurationSec: 300, Width: 1920, Height: 1080,
			TopicID:     77, SenderKind: "user", SenderID: 101, SenderName: "普通成员",
			DCID:        5, DocumentID: 20212,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 21, Date: now - 15, Video: true, FileName: "short_highlight.mp4",
			Caption:     "精彩花絮片段",
			Size:        10 << 20, DurationSec: 25, Width: 1920, Height: 1080,
			TopicID:     77, SenderKind: "user", SenderID: 101, SenderName: "普通成员",
			DCID:        5, DocumentID: 20221,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 22, Date: now - 10, Video: true, FileName: "archive_old.avi",
			Caption:     "旧版录屏归档",
			Size:        12 << 20, DurationSec: 240, Width: 1920, Height: 1080,
			TopicID:     77, SenderKind: "user", SenderID: 101, SenderName: "普通成员",
			DCID:        5, DocumentID: 20222,
		}},
	}

	adSaved := f.reqJSON("PUT", fmt.Sprintf("sources/%d/ad-policy", srcID), M{
		"mode":            "review",
		"threshold":       2,
		"promo_keywords":  []string{"秒杀", "福利"},
		"trusted_domains": []string{"trusted.org"},
		"trusted_senders": []string{"user:777"},
	}, 200)
	if adSaved["mode"] != "review" || adSaved["threshold"] != float64(2) {
		t.Fatalf("unexpected saved ad policy: %+v", adSaved)
	}
	adLoaded := f.reqJSON("GET", fmt.Sprintf("sources/%d/ad-policy", srcID), nil, 200)
	if adLoaded["mode"] != "review" {
		t.Fatalf("unexpected loaded ad policy: %+v", adLoaded)
	}

	previewReview := f.reqJSON("POST", "ad-policy/preview", M{"source_id": srcID, "sample_size": 50}, 200)
	if previewReview["scanned"] != float64(5) || previewReview["flagged"] != float64(1) {
		t.Fatalf("expected 5 scanned and only msg 10 flagged, got: %+v", previewReview)
	}
	flaggedItem := previewReview["items"].([]any)[0].(M)
	if flaggedItem["msg_id"] != float64(10) || flaggedItem["skip_reason"] != string(ruleengine.SkipAdReview) || flaggedItem["score"] != float64(2) {
		t.Fatalf("unexpected flagged review item: %+v", flaggedItem)
	}

	previewSkip := f.reqJSON("POST", "ad-policy/preview", M{
		"source_id": srcID,
		"policy": M{
			"mode":            "skip",
			"threshold":       2,
			"promo_keywords":  []string{"秒杀"},
			"trusted_domains": []string{"trusted.org"},
			"trusted_senders": []string{"user:777"},
		},
	}, 200)
	skipItem := previewSkip["items"].([]any)[0].(M)
	if skipItem["msg_id"] != float64(10) || skipItem["skip_reason"] != string(ruleengine.SkipAdFiltered) {
		t.Fatalf("expected skip mode to produce ad_filtered on msg 10, got: %+v", skipItem)
	}

	// 4. #28 跳过记录查询、放宽条件补下与清空
	accountID := f.extAccountID()
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		if err := tx.UpsertSkipEvent(store.SkipEvent{
			AccountID: accountID, SourceID: srcID, PeerKey: "chat:202", MsgID: 21,
			FileName: "short_highlight.mp4", CaptionExcerpt: "精彩花絮片段",
			Size: 10 << 20, DurationSec: 25, Width: 1920, Height: 1080,
			Reason: string(ruleengine.SkipTooShort), RuleRev: "rev1", DetailsJSON: `{"min_duration":120,"actual":25}`,
		}); err != nil {
			return err
		}
		return tx.UpsertSkipEvent(store.SkipEvent{
			AccountID: accountID, SourceID: srcID, PeerKey: "chat:202", MsgID: 22,
			FileName: "archive_old.avi", CaptionExcerpt: "旧版录屏归档",
			Size: 12 << 20, DurationSec: 240, Width: 1920, Height: 1080,
			Reason: string(ruleengine.SkipExtension), RuleRev: "rev1", DetailsJSON: `{"ext":"avi"}`,
		})
	}); err != nil {
		t.Fatalf("seed skip_events: %v", err)
	}

	skipsRes := f.reqJSON("GET", "skips", nil, 200)
	if skipsRes["total"] != float64(2) {
		t.Fatalf("expected 2 skip events, got: %+v", skipsRes)
	}
	var shortSkipID int64
	for _, raw := range skipsRes["items"].([]any) {
		row := raw.(M)
		if row["msg_id"] == float64(21) {
			shortSkipID = int64(row["id"].(float64))
		}
	}
	if shortSkipID <= 0 {
		t.Fatalf("missing msg 21 skip event in %+v", skipsRes)
	}

	// 不放宽过滤条件时仍被 too_short 拦截（409）
	f.reqJSON("POST", fmt.Sprintf("skips/%d/retry", shortSkipID), M{}, 409)

	// 开启 relax_filters: true 时一次性放宽过滤入队并移除该跳过记录
	retryOut := f.reqJSON("POST", fmt.Sprintf("skips/%d/retry", shortSkipID), M{"relax_filters": true}, 200)
	taskID := int64(retryOut["task_id"].(float64))
	if retryOut["ok"] != true || taskID <= 0 {
		t.Fatalf("expected task enqueued on relaxed retry: %+v", retryOut)
	}
	task, err := f.db.Task(taskID)
	if err != nil || task.MsgID != 21 || task.Status != "pending" {
		t.Fatalf("unexpected task after skip retry: %+v (err=%v)", task, err)
	}

	afterRetry := f.reqJSON("GET", "skips", nil, 200)
	if afterRetry["total"] != float64(1) {
		t.Fatalf("expected 1 remaining skip event after retry, got: %+v", afterRetry)
	}

	cleared := f.reqJSON("DELETE", "skips", nil, 200)
	if cleared["deleted"] != float64(1) {
		t.Fatalf("expected 1 skip event deleted, got: %+v", cleared)
	}
	emptySkips := f.reqJSON("GET", "skips", nil, 200)
	if emptySkips["total"] != float64(0) {
		t.Fatalf("expected 0 skip events after clear, got: %+v", emptySkips)
	}
}

// TestV25CatalogSources_CatalogSearchAndSelectionPlans 覆盖 #14 频道资源目录同步与缓存清理、
// #15 多订阅源中文与 #标签联合搜索、#07 选择计划构建/反选/匹配全选/按 key 勾选/幂等提交/冲突/过期。
func TestV25CatalogSources_CatalogSearchAndSelectionPlans(t *testing.T) {
	f := newV25CatalogFixture(t)

	f.reqJSON("POST", "telegram/dialogs/refresh", M{}, 200)
	now := time.Now().Unix()
	f.mock.Messages["channel:1"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{
			MsgID: 101, Date: now - 300, Video: true, FileName: "cosmos_ep1.mp4",
			Caption:     "宇宙时空之旅第一集 #纪录片 #4K",
			Size:        20 << 20, DurationSec: 120, Width: 3840, Height: 2160,
			TopicID:     12, SenderKind: "user", SenderID: 301, SenderName: "纪录片UP主",
			DCID:        5, DocumentID: 9101,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 102, Date: now - 200, Video: true, FileName: "street_food.mp4",
			Caption:     "深夜街头美食探店 #美食 #探店",
			Size:        15 << 20, DurationSec: 90, Width: 1920, Height: 1080,
			TopicID:     13, SenderKind: "user", SenderID: 302, SenderName: "美食达人",
			DCID:        5, DocumentID: 9102,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 103, Date: now - 100, Video: true, FileName: "tiny_preview.mp4",
			Caption:     "宇宙时空预告短片 #纪录片",
			Size:        2 << 20, DurationSec: 5, Width: 1280, Height: 720, // 低于默认 5MB/10s，用于验证 skipped 与 matched 区分
			TopicID:     12, SenderKind: "user", SenderID: 301, SenderName: "纪录片UP主",
			DCID:        5, DocumentID: 9103,
		}},
	}

	srcRes := f.reqJSON("POST", "sources", M{
		"peer_key":          "channel:1",
		"title":             "演示频道",
		"target_dir":        f.cfg.DefaultTarget,
		"media_mode":        "flat",
		"poll_interval_sec": 120,
	}, 200)
	srcID := int64(srcRes["id"].(float64))

	// 固定初始监听水位，验证 catalog/sync 不会推进订阅水位
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.AdvanceWatermark(srcID, 50)
	}); err != nil {
		t.Fatalf("set initial watermark: %v", err)
	}

	// 1. #14 目录同步 + #12 发送人聚合 + #15 中文与 #标签 搜索
	syncOut := f.reqJSON("POST", "catalog/sync", M{"source_ids": []int64{srcID}, "recent": 100}, 200)
	waitForJobCompleted(t, f, syncOut["job_id"].(string))

	srcAfterSync, err := f.db.Source(srcID)
	if err != nil || srcAfterSync.LastSeenMsgID != 50 {
		t.Fatalf("catalog sync must not advance source watermark, got LastSeenMsgID=%d err=%v", srcAfterSync.LastSeenMsgID, err)
	}

	sendersOut := f.reqJSON("GET", fmt.Sprintf("sources/%d/senders", srcID), nil, 200)
	if sendersOut["admins_supported"] != false || len(sendersOut["items"].([]any)) != 2 {
		t.Fatalf("expected 2 aggregated senders with admins_supported=false, got: %+v", sendersOut)
	}

	catItems := f.reqJSON("GET", "catalog/items", nil, 200)
	if catItems["total"] != float64(3) {
		t.Fatalf("expected 3 catalog items indexed, got: %+v", catItems)
	}
	var cosmosCatalogID int64
	for _, raw := range catItems["items"].([]any) {
		row := raw.(M)
		if row["msg_id"] == float64(101) {
			cosmosCatalogID = int64(row["id"].(float64))
		}
	}
	if cosmosCatalogID <= 0 {
		t.Fatalf("missing msg 101 in catalog items: %+v", catItems)
	}

	// 中文子串检索
	zhSearch := f.reqJSON("GET", "catalog/search?q="+url.QueryEscape("宇宙时空"), nil, 200)
	if zhSearch["total"] != float64(2) {
		t.Fatalf("expected 2 items matching Chinese substring 宇宙时空, got: %+v", zhSearch)
	}
	// #标签 检索
	tagSearch := f.reqJSON("GET", "catalog/search?q="+url.QueryEscape("#美食"), nil, 200)
	if tagSearch["total"] != float64(1) || tagSearch["items"].([]any)[0].(M)["msg_id"] != float64(102) {
		t.Fatalf("expected only msg 102 matching #美食, got: %+v", tagSearch)
	}

	// 2. #07 选择计划（source 模式 + catalog 模式）、select（全选匹配、反选、指定 keys）与幂等 commit
	catPlanCreate := f.reqJSON("POST", "selection-plans", M{
		"mode":             "catalog",
		"catalog_item_ids": []int64{cosmosCatalogID},
	}, 200)
	catPlanReady := waitForSelectionPlanReady(t, f, catPlanCreate["plan_id"].(string))
	if catPlanReady["total_items"] != float64(1) || catPlanReady["matched_items"] != float64(1) {
		t.Fatalf("unexpected catalog selection plan header: %+v", catPlanReady)
	}

	srcPlanCreate := f.reqJSON("POST", "selection-plans", M{
		"source_id": srcID,
		"mode":      "recent_n",
		"recent":    10,
	}, 200)
	planID := srcPlanCreate["plan_id"].(string)
	planHead := waitForSelectionPlanReady(t, f, planID)
	if planHead["total_items"] != float64(3) || planHead["matched_items"] != float64(2) {
		t.Fatalf("expected 3 total and 2 matched items in source selection plan, got: %+v", planHead)
	}

	itemsRes := f.reqJSON("GET", fmt.Sprintf("selection-plans/%s/items", planID), nil, 200)
	rawItems := itemsRes["items"].([]any)
	if len(rawItems) != 3 {
		t.Fatalf("expected 3 plan items, got: %+v", itemsRes)
	}
	var key101, key102, key103 string
	for _, raw := range rawItems {
		it := raw.(M)
		switch it["msg_id"] {
		case float64(101):
			key101 = it["id"].(string)
		case float64(102):
			key102 = it["id"].(string)
		case float64(103):
			key103 = it["id"].(string)
		}
	}
	if key101 == "" || key102 == "" || key103 == "" {
		t.Fatalf("missing expected item keys: 101=%q 102=%q 103=%q", key101, key102, key103)
	}

	// 推荐匹配全选（101、102 选中 -> 2 项）
	selMatched := f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/select", planID), M{"select_all_matched": true}, 200)
	if selMatched["selected_count"] != float64(2) {
		t.Fatalf("expected 2 matched items selected, got: %+v", selMatched)
	}
	// 反选（仅 103 选中 -> 1 项）
	selInvert := f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/select", planID), M{"invert": true}, 200)
	if selInvert["selected_count"] != float64(1) {
		t.Fatalf("expected 1 item after invert, got: %+v", selInvert)
	}
	// 按 keys 精确取消 103 并勾选 101、102
	f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/select", planID), M{"item_ids": []string{key103}, "selected": false}, 200)
	selKeys := f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/select", planID), M{"item_ids": []string{key101, key102}, "selected": true}, 200)
	if selKeys["selected_count"] != float64(2) {
		t.Fatalf("expected 2 items selected by explicit item_ids, got: %+v", selKeys)
	}
	commitRev := int64(selKeys["revision"].(float64))

	// 首次提交入队
	commit1 := f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/commit", planID), M{
		"request_id": "sel-commit-req-1",
		"revision":   commitRev,
	}, 200)
	if commit1["added"] != float64(2) || commit1["stale"] != float64(0) {
		t.Fatalf("expected 2 added and 0 stale tasks, got: %+v", commit1)
	}
	pendingBefore, err := f.db.Tasks("pending", 20)
	if err != nil || len(pendingBefore) != 2 {
		t.Fatalf("expected 2 pending tasks in DB, got %d (err=%v)", len(pendingBefore), err)
	}

	// 重复相同 (request_id, revision) 原样重放回执，绝不产生重复任务
	commitReplay := f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/commit", planID), M{
		"request_id": "sel-commit-req-1",
		"revision":   commitRev,
	}, 200)
	if commitReplay["added"] != float64(2) {
		t.Fatalf("expected idempotent replay receipt, got: %+v", commitReplay)
	}
	pendingAfterReplay, err := f.db.Tasks("pending", 20)
	if err != nil || len(pendingAfterReplay) != 2 {
		t.Fatalf("expected task count unchanged (2) on replay, got %d (err=%v)", len(pendingAfterReplay), err)
	}

	// 复用同一 request_id 但载荷不同返回 409
	f.reqJSON("POST", fmt.Sprintf("selection-plans/%s/commit", planID), M{
		"request_id":    "sel-commit-req-1",
		"revision":      commitRev,
		"relax_filters": true,
	}, 409)

	// 提交已过期的选择计划返回 410
	expiredPlanID := catPlanCreate["plan_id"].(string)
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		p := store.Plan{
			ID:          "expired-selection-plan",
			AccountID:   f.extAccountID(),
			Kind:        "selection",
			Revision:    1,
			ExpiresAt:   time.Now().Unix() - 60,
			PayloadJSON: `{"state":"ready"}`,
		}
		return tx.CreatePlan(&p, nil)
	}); err != nil {
		t.Fatalf("create expired plan: %v", err)
	}
	_ = expiredPlanID
	f.reqJSON("POST", "selection-plans/expired-selection-plan/commit", M{
		"request_id": "expired-commit-req",
		"revision":   1,
	}, 410)

	// 3. #14 清空目录缓存不影响 downloaded_index 与 assets
	accountID := f.extAccountID()
	var seededAssetID int64
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		dl := store.Downloaded{
			AccountID: accountID, PeerKey: "channel:1", MsgID: 101,
			TGFileUniqueID: "5:9101", FinalPath: filepath.Join(f.cfg.DefaultTarget, "cosmos_ep1.mp4"),
			FileSize: 20 << 20, CreatedAt: now,
		}
		if err := tx.SaveDownloaded(&dl); err != nil {
			return err
		}
		asset := store.Asset{
			AccountID: accountID, SourceID: srcID, PeerKey: "channel:1", MsgID: 101,
			Kind: "video", RootID: "root0", RelativePath: "cosmos_ep1.mp4",
			FinalPath: dl.FinalPath, Size: 20 << 20, State: "present",
		}
		if err := tx.UpsertAsset(&asset); err != nil {
			return err
		}
		seededAssetID = asset.ID
		return nil
	}); err != nil {
		t.Fatalf("seed downloaded_index and assets: %v", err)
	}

	clearRes := f.reqJSON("DELETE", "catalog/cache", nil, 200)
	if clearRes["deleted"] != float64(3) {
		t.Fatalf("expected 3 catalog items deleted, got: %+v", clearRes)
	}
	if afterClear := f.reqJSON("GET", "catalog/items", nil, 200); afterClear["total"] != float64(0) {
		t.Fatalf("expected empty catalog after cache clear, got: %+v", afterClear)
	}
	if okDL, err := f.db.MessageDownloaded(accountID, "channel:1", 101); err != nil || !okDL {
		t.Fatalf("downloaded_index must survive catalog cache clear: ok=%v err=%v", okDL, err)
	}
	if gotAsset, err := f.db.GetAsset(seededAssetID); err != nil || gotAsset.ID != seededAssetID {
		t.Fatalf("assets must survive catalog cache clear: %+v err=%v", gotAsset, err)
	}
}

// TestV25CatalogSources_RepliesAndMessageRevisions 覆盖 #13 评论区视频扫描入队与追踪、
// #16 消息编辑回查（有变更记录、无变更零噪音）及修订应用。
func TestV25CatalogSources_RepliesAndMessageRevisions(t *testing.T) {
	f := newV25CatalogFixture(t)

	f.reqJSON("POST", "telegram/dialogs/refresh", M{}, 200)
	now := time.Now().Unix()
	f.mock.Messages["channel:1"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{
			MsgID: 301, Date: now - 120, Video: true, FileName: "main_post1.mp4",
			Caption: "主帖原始文案 #合集", Size: 12 << 20, DurationSec: 60, Width: 1920, Height: 1080,
			DCID: 5, DocumentID: 3101,
		}},
		{RawMessage: ruleengine.RawMessage{
			MsgID: 302, Date: now - 60, Video: true, FileName: "main_post2.mp4",
			Caption: "未改动主帖文案 #纪录片", Size: 14 << 20, DurationSec: 80, Width: 1920, Height: 1080,
			DCID: 5, DocumentID: 3102,
		}},
	}
	f.mock.Replies = map[string]map[int64][]engine.Message{
		"channel:1": {
			301: {
				{RawMessage: ruleengine.RawMessage{
					MsgID: 9001, Date: now - 50, Caption: "普通文字评论，不含视频",
				}},
				{RawMessage: ruleengine.RawMessage{
					MsgID: 9002, Date: now - 40, Video: true, FileName: "reply_bonus_1.mp4",
					Caption: "评论区补充机位一 #花絮", Size: 10 << 20, DurationSec: 35, Width: 1920, Height: 1080,
					DCID: 5, DocumentID: 99002,
				}},
				{RawMessage: ruleengine.RawMessage{
					MsgID: 9003, Date: now - 30, Video: true, FileName: "reply_bonus_2.mp4",
					Caption: "评论区补充机位二 #花絮", Size: 11 << 20, DurationSec: 45, Width: 1920, Height: 1080,
					DCID: 5, DocumentID: 99003,
				}},
			},
		},
	}

	srcRes := f.reqJSON("POST", "sources", M{
		"peer_key":          "channel:1",
		"title":             "演示频道",
		"target_dir":        f.cfg.DefaultTarget,
		"media_mode":        "flat",
		"poll_interval_sec": 120,
	}, 200)
	srcID := int64(srcRes["id"].(float64))

	// 1. #13 配置评论区追踪并扫描评论视频入队
	f.reqJSON("PUT", fmt.Sprintf("sources/%d/replies", srcID), M{
		"enabled":          true,
		"max_posts":        10,
		"lookback_days":    7,
		"budget_per_round": 10,
	}, 200)
	scanOut := f.reqJSON("POST", fmt.Sprintf("sources/%d/replies/scan", srcID), M{"post_id": 301}, 200)
	if scanOut["supported"] != true || scanOut["scanned_posts"] != float64(1) || scanOut["matched_videos"] != float64(2) {
		t.Fatalf("unexpected reply scan result: %+v", scanOut)
	}

	replyCfg := f.reqJSON("GET", fmt.Sprintf("sources/%d/replies", srcID), nil, 200)
	watches := replyCfg["watches"].([]any)
	if len(watches) != 1 || watches[0].(M)["cursor"] != float64(9003) {
		t.Fatalf("expected reply watch cursor advanced to 9003, got: %+v", replyCfg)
	}
	replyTasks, err := f.db.Tasks("pending", 10)
	if err != nil || len(replyTasks) != 2 {
		t.Fatalf("expected 2 reply video tasks enqueued, got %d (err=%v)", len(replyTasks), err)
	}

	// 2. #16 消息编辑追踪：入队 301 与 302 后，仅修改 301 的文案，302 保持不变
	accountID := f.extAccountID()
	var task301ID int64
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		id1, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: srcID, AccountID: accountID, PeerKey: "channel:1", MsgID: 301,
			TGFileUniqueID: "5:3101", FileName: "main_post1.mp4", FileSize: 12 << 20,
			DurationSec: 60, Width: 1920, Height: 1080, Caption: "主帖原始文案 #合集", MsgDate: now - 120,
			MatchedTagsJSON: "[]", NFOGenresJSON: "[]", ExtraTagsJSON: "[]",
		}})
		if err != nil {
			return err
		}
		task301ID = id1
		_, err = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			SourceID: srcID, AccountID: accountID, PeerKey: "channel:1", MsgID: 302,
			TGFileUniqueID: "5:3102", FileName: "main_post2.mp4", FileSize: 14 << 20,
			DurationSec: 80, Width: 1920, Height: 1080, Caption: "未改动主帖文案 #纪录片", MsgDate: now - 60,
			MatchedTagsJSON: "[]", NFOGenresJSON: "[]", ExtraTagsJSON: "[]",
		}})
		return err
	}); err != nil {
		t.Fatalf("seed main post tasks: %v", err)
	}

	// 模拟 Telegram 端仅编辑了消息 #301 的文案，消息 #302 完全未变
	f.mock.Messages["channel:1"][0].Caption = "主帖精校新版文案 #4K收藏"
	f.mock.Messages["channel:1"][0].EditDate = now

	recheck1 := f.reqJSON("POST", fmt.Sprintf("sources/%d/recheck", srcID), M{"recent": 50}, 200)
	if recheck1["scanned"] != float64(2) || recheck1["changed"] != float64(1) {
		t.Fatalf("expected 2 scanned and only 1 changed (no noise for unchanged msg 302), got: %+v", recheck1)
	}
	// 紧接着再次复查，没有任何新编辑时应为 0 新增噪音
	recheck2 := f.reqJSON("POST", fmt.Sprintf("sources/%d/recheck", srcID), M{"recent": 50}, 200)
	if recheck2["changed"] != float64(0) {
		t.Fatalf("expected 0 changed on repeat recheck without edits, got: %+v", recheck2)
	}

	revs := f.reqJSON("GET", fmt.Sprintf("message-revisions?source_id=%d", srcID), nil, 200)
	if revs["total"] != float64(1) {
		t.Fatalf("expected exactly 1 message_revisions row, got: %+v", revs)
	}
	revItem := revs["items"].([]any)[0].(M)
	revID := int64(revItem["id"].(float64))
	if revItem["msg_id"] != float64(301) || revItem["old_caption"] != "主帖原始文案 #合集" ||
		revItem["new_caption"] != "主帖精校新版文案 #4K收藏" || revItem["change_kind"] != "caption" || revItem["status"] != "pending" {
		t.Fatalf("unexpected revision view: %+v", revItem)
	}

	// 应用修订到等待中的任务
	applyRes := f.reqJSON("POST", fmt.Sprintf("message-revisions/%d/apply", revID), M{"action": "update_pending"}, 200)
	if applyRes["ok"] != true || int64(applyRes["task_id"].(float64)) != task301ID {
		t.Fatalf("unexpected revision apply response: %+v", applyRes)
	}
	updatedTask, err := f.db.Task(task301ID)
	if err != nil || updatedTask.Caption != "主帖精校新版文案 #4K收藏" {
		t.Fatalf("expected task 301 caption updated in DB, got %+v (err=%v)", updatedTask, err)
	}
	appliedRevs := f.reqJSON("GET", fmt.Sprintf("message-revisions?source_id=%d&status=applied", srcID), nil, 200)
	if appliedRevs["total"] != float64(1) {
		t.Fatalf("expected revision marked applied, got: %+v", appliedRevs)
	}
}

// TestV25CatalogSources_SavedCommandsAndBotRemote 覆盖 #17 收藏夹指令开关、执行与回执、
// #18 Telegram Bot 遥控配置、本地 Bot API 桩探测及 Token 绝不明文泄露。
func TestV25CatalogSources_SavedCommandsAndBotRemote(t *testing.T) {
	f := newV25CatalogFixture(t)

	// 1. #17 收藏夹指令配置与执行
	savedPut := f.reqJSON("PUT", "commands/saved", M{
		"enabled":      true,
		"allow_pause":  true,
		"allow_resume": true,
		"allow_status": true,
		"min_msg_id":   500,
	}, 200)
	if savedPut["enabled"] != true || savedPut["min_msg_id"] != float64(500) {
		t.Fatalf("unexpected saved commands config: %+v", savedPut)
	}

	if f.paused.Load() {
		t.Fatalf("expected server initially unpaused")
	}
	f.executeSavedCommand("#暂停", 999)
	if !f.paused.Load() {
		t.Fatalf("expected #暂停 to pause downloads")
	}
	f.executeSavedCommand("#状态", 1000)
	if !f.paused.Load() {
		t.Fatalf("expected #状态 not to alter pause state")
	}
	f.executeSavedCommand("#继续", 1001)
	if f.paused.Load() {
		t.Fatalf("expected #继续 to resume downloads")
	}

	savedGet := f.reqJSON("GET", "commands/saved", nil, 200)
	receipts := savedGet["recent_receipts"].([]any)
	if len(receipts) != 3 {
		t.Fatalf("expected 3 saved command receipts, got: %+v", savedGet)
	}
	seenActions := map[string]bool{}
	for _, raw := range receipts {
		r := raw.(M)
		if r["ok"] != true {
			t.Fatalf("expected ok=true on saved command receipt: %+v", r)
		}
		seenActions[r["action"].(string)] = true
	}
	for _, want := range []string{"pause", "status", "resume"} {
		if !seenActions[want] {
			t.Fatalf("missing saved command receipt action %q in %+v", want, receipts)
		}
	}

	// 2. #18 Telegram Bot 遥控（本地 Bot API 桩 + 密文落库零明文泄露校验）
	const secretToken = "123456:ABCDEF-secret"
	stopBotSrv := make(chan struct{})
	botSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/bot" + secretToken + "/getWebhookInfo":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"url":""}}`))
		case "/bot" + secretToken + "/getMe":
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":123456,"is_bot":true,"username":"fnos_test_bot"}}`))
		case "/bot" + secretToken + "/getUpdates":
			select {
			case <-r.Context().Done():
			case <-stopBotSrv:
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"ok":false,"description":"not found"}`))
		}
	}))
	origBotBase := telegramBotAPIBase
	telegramBotAPIBase = botSrv.URL
	t.Cleanup(func() {
		close(stopBotSrv)
		f.stopBotWorker()
		botSrv.CloseClientConnections()
		botSrv.Close()
		telegramBotAPIBase = origBotBase
	})

	putPayload, _ := json.Marshal(M{
		"enabled":          true,
		"bot_token":        secretToken,
		"allowed_user_ids": []int64{888888},
		"allow_write":      true,
		"profile_binding":  "default",
	})
	putRawBody := f.request("PUT", "commands/bot", string(putPayload), 200)
	if strings.Contains(putRawBody, secretToken) || strings.Contains(putRawBody, "ABCDEF-secret") {
		t.Fatalf("PUT /api/commands/bot leaked plaintext token: %s", putRawBody)
	}

	statusRawBody := f.request("GET", "commands/bot/status", "", 200)
	if strings.Contains(statusRawBody, secretToken) || strings.Contains(statusRawBody, "ABCDEF-secret") {
		t.Fatalf("GET /api/commands/bot/status leaked plaintext token: %s", statusRawBody)
	}
	var botStatus M
	if err := json.Unmarshal([]byte(statusRawBody), &botStatus); err != nil {
		t.Fatalf("unmarshal bot status: %v", err)
	}
	if botStatus["enabled"] != true || botStatus["has_token"] != true ||
		botStatus["bot_username"] != "fnos_test_bot" || botStatus["webhook_conflict"] != false {
		t.Fatalf("unexpected bot status: %+v", botStatus)
	}

	allSettings, err := f.db.Settings()
	if err != nil {
		t.Fatalf("read app_settings: %v", err)
	}
	foundEncryptedSetting := false
	for _, st := range allSettings {
		if strings.Contains(st.Value, secretToken) || strings.Contains(st.Value, "ABCDEF-secret") {
			t.Fatalf("app_settings key %q leaked plaintext bot token: %s", st.Key, st.Value)
		}
		if st.Key == "bot_remote_v1" {
			foundEncryptedSetting = true
		}
	}
	if !foundEncryptedSetting {
		t.Fatalf("expected bot_remote_v1 persisted in app_settings")
	}
}

// TestV25CatalogSources_BatchImportSourceHealthAndRuleTemplates 覆盖 #19 频道批量订阅（独立子目录、
// TDLChatArg/RawPeerID 持久化、update_existing 保留水位）、#20 失效检测（连续 3 次失效自动停用 auto_watch，
// FloodWaitError 与离线不累加）、#29 规则模板预览不写库、提交生效与单源回滚。
func TestV25CatalogSources_BatchImportSourceHealthAndRuleTemplates(t *testing.T) {
	f := newV25CatalogFixture(t)

	// 1. #19 种子两个频道对话缓存，验证预览独立子目录、提交持久化及 update_existing 保留水位
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		if err := tx.SaveDialog(store.Dialog{
			PeerKey: "channel:501", PeerType: "channel", RawPeerID: 501,
			TDLChatArg: "chat_arg_501", Title: "极客科技频道", Username: "geek_501",
		}); err != nil {
			return err
		}
		return tx.SaveDialog(store.Dialog{
			PeerKey: "channel:502", PeerType: "channel", RawPeerID: 502,
			TDLChatArg: "chat_arg_502", Title: "自然纪录频道", Username: "nature_502",
		})
	}); err != nil {
		t.Fatalf("seed dialogs: %v", err)
	}
	now := time.Now().Unix()
	f.mock.Messages["channel:501"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{MsgID: 10, Date: now, Video: true, FileName: "g1.mp4", Size: 8 << 20, DurationSec: 30, DCID: 5, DocumentID: 5010}},
	}
	f.mock.Messages["channel:502"] = []engine.Message{
		{RawMessage: ruleengine.RawMessage{MsgID: 20, Date: now, Video: true, FileName: "n1.mp4", Size: 8 << 20, DurationSec: 30, DCID: 5, DocumentID: 5020}},
	}

	previewOut := f.reqJSON("POST", "source-imports", M{
		"peer_keys":         []string{"channel:501", "channel:502"},
		"target_dir":        f.cfg.DefaultTarget,
		"media_mode":        "tvshow",
		"poll_interval_sec": 120,
		"auto_watch":        true,
		"filter_rules":      M{"min_height": 720},
		"update_existing":   false,
	}, 200)
	importPlanID := previewOut["plan_id"].(string)
	importRev := int64(previewOut["revision"].(float64))
	previewItems := previewOut["items"].([]any)
	if len(previewItems) != 2 {
		t.Fatalf("expected 2 preview items, got: %+v", previewOut)
	}
	dir1 := previewItems[0].(M)["resolved_target_dir"].(string)
	dir2 := previewItems[1].(M)["resolved_target_dir"].(string)
	if previewItems[0].(M)["valid"] != true || previewItems[1].(M)["valid"] != true {
		t.Fatalf("expected both preview items valid: %+v", previewItems)
	}
	if dir1 == dir2 || dir1 == f.cfg.DefaultTarget || dir2 == f.cfg.DefaultTarget {
		t.Fatalf("expected distinct non-overlapping subdirectories under target root, got dir1=%q dir2=%q root=%q", dir1, dir2, f.cfg.DefaultTarget)
	}
	if rel, err := filepath.Rel(dir1, dir2); err == nil && filepath.IsLocal(rel) {
		t.Fatalf("dir2 %q must not be nested under dir1 %q", dir2, dir1)
	}
	if rel, err := filepath.Rel(dir2, dir1); err == nil && filepath.IsLocal(rel) {
		t.Fatalf("dir1 %q must not be nested under dir2 %q", dir1, dir2)
	}

	commitImport := f.reqJSON("POST", fmt.Sprintf("source-imports/%s/commit", importPlanID), M{
		"request_id": "batch-import-req-1",
		"revision":   importRev,
	}, 200)
	if commitImport["created"] != float64(2) || commitImport["failed"] != float64(0) {
		t.Fatalf("expected 2 created sources, got: %+v", commitImport)
	}

	accountID := f.extAccountID()
	src501, err := f.db.SourceByPeer(accountID, "channel:501")
	if err != nil || src501.RawPeerID != 501 || src501.TDLChatArg != "chat_arg_501" || !src501.AutoWatch {
		t.Fatalf("src501 missing TDLChatArg/RawPeerID or AutoWatch: %+v (err=%v)", src501, err)
	}
	src502, err := f.db.SourceByPeer(accountID, "channel:502")
	if err != nil || src502.RawPeerID != 502 || src502.TDLChatArg != "chat_arg_502" {
		t.Fatalf("src502 missing TDLChatArg/RawPeerID: %+v (err=%v)", src502, err)
	}

	// 设置监听水位 777，验证 update_existing: true 重导时保留 LastSeenMsgID 水位
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.AdvanceWatermark(src501.ID, 777)
	}); err != nil {
		t.Fatalf("advance watermark: %v", err)
	}

	reimportPreview := f.reqJSON("POST", "source-imports", M{
		"peer_keys":         []string{"channel:501", "channel:502"},
		"target_dir":        f.cfg.DefaultTarget,
		"media_mode":        "tvshow",
		"poll_interval_sec": 180,
		"auto_watch":        true,
		"filter_rules":      M{"min_height": 1080},
		"update_existing":   true,
	}, 200)
	f.reqJSON("POST", fmt.Sprintf("source-imports/%s/commit", reimportPreview["plan_id"].(string)), M{
		"request_id": "batch-import-req-2",
		"revision":   int64(reimportPreview["revision"].(float64)),
	}, 200)

	src501Updated, err := f.db.Source(src501.ID)
	if err != nil || src501Updated.LastSeenMsgID != 777 || !src501Updated.WatermarkInitialized || src501Updated.PollIntervalSec != 180 {
		t.Fatalf("expected LastSeenMsgID=777 preserved on update_existing, got: %+v (err=%v)", src501Updated, err)
	}

	// 2. #20 失效订阅检测：FloodWaitError 与离线会话不累加 consecutive，连续 3 次 CHANNEL_INVALID 标记 dead 并关闭 auto_watch
	t.Cleanup(func() { f.mock.ExportHook = nil })

	// 第一次 CHANNEL_INVALID -> consecutive = 1
	f.mock.ExportHook = func(context.Context, string, engine.ExportRequest) (engine.ExportResult, error) {
		return engine.ExportResult{}, errors.New("RPCError 400: CHANNEL_INVALID")
	}
	hc1 := f.reqJSON("POST", fmt.Sprintf("sources/%d/health-check", src501.ID), nil, 200)
	if hc1["state"] != "dead" || hc1["consecutive"] != float64(1) {
		t.Fatalf("expected dead with consecutive=1, got: %+v", hc1)
	}

	// FloodWaitError 不得递增 consecutive（仍保持 1）
	f.mock.ExportHook = func(context.Context, string, engine.ExportRequest) (engine.ExportResult, error) {
		return engine.ExportResult{}, &engine.FloodWaitError{Wait: time.Millisecond}
	}
	hcFlood := f.reqJSON("POST", fmt.Sprintf("sources/%d/health-check", src501.ID), nil, 200)
	if hcFlood["consecutive"] != float64(1) {
		t.Fatalf("FloodWaitError must NOT increment consecutive count, got: %+v", hcFlood)
	}
	time.Sleep(3 * time.Millisecond)

	// 会话离线（s.sessions == nil）不得递增 consecutive（仍保持 1）
	f.mu.Lock()
	savedSessions := f.sessions
	f.sessions = nil
	f.mu.Unlock()
	hcOffline := f.reqJSON("POST", fmt.Sprintf("sources/%d/health-check", src501.ID), nil, 200)
	f.mu.Lock()
	f.sessions = savedSessions
	f.mu.Unlock()
	if hcOffline["state"] != "unreachable" || hcOffline["consecutive"] != float64(1) {
		t.Fatalf("offline session must report unreachable without incrementing consecutive, got: %+v", hcOffline)
	}

	// 再连续 2 次（累计 3 次）CHANNEL_INVALID -> state=dead, consecutive=3, auto_watch=false
	f.mock.ExportHook = func(context.Context, string, engine.ExportRequest) (engine.ExportResult, error) {
		return engine.ExportResult{}, errors.New("RPCError 400: CHANNEL_INVALID")
	}
	hc2 := f.reqJSON("POST", fmt.Sprintf("sources/%d/health-check", src501.ID), nil, 200)
	if hc2["state"] != "dead" || hc2["consecutive"] != float64(2) {
		t.Fatalf("expected dead with consecutive=2, got: %+v", hc2)
	}
	if cur, _ := f.db.Source(src501.ID); !cur.AutoWatch {
		t.Fatalf("auto_watch should still be true at consecutive=2")
	}
	hc3 := f.reqJSON("POST", fmt.Sprintf("sources/%d/health-check", src501.ID), nil, 200)
	if hc3["state"] != "dead" || hc3["consecutive"] != float64(3) {
		t.Fatalf("expected dead with consecutive=3, got: %+v", hc3)
	}
	if cur, err := f.db.Source(src501.ID); err != nil || cur.AutoWatch {
		t.Fatalf("expected auto_watch disabled after 3 consecutive CHANNEL_INVALID errors, got: %+v (err=%v)", cur, err)
	}
	f.mock.ExportHook = nil

	// 3. #29 规则模板创建、apply-plan 只读不改库断言、commit 应用写历史、单源回滚恢复原规则
	src502Before, err := f.db.Source(src502.ID)
	if err != nil {
		t.Fatalf("load src502 before template: %v", err)
	}
	origFilterJSON := src502Before.FilterRulesJSON

	tplOut := f.reqJSON("POST", "rule-templates", M{
		"name":         "4K纪录片严选模板",
		"filter_rules": M{"min_height": 2160, "min_duration_sec": 60},
		"routing": M{
			"routing_mode":       "custom_only",
			"tag_ingest_mode":    "all",
			"multi_match_policy": "first_match",
			"fallback_mode":      "none",
			"uncategorized_dir":  "未分类",
			"rules":              []any{},
		},
		"priority": 10,
	}, 200)
	tplID := int64(tplOut["id"].(float64))
	if tplID <= 0 || tplOut["version"] != float64(1) {
		t.Fatalf("unexpected created rule template: %+v", tplOut)
	}

	applyPlan := f.reqJSON("POST", fmt.Sprintf("rule-templates/%d/apply-plan", tplID), M{
		"source_ids":      []int64{src502.ID},
		"keep_target_dir": true,
	}, 200)
	tplPlanID := applyPlan["plan_id"].(string)
	tplPlanRev := int64(applyPlan["revision"].(float64))

	// 关键契约断言：apply-plan 仅生成预览计划，commit 之前数据库中的 filter_rules_json 绝对不能变化！
	src502AfterPreview, err := f.db.Source(src502.ID)
	if err != nil || src502AfterPreview.FilterRulesJSON != origFilterJSON {
		t.Fatalf("apply-plan MUST NOT mutate source filter_rules_json before commit! before=%s after=%s",
			origFilterJSON, src502AfterPreview.FilterRulesJSON)
	}

	// 提交计划生效并写入历史快照
	commitTpl := f.reqJSON("POST", fmt.Sprintf("rule-templates/plans/%s/commit", tplPlanID), M{
		"request_id": "tpl-commit-req-1",
		"revision":   tplPlanRev,
	}, 200)
	if commitTpl["applied"] != float64(1) || commitTpl["failed"] != float64(0) {
		t.Fatalf("expected template applied to 1 source, got: %+v", commitTpl)
	}

	src502AfterCommit, err := f.db.Source(src502.ID)
	if err != nil || !strings.Contains(src502AfterCommit.FilterRulesJSON, `"min_height":2160`) {
		t.Fatalf("expected template filter_rules_json applied after commit, got: %s (err=%v)", src502AfterCommit.FilterRulesJSON, err)
	}
	history, err := f.db.LatestSourceRuleHistory(src502.ID)
	if err != nil || history.PrevFilterJSON != origFilterJSON || history.TemplateID != tplID {
		t.Fatalf("expected source_rule_history recorded with prev filter %s, got: %+v (err=%v)", origFilterJSON, history, err)
	}

	// 单源规则回滚恢复先前规则
	rollbackOut := f.reqJSON("POST", fmt.Sprintf("sources/%d/rule-rollback", src502.ID), M{}, 200)
	if rollbackOut["ok"] != true {
		t.Fatalf("unexpected rollback response: %+v", rollbackOut)
	}
	src502RolledBack, err := f.db.Source(src502.ID)
	if err != nil || src502RolledBack.FilterRulesJSON != origFilterJSON {
		t.Fatalf("expected filter_rules_json restored to %s after rollback, got: %s (err=%v)",
			origFilterJSON, src502RolledBack.FilterRulesJSON, err)
	}
}
