package ruleengine

import (
	"slices"
	"testing"
)

func videoMsg(width, height int) RawMessage {
	return RawMessage{MsgID: 1, Video: true, FileName: "demo.mp4", Size: 50 << 20, DurationSec: 60, Width: width, Height: height}
}

func relaxedRule(t *testing.T, overrides string) Rule {
	t.Helper()
	rule, err := Rule{}.WithOverrides([]byte(overrides))
	if err != nil {
		t.Fatal(err)
	}
	return rule
}

func TestParseExtendedFields(t *testing.T) {
	const raw = `{"id":5,"raw":{"edit_date":1798704100,"from_id":{"user_id":"9007199254740993"},
 "from_name":"发布员","fwd_from":{"date":1},"reply_to":{"reply_to_msg_id":42,"reply_to_top_id":7,"forum_topic":true},
 "Media":{"Document":{"ID":9,"DCID":1,"Size":100,"Attributes":[{"_":"documentAttributeVideo","w":1080,"h":1920,"duration":30,"rotation":-90,"codec":"hvc1"}]}}}}`
	m, err := ParseRawMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if m.EditDate != 1798704100 || m.SenderKind != "user" || m.SenderID != 9007199254740993 || m.SenderName != "发布员" ||
		!m.IsForwarded || m.ReplyToMsgID != 42 || m.ReplyToTopID != 7 || !m.IsForumTopic || m.TopicID != 7 ||
		m.Rotation != -90 || m.CodecHint != "hvc1" {
		t.Fatalf("扩展字段解析不完整 %+v", m)
	}
	// 旧格式不含新字段时保持零值。
	old, err := ParseRawMessage([]byte(`{"id":6,"raw":{"Date":7,"Message":"文本"}}`))
	if err != nil || old.SenderKind != "" || old.TopicID != 0 || old.Rotation != 0 || old.CodecHint != "" {
		t.Fatalf("旧格式解析回归 %+v %v", old, err)
	}
	chat, err := ParseRawMessage([]byte(`{"id":7,"raw":{"from_id":{"chat_id":222},"reply_to":{"reply_to_msg_id":3}}}`))
	if err != nil || chat.SenderKind != "chat" || chat.SenderID != 222 || chat.TopicID != 0 || chat.ReplyToMsgID != 3 {
		t.Fatalf("普通回复不应识别为话题 %+v %v", chat, err)
	}
	channel, err := ParseRawMessage([]byte(`{"id":8,"raw":{"from_id":{"channel_id":333},"fwd_from":{}}}`))
	if err != nil || channel.SenderKind != "channel" || channel.IsForwarded {
		t.Fatalf("空 fwd_from 不算转发 %+v %v", channel, err)
	}
}

func TestScopeTopics(t *testing.T) {
	sc := SourceScope{TopicIDs: []int64{7}, UnknownTopicPolicy: "skip"}
	inTopic := RawMessage{TopicID: 7, SenderKind: "user", SenderID: 1}
	other := RawMessage{TopicID: 8}
	general := RawMessage{IsForumTopic: true}
	unknown := RawMessage{ReplyToMsgID: 3}
	if sc.EvaluateScope(inTopic, false) != "" {
		t.Fatal("话题内消息应通过")
	}
	if sc.EvaluateScope(other, false) != SkipTopicMismatch || sc.EvaluateScope(general, false) != SkipTopicMismatch {
		t.Fatal("其他话题与主区应被过滤")
	}
	if sc.EvaluateScope(unknown, false) != SkipTopicMismatch {
		t.Fatal("严格模式未知话题应跳过")
	}
	sc.UnknownTopicPolicy = "allow"
	if sc.EvaluateScope(unknown, false) != "" {
		t.Fatal("宽松模式未知话题应放行")
	}
	sc.IncludeGeneral = true
	if sc.EvaluateScope(general, false) != "" {
		t.Fatal("勾选普通话题后主区应通过")
	}
	if (SourceScope{}).EvaluateScope(RawMessage{}, false) != "" {
		t.Fatal("空范围保持整群订阅")
	}
}

func TestScopeSenders(t *testing.T) {
	m := RawMessage{SenderKind: "user", SenderID: 10}
	deny := SourceScope{DenySenders: []string{"user:10"}}
	if deny.EvaluateScope(m, false) != SkipSenderFiltered {
		t.Fatal("排除名单应生效")
	}
	allow := SourceScope{AllowSenders: []string{"user:11"}}
	if allow.EvaluateScope(m, false) != SkipSenderFiltered {
		t.Fatal("允许名单外的发送人应跳过")
	}
	allow.AllowSenders = []string{"user:10", "channel:99"}
	if allow.EvaluateScope(m, false) != "" {
		t.Fatal("允许名单内应通过")
	}
	admins := SourceScope{AdminsOnly: true}
	if admins.EvaluateScope(m, true) != SkipSenderFiltered {
		t.Fatal("非管理员应跳过")
	}
	m.IsAdmin = true
	if admins.EvaluateScope(m, true) != "" {
		t.Fatal("管理员应通过")
	}
	if admins.EvaluateScope(m, false) != SkipSenderFiltered {
		t.Fatal("管理员名单不可用时不能放宽")
	}
	if allow.EvaluateScope(RawMessage{}, false) != SkipSenderFiltered {
		t.Fatal("匿名身份应严格跳过")
	}
	mixed := SourceScope{AllowSenders: []string{"user:10"}, DenySenders: []string{"user:10"}}
	if mixed.EvaluateScope(RawMessage{SenderKind: "user", SenderID: 10}, false) != SkipSenderFiltered {
		t.Fatal("排除优先于允许")
	}
}

func TestOrientationFilter(t *testing.T) {
	cases := []struct {
		orientation             string
		width, height, rotation int
		want                    SkipReason
	}{
		{"landscape", 1920, 1080, 0, ""},
		{"landscape", 1080, 1920, 0, SkipOrientation},
		{"portrait", 1080, 1920, 0, ""},
		{"portrait", 1920, 1080, 0, SkipOrientation},
		{"square", 1000, 1000, 0, ""},
		{"square", 1050, 1000, 0, ""},
		{"square", 1060, 1000, 0, SkipOrientation},
		{"landscape", 1080, 1920, 90, ""},
		{"landscape", 1080, 1920, -90, ""},
		{"portrait", 1920, 1080, 270, ""},
		{"landscape", 1920, 1080, 180, ""},
		{"all", 1080, 1920, 0, ""},
	}
	for _, c := range cases {
		rule := relaxedRule(t, `{"orientation":"`+c.orientation+`"}`)
		m := videoMsg(c.width, c.height)
		m.Rotation = c.rotation
		if got := rule.Filter(m); got != c.want {
			t.Errorf("%s %dx%d rot=%d => %q, want %q", c.orientation, c.width, c.height, c.rotation, got, c.want)
		}
	}
	unknown := videoMsg(0, 0)
	if relaxedRule(t, `{"orientation":"landscape"}`).Filter(unknown) != "" {
		t.Fatal("未知尺寸默认放行")
	}
	if relaxedRule(t, `{"orientation":"landscape","unknown_dimensions":"skip"}`).Filter(unknown) != SkipUnknownDimensions {
		t.Fatal("未知尺寸 skip 未生效")
	}
	custom := relaxedRule(t, `{"orientation":"landscape","ratio_min":2.0}`)
	if custom.Filter(videoMsg(1920, 1080)) != SkipOrientation || custom.Filter(videoMsg(2560, 1080)) != "" {
		t.Fatal("自定义比例应与方向取交集")
	}
	if _, err := (Rule{Orientation: "portrait", RatioMin: 2}).WithOverrides(nil); err == nil {
		t.Fatal("空交集应拒绝保存")
	}
}

func TestCodecFilter(t *testing.T) {
	for alias, want := range map[string]string{"avc1": "h264", "H264": "h264", "hev1": "hevc", "hvc1": "hevc", "H265": "hevc", "HEVC": "hevc", "av01": "av1", "AV1": "av1", "vp09": "vp9", "VP9": "vp9"} {
		if got := NormalizeCodec(alias); got != want {
			t.Errorf("NormalizeCodec(%q)=%q want %q", alias, got, want)
		}
	}
	rule := relaxedRule(t, `{"allowed_codecs":["avc1"]}`)
	h264 := videoMsg(1920, 1080)
	h264.CodecHint = "avc1"
	hevc := videoMsg(1920, 1080)
	hevc.CodecHint = "hvc1"
	if rule.Filter(h264) != "" || rule.Filter(hevc) != SkipCodec {
		t.Fatal("编码允许列表未按别名归一化")
	}
	unknown := videoMsg(1920, 1080)
	if rule.Filter(unknown) != "" {
		t.Fatal("未知编码默认放行，不得按 mp4 推断")
	}
	skipRule := relaxedRule(t, `{"allowed_codecs":["h264"],"unknown_codec":"skip"}`)
	if skipRule.Filter(unknown) != SkipUnknownCodec {
		t.Fatal("未知编码 skip 未生效")
	}
	probeRule := relaxedRule(t, `{"allowed_codecs":["h264"],"unknown_codec":"probe_after_download"}`)
	if probeRule.Filter(unknown) != "" {
		t.Fatal("下载后复核应先放行")
	}
}

func TestExtensionFilter(t *testing.T) {
	allow := relaxedRule(t, `{"extensions_allow":["MP4",".mkv"]}`)
	deny := relaxedRule(t, `{"extensions_deny":["exe"]}`)
	both := relaxedRule(t, `{"extensions_allow":["mp4"],"extensions_deny":["mp4"]}`)
	m := videoMsg(1920, 1080)
	m.FileName = "A.MP4"
	if allow.Filter(m) != "" {
		t.Fatal("大小写扩展名应等价")
	}
	m.FileName = "video.mp4.exe"
	if allow.Filter(m) != SkipExtension || deny.Filter(m) != SkipExtension {
		t.Fatal("video.mp4.exe 必须按最后一个扩展名 exe 处理")
	}
	m.FileName = "video.mp4"
	if deny.Filter(m) != "" {
		t.Fatal("正常 mp4 不应被 exe 黑名单拦截")
	}
	if both.Filter(m) != SkipExtension {
		t.Fatal("黑名单应优先于白名单")
	}
	m.FileName = "无后缀视频"
	m.MIMEType = "video/mp4"
	if relaxedRule(t, `{"extensions_allow":["mp4"],"missing_extension":"skip"}`).Filter(m) != SkipMissingExtension {
		t.Fatal("缺失扩展名 skip 未生效")
	}
	if relaxedRule(t, `{"extensions_allow":["mp4"]}`).Filter(m) != "" {
		t.Fatal("缺失扩展名默认放行")
	}
	if relaxedRule(t, `{}`).Filter(m) != "" {
		t.Fatal("关闭格式规则后与旧版本一致")
	}
	if _, err := (Rule{ExtensionsAllow: []string{"m-p4"}}).WithOverrides(nil); err == nil {
		t.Fatal("非法扩展名字符应拒绝")
	}
}

func TestAdScoring(t *testing.T) {
	policy := AdPolicy{Mode: "review", Threshold: 3}
	m := RawMessage{Caption: "限时优惠 加微信 vx: abc123 领取 https://spam.example/x", SenderKind: "user", SenderID: 5}
	score, reasons, skip := EvaluateAd(m, policy, 5)
	if score < 3 || skip != SkipAdReview {
		t.Fatalf("重复模板+推广词+联系方式+外链应进入审核 score=%d reasons=%v skip=%q", score, reasons, skip)
	}
	if !slices.Contains(reasons, "repeated_template") || !slices.Contains(reasons, "promo_keyword") ||
		!slices.Contains(reasons, "external_link") || !slices.Contains(reasons, "contact_info") {
		t.Fatalf("命中原因不完整 %v", reasons)
	}
	policy.Mode = "skip"
	if _, _, skip = EvaluateAd(m, policy, 5); skip != SkipAdFiltered {
		t.Fatalf("skip 模式应直接过滤 %q", skip)
	}
	policy.Mode = "observe"
	if score, _, skip = EvaluateAd(m, policy, 5); score < 3 || skip != "" {
		t.Fatal("observe 只打分不拦截")
	}
	if _, _, skip = EvaluateAd(m, DefaultAdPolicy(), 9); skip != "" {
		t.Fatal("默认关闭不改变行为")
	}
	course := RawMessage{Caption: "第 3 课 参考文档 https://docs.example.org/course", SenderKind: "user", SenderID: 6}
	policy = AdPolicy{Mode: "skip", TrustedDomains: []string{"example.org"}}
	if score, _, skip = EvaluateAd(course, policy, 0); score != 0 || skip != "" {
		t.Fatalf("信任域名的课程链接不应拦截 score=%d skip=%q", score, skip)
	}
	policy = AdPolicy{Mode: "skip", TrustedSenders: []string{"user:5"}}
	if _, _, skip = EvaluateAd(m, policy, 9); skip != "" {
		t.Fatal("信任发送人应豁免")
	}
	linkOnly := RawMessage{Caption: "https://unknown.example/a", SenderKind: "user", SenderID: 7}
	if score, _, skip = EvaluateAd(linkOnly, AdPolicy{Mode: "skip", Threshold: 3}, 0); score != 1 || skip != "" {
		t.Fatalf("单个外链不直接跳过 score=%d skip=%q", score, skip)
	}
	if AdTemplateHash("限时  优惠\n vx:1") != AdTemplateHash("限时 优惠 vx:1") {
		t.Fatal("规范化哈希应折叠空白")
	}
}

func TestSubtitleAttachment(t *testing.T) {
	m := RawMessage{FileName: "影片.zh-Hans.srt", Size: 20 << 10}
	stem, ext, lang, ok := IsSubtitleAttachment(m)
	if !ok || stem != "影片" || ext != "srt" || lang != "zh-Hans" {
		t.Fatalf("字幕解析错误 %q %q %q %v", stem, ext, lang, ok)
	}
	for _, name := range []string{"a.ass", "b.ssa", "c.vtt"} {
		if _, ext, _, ok = IsSubtitleAttachment(RawMessage{FileName: name, Size: 1024}); !ok || ext == "" {
			t.Fatalf("%s 应识别为字幕", name)
		}
	}
	if _, _, _, ok = IsSubtitleAttachment(RawMessage{FileName: "字幕.srt.exe", Size: 1024}); ok {
		t.Fatal("伪装可执行文件不通过")
	}
	if _, _, _, ok = IsSubtitleAttachment(RawMessage{FileName: "big.srt", Size: 11 << 20}); ok {
		t.Fatal("超过 10 MiB 不通过")
	}
	if _, _, _, ok = IsSubtitleAttachment(RawMessage{FileName: "demo.mp4", Size: 1024}); ok {
		t.Fatal("视频不是字幕")
	}
	stem, _, lang, ok = IsSubtitleAttachment(RawMessage{FileName: "plain.ass", Size: 1024})
	if !ok || stem != "plain" || lang != "" {
		t.Fatalf("无语言标记解析错误 %q %q", stem, lang)
	}
}

func TestEvaluateGroupMixedOrientation(t *testing.T) {
	rule := relaxedRule(t, `{"orientation":"landscape"}`)
	msgs := []RawMessage{
		{MsgID: 1, GroupedID: 9, Video: true, FileName: "a.mp4", Size: 50 << 20, DurationSec: 60, Width: 1920, Height: 1080, Caption: "合集"},
		{MsgID: 2, GroupedID: 9, Video: true, FileName: "b.mp4", Size: 50 << 20, DurationSec: 60, Width: 1080, Height: 1920},
		{MsgID: 3, GroupedID: 9, Video: true, FileName: "c.mp4", Size: 50 << 20, DurationSec: 60, Width: 2560, Height: 1440},
	}
	results := EvaluateGroup(msgs, rule)
	passed := 0
	for _, r := range results {
		if r.SkipReason == "" {
			passed++
			if r.PartTotal != 2 {
				t.Fatalf("混合方向合集应重算分段序号 %+v", r)
			}
		}
	}
	if passed != 2 {
		t.Fatalf("应只入队 2 个横屏成员，实际 %d", passed)
	}
}
