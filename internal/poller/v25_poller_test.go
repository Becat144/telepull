package poller

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// v25PollerFixture 汇总轮询测试共用的数据库、模拟引擎与固定时钟。
type v25PollerFixture struct {
	DB       *store.Store
	Mock     *mock.Engine
	Sessions *engine.Sessions
	Poller   *Poller
	Now      time.Time
}

func newV25PollerFixture(t *testing.T) *v25PollerFixture {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "v25_poller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	m := mock.New()
	sessions, err := engine.NewSessions(ctx, m, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1767225600, 0)
	p := New(db, sessions)
	p.Now = func() time.Time { return now }
	return &v25PollerFixture{DB: db, Mock: m, Sessions: sessions, Poller: p, Now: now}
}

func (f *v25PollerFixture) saveSource(t *testing.T, src store.Source) store.Source {
	t.Helper()
	if err := f.DB.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSource(&src)
	}); err != nil {
		t.Fatal(err)
	}
	return src
}

func (f *v25PollerFixture) saveSetting(t *testing.T, key, value string) {
	t.Helper()
	if err := f.DB.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: key, Value: value})
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *v25PollerFixture) skipEventByMsgID(t *testing.T, sourceID int64) map[int64]store.SkipEvent {
	t.Helper()
	rows, total, err := f.DB.SkipEventsPage(42, sourceID, "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != len(rows) {
		t.Fatalf("跳过事件总数不一致 total=%d rows=%d", total, len(rows))
	}
	out := make(map[int64]store.SkipEvent, len(rows))
	for _, row := range rows {
		out[row.MsgID] = row
	}
	return out
}

// v25VideoMessage 构造可通过默认规则的基础视频消息，便于聚焦场景判定。
func v25VideoMessage(msgID int64, fileName, caption string, date int64) engine.Message {
	return engine.Message{RawMessage: ruleengine.RawMessage{
		MsgID:        msgID,
		Date:         date,
		Video:        true,
		FileName:     fileName,
		Caption:      caption,
		MIMEType:     "video/mp4",
		Size:         12 << 20,
		DurationSec:  120,
		Width:        1920,
		Height:       1080,
		DCID:         1,
		DocumentID:   100000 + msgID,
		SenderKind:   "user",
		SenderID:     500,
		SenderName:   "普通用户",
		GroupedID:    0,
		IsForumTopic: true,
	}}
}

// TestV25Poller_TopicsAndSendersScope 覆盖 #11 话题范围、#12 发送人筛选、
// #28 跳过事件审计与 #14 目录/发送人聚合。
func TestV25Poller_TopicsAndSendersScope(t *testing.T) {
	f := newV25PollerFixture(t)
	ctx := context.Background()
	base := f.Now.Unix()

	src := f.saveSource(t, store.Source{
		AccountID:            42,
		PeerKey:              "chat:2",
		PeerType:             "chat",
		RawPeerID:            2,
		TDLChatArg:           "2",
		Title:                "论坛资源群",
		Enabled:              true,
		PollIntervalSec:      60,
		WatermarkInitialized: true,
		LastSeenMsgID:        0,
		ScopeJSON: `{"topic_ids":[101],"unknown_topic_policy":"skip",` +
			`"allow_senders":["user:500"],"deny_senders":["user:999"]}`,
	})

	enqueue := v25VideoMessage(1, "ep1.mp4", "话题101 允许成员", base-40)
	enqueue.TopicID = 101
	enqueue.SenderID = 500
	enqueue.SenderName = "允许成员"

	deniedSender := v25VideoMessage(2, "ep2.mp4", "话题101 被拒成员", base-30)
	deniedSender.TopicID = 101
	deniedSender.SenderID = 999
	deniedSender.SenderName = "被拒成员"

	otherTopic := v25VideoMessage(3, "ep3.mp4", "其它话题", base-20)
	otherTopic.TopicID = 202
	otherTopic.SenderID = 500
	otherTopic.SenderName = "允许成员"

	unknownTopic := v25VideoMessage(4, "ep4.mp4", "未知话题回复", base-10)
	unknownTopic.TopicID = 0
	unknownTopic.IsForumTopic = false
	unknownTopic.ReplyToMsgID = 1
	unknownTopic.SenderID = 500
	unknownTopic.SenderName = "允许成员"

	f.Mock.Messages[src.PeerKey] = []engine.Message{enqueue, deniedSender, otherTopic, unknownTopic}

	if err := f.Poller.TriggerNow(ctx, src.ID); err != nil {
		t.Fatalf("轮询失败: %v", err)
	}

	tasks, err := f.DB.Tasks("pending", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].MsgID != 1 {
		t.Fatalf("仅话题101且发送人user:500应入队，实际: %+v", tasks)
	}

	skips := f.skipEventByMsgID(t, src.ID)
	if len(skips) != 3 {
		t.Fatalf("应记录3条跳过事件，实际: %+v", skips)
	}
	wantReasons := map[int64]ruleengine.SkipReason{
		2: ruleengine.SkipSenderFiltered,
		3: ruleengine.SkipTopicMismatch,
		4: ruleengine.SkipTopicMismatch,
	}
	for msgID, want := range wantReasons {
		ev, ok := skips[msgID]
		if !ok {
			t.Fatalf("缺少消息 %d 的跳过事件: %+v", msgID, skips)
		}
		if ev.Reason != string(want) {
			t.Fatalf("消息 %d 跳过原因=%q，期望 %q", msgID, ev.Reason, want)
		}
		if ev.RuleRev == "" {
			t.Fatalf("消息 %d 跳过事件缺少规则版本", msgID)
		}
	}

	// 模拟目录索引落库，验证 #14 catalog_items 与 #12 发送人聚合基于已索引候选。
	if err := f.DB.Write(ctx, func(tx *store.Tx) error {
		for _, msg := range f.Mock.Messages[src.PeerKey] {
			raw := msg.RawMessage
			rawJSON, err := json.Marshal(map[string]any{
				"msg_id":    raw.MsgID,
				"from_name": raw.SenderName,
			})
			if err != nil {
				return err
			}
			item := store.CatalogItem{
				AccountID:      src.AccountID,
				SourceID:       src.ID,
				PeerKey:        src.PeerKey,
				MsgID:          raw.MsgID,
				GroupedID:      raw.GroupedID,
				MsgDate:        raw.Date,
				SenderKind:     raw.SenderKind,
				SenderID:       raw.SenderID,
				TopicID:        raw.TopicID,
				CaptionExcerpt: ExcerptRunes(raw.Caption, 300),
				FileName:       raw.FileName,
				Size:           raw.Size,
				Duration:       raw.DurationSec,
				Width:          int64(raw.Width),
				Height:         int64(raw.Height),
				Rotation:       int64(raw.Rotation),
				CodecHint:      raw.CodecHint,
				RawJSON:        string(rawJSON),
				Revision:       MessageRevision(raw),
			}
			if err := tx.UpsertCatalogItem(&item); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("写入目录候选失败: %v", err)
	}

	rows, total, _, err := f.DB.CatalogPage(store.CatalogFilter{
		AccountID: src.AccountID,
		SourceIDs: []int64{src.ID},
		Limit:     20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 || len(rows) != 4 {
		t.Fatalf("目录候选应为4条，实际 total=%d rows=%d", total, len(rows))
	}

	senders, err := f.DB.CatalogSenders(src.AccountID, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(senders) != 2 {
		t.Fatalf("发送人聚合应为2个，实际: %+v", senders)
	}
	byKey := make(map[string]store.CatalogSender, len(senders))
	for _, s := range senders {
		byKey[s.SenderKey] = s
	}
	allowed, ok := byKey["user:500"]
	if !ok || allowed.MessageCount != 3 || allowed.DisplayName != "允许成员" {
		t.Fatalf("user:500 聚合异常: %+v", allowed)
	}
	denied, ok := byKey["user:999"]
	if !ok || denied.MessageCount != 1 || denied.DisplayName != "被拒成员" {
		t.Fatalf("user:999 聚合异常: %+v", denied)
	}
}

// TestV25Poller_AspectOrientationCodecExtensionAndAdPolicy 覆盖 #24 横竖屏、
// #25 编码、#26 扩展名、#30 广告策略与 #28 跳过原因落库。
func TestV25Poller_AspectOrientationCodecExtensionAndAdPolicy(t *testing.T) {
	f := newV25PollerFixture(t)
	ctx := context.Background()
	base := f.Now.Unix()

	src := f.saveSource(t, store.Source{
		AccountID:            42,
		PeerKey:              "chat:2",
		PeerType:             "chat",
		RawPeerID:            2,
		TDLChatArg:           "2",
		Title:                "过滤规则群",
		Enabled:              true,
		PollIntervalSec:      60,
		WatermarkInitialized: true,
		LastSeenMsgID:        0,
		FilterRulesJSON: `{"orientation":"landscape","allowed_codecs":["hevc"],` +
			`"unknown_codec":"probe_after_download","extensions_deny":["exe"]}`,
		AdPolicyJSON: `{"mode":"skip","threshold":3,"promo_keywords":["博彩","开户"],` +
			`"trusted_senders":["channel:777"]}`,
	})

	// 11: 标记为 1920x1080 但旋转 90 度，显示尺寸为 1080x1920，判定竖屏。
	rotatedPortrait := v25VideoMessage(11, "rotated.mp4", "旋转后的竖屏视频", base-90)
	rotatedPortrait.Rotation = 90
	rotatedPortrait.CodecHint = "hev1"

	// 12: 复合危险扩展名，最后一个扩展名为 exe。
	compoundExe := v25VideoMessage(12, "movie.mp4.exe", "伪装成 mp4 的可执行文件", base-80)
	compoundExe.CodecHint = "hev1"

	// 13: 显式 h264 编码不在允许列表中。
	explicitH264 := v25VideoMessage(13, "h264.mp4", "H.264 编码视频", base-70)
	explicitH264.CodecHint = "avc1"

	// 14: Telegram 元数据未给出编码，按 probe_after_download 放行下载后复核。
	unknownCodec := v25VideoMessage(14, "unknown_codec.mp4", "未知编码待下载后探测", base-60)

	// 15: 显式 hevc 编码允许入队，并应把 codec_hint 固化到任务。
	hevcAllowed := v25VideoMessage(15, "hevc.mp4", "HEVC 编码视频", base-50)
	hevcAllowed.CodecHint = "hev1"

	// 16: 推广词+外链+联系方式得分3，未受信任发送人按 ad_filtered 跳过。
	const promoCaption = "免费开户 博彩 https://spam.example/join 加微信 vx: spam888"
	promoAd := v25VideoMessage(16, "promo_ad.mp4", promoCaption, base-40)
	promoAd.CodecHint = "hev1"
	promoAd.SenderID = 888
	promoAd.SenderName = "推广号"

	// 17: 相同广告文案来自 trusted_senders，豁免广告过滤。
	trustedAd := v25VideoMessage(17, "vip_notice.mp4", promoCaption, base-30)
	trustedAd.CodecHint = "hev1"
	trustedAd.SenderKind = "channel"
	trustedAd.SenderID = 777
	trustedAd.SenderName = "置顶频道"

	// 18: 原生竖屏 1080x1920 同样应跳过。
	nativePortrait := v25VideoMessage(18, "portrait.mp4", "原生竖屏视频", base-20)
	nativePortrait.Width = 1080
	nativePortrait.Height = 1920
	nativePortrait.CodecHint = "hev1"

	f.Mock.Messages[src.PeerKey] = []engine.Message{
		rotatedPortrait, compoundExe, explicitH264, unknownCodec,
		hevcAllowed, promoAd, trustedAd, nativePortrait,
	}

	if err := f.Poller.TriggerNow(ctx, src.ID); err != nil {
		t.Fatalf("轮询失败: %v", err)
	}

	tasks, err := f.DB.Tasks("pending", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 3 {
		t.Fatalf("应入队3条（未知编码、HEVC、可信发送人），实际: %+v", tasks)
	}
	taskByMsg := make(map[int64]store.Task, len(tasks))
	for _, task := range tasks {
		taskByMsg[task.MsgID] = task
	}
	if _, ok := taskByMsg[14]; !ok {
		t.Fatalf("未知编码消息14应放行等待下载后探测: %+v", tasks)
	}
	hevcTask, ok := taskByMsg[15]
	if !ok {
		t.Fatalf("HEVC 消息15应入队: %+v", tasks)
	}
	if hevcTask.CodecHint != "hev1" {
		t.Fatalf("任务应保存 codec_hint=hev1，实际 %q", hevcTask.CodecHint)
	}
	if _, ok := taskByMsg[17]; !ok {
		t.Fatalf("可信发送人消息17不应被广告过滤: %+v", tasks)
	}

	skips := f.skipEventByMsgID(t, src.ID)
	wantReasons := map[int64]ruleengine.SkipReason{
		11: ruleengine.SkipOrientation,
		12: ruleengine.SkipExtension,
		13: ruleengine.SkipCodec,
		16: ruleengine.SkipAdFiltered,
		18: ruleengine.SkipOrientation,
	}
	if len(skips) != len(wantReasons) {
		t.Fatalf("跳过事件数量=%d，期望%d: %+v", len(skips), len(wantReasons), skips)
	}
	for msgID, want := range wantReasons {
		ev, ok := skips[msgID]
		if !ok {
			t.Fatalf("缺少消息 %d 的跳过事件: %+v", msgID, skips)
		}
		if ev.Reason != string(want) {
			t.Fatalf("消息 %d 跳过原因=%q，期望 %q", msgID, ev.Reason, want)
		}
	}
	if _, ok := skips[17]; ok {
		t.Fatalf("可信发送人不应出现在跳过事件中: %+v", skips[17])
	}

	// 广告命中应保留得分与原因摘要，供已跳过列表解释。
	adEvent := skips[16]
	if !strings.Contains(adEvent.DetailsJSON, "ad_score") {
		t.Fatalf("广告跳过事件缺少得分详情: %s", adEvent.DetailsJSON)
	}
	var adDetails struct {
		AdScore   int      `json:"ad_score"`
		AdReasons []string `json:"ad_reasons"`
	}
	if err := json.Unmarshal([]byte(adEvent.DetailsJSON), &adDetails); err != nil {
		t.Fatalf("解析广告详情失败: %v (%s)", err, adEvent.DetailsJSON)
	}
	if adDetails.AdScore < 3 {
		t.Fatalf("广告得分应达到阈值3，实际 %d (%s)", adDetails.AdScore, adEvent.DetailsJSON)
	}
	for _, reason := range []string{"promo_keyword", "external_link", "contact_info"} {
		found := false
		for _, got := range adDetails.AdReasons {
			if got == reason {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("广告原因缺少 %q: %v", reason, adDetails.AdReasons)
		}
	}
}

// TestV25Poller_SavedMessagesRealtimeCommands 覆盖 #17 收藏夹实时指令：
// 最小消息号门槛、非实时历史合并忽略、实时轮询写回执并触发一次、重放不重复触发。
func TestV25Poller_SavedMessagesRealtimeCommands(t *testing.T) {
	const settingKey = "saved_commands_v1"
	const settingsJSON = `{"enabled":true,"allow_pause":true,"allow_resume":true,"allow_status":true,"min_msg_id":50}`

	setup := func(t *testing.T) (*v25PollerFixture, store.Source, <-chan SavedCommand) {
		t.Helper()
		f := newV25PollerFixture(t)
		base := f.Now.Unix()
		f.saveSetting(t, settingKey, settingsJSON)
		src := f.saveSource(t, store.Source{
			AccountID:            42,
			PeerKey:              "saved:1",
			PeerType:             "saved",
			RawPeerID:            1,
			TDLChatArg:           "1",
			Title:                "收藏夹",
			Enabled:              true,
			PollIntervalSec:      60,
			WatermarkInitialized: true,
			LastSeenMsgID:        30,
		})
		f.Mock.Messages[src.PeerKey] = []engine.Message{
			{RawMessage: ruleengine.RawMessage{MsgID: 40, Date: base - 20, Caption: "#暂停", SenderKind: "user", SenderID: 42}},
			{RawMessage: ruleengine.RawMessage{MsgID: 55, Date: base - 10, Caption: "#暂停", SenderKind: "user", SenderID: 42}},
		}
		events := make(chan SavedCommand, 4)
		f.Poller.OnSavedCommand = func(cmd string, msgID int64) {
			events <- SavedCommand{Cmd: cmd, MsgID: msgID}
		}
		return f, src, events
	}

	assertNoCommand := func(t *testing.T, events <-chan SavedCommand) {
		t.Helper()
		select {
		case got := <-events:
			t.Fatalf("不应触发收藏夹指令，却收到: %+v", got)
		case <-time.After(120 * time.Millisecond):
		}
	}

	t.Run("历史非实时交互轮询不触发指令", func(t *testing.T) {
		f, src, events := setup(t)
		if err := f.Poller.TriggerNow(context.Background(), src.ID); err != nil {
			t.Fatalf("触发历史轮询失败: %v", err)
		}
		assertNoCommand(t, events)
		receipts, err := f.DB.ListCommandReceipts("saved", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(receipts) != 0 {
			t.Fatalf("非实时合并不应写入指令回执: %+v", receipts)
		}
	})

	t.Run("实时轮询写回执并只触发一次且重放不重复", func(t *testing.T) {
		f, src, events := setup(t)
		ctx := context.Background()
		// 直接走 Poller 的实时轮询分支（与 Start 自动轮询使用同一 engine.Poll）。
		if err := f.Poller.poll(ctx, src.ID, engine.Poll); err != nil {
			t.Fatalf("实时轮询失败: %v", err)
		}
		var first SavedCommand
		select {
		case first = <-events:
		case <-time.After(2 * time.Second):
			t.Fatal("等待实时指令回调超时")
		}
		if first.Cmd != "#暂停" || first.MsgID != 55 {
			t.Fatalf("回调指令异常（MsgID 40 低于 min_msg_id 应被忽略）: %+v", first)
		}
		assertNoCommand(t, events)

		receipts, err := f.DB.ListCommandReceipts("saved", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(receipts) != 1 {
			t.Fatalf("应仅有一条指令回执，实际: %+v", receipts)
		}
		receipt := receipts[0]
		if receipt.Channel != "saved" || receipt.ExternalID != "saved:1:55" ||
			receipt.AccountID != 42 || receipt.Action != "pause" ||
			!strings.Contains(receipt.ResultJSON, `"state":"pending"`) {
			t.Fatalf("指令回执字段异常: %+v", receipt)
		}

		// 再次轮询（水位已推进）不应重复触发。
		if err := f.Poller.poll(ctx, src.ID, engine.Poll); err != nil {
			t.Fatalf("二次实时轮询失败: %v", err)
		}
		assertNoCommand(t, events)

		// 重放同一消息（模拟重复投递窗口）应因回执唯一约束被去重。
		cur, err := f.DB.Source(src.ID)
		if err != nil {
			t.Fatal(err)
		}
		replay := f.Mock.Messages[src.PeerKey][1]
		m := Merge{
			Source:        cur,
			Rule:          f.Poller.Rule,
			GlobalRouting: f.Poller.GlobalRouting,
			RealtimePoll:  true,
		}
		if err := f.DB.Write(ctx, func(tx *store.Tx) error {
			return m.Apply(tx, []engine.Message{replay}, false, f.Now.Unix())
		}); err != nil {
			t.Fatalf("重放消息失败: %v", err)
		}
		if pending := m.DrainCommands(); len(pending) != 0 {
			t.Fatalf("重放同一指令不应再次进入待执行队列: %+v", pending)
		}
		after, err := f.DB.ListCommandReceipts("saved", 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(after) != 1 {
			t.Fatalf("重放不应新增回执，实际: %+v", after)
		}
		assertNoCommand(t, events)
	})
}
