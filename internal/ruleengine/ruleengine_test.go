package ruleengine

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestParseRawMessage(t *testing.T) {
	const raw = `{"id":912345678901234567,"text":"旧标题","file":"外层.mp4","raw":{
 "Date":1798704000,"Message":"正文 #风景 #海_2 #风景","GroupedID":-9123456789012345678,
 "Media":{"Document":{"ID":9223372036854775807,"DCID":3,"MimeType":"video/x-matroska","Size":5000000000,
 "Attributes":[{"Duration":10.5,"W":1920,"H":1080,"SupportsStreaming":true},{"FileName":"旅行.mkv"},{}]}}}}`
	msg, err := ParseRawMessage([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if msg.MsgID != 912345678901234567 || msg.GroupedID != -9123456789012345678 || msg.Date != 1798704000 || msg.FileUniqueID() != "3:9223372036854775807" || msg.Size != 5000000000 || msg.FileName != "旅行.mkv" || msg.MIMEType != "video/x-matroska" || !msg.Video || !msg.Animated || msg.DurationSec != 10.5 || msg.Width != 1920 || msg.Height != 1080 || msg.Caption != "正文 #风景 #海_2 #风景" || !slices.Equal(msg.Hashtags(), []string{"风景", "海_2"}) {
		t.Fatalf("解析不完整 %+v", msg)
	}
}

func TestParseVariants(t *testing.T) {
	cases := []struct {
		input string
		want  RawMessage
	}{
		{`{"id":1,"text":"纯文本","date":7,"raw":null}`, RawMessage{MsgID: 1, Caption: "纯文本", Date: 7}},
		{`{"id":2,"file":"文件.ts","raw":{"Media":{"Document":null}}}`, RawMessage{MsgID: 2, FileName: "文件.ts"}},
		{`{"id":3,"raw":{"Media":{"Document":{"Attributes":[{"Duration":5,"Voice":true},{"W":10,"H":10}]}}}}`, RawMessage{MsgID: 3}},
		{`{"id":4,"grouped_id":"9007199254740993","media":{"document":{"dc_id":2,"id":"9007199254740995","mime_type":"video/mp4","attributes":[{"_":"documentAttributeVideo"},{"type":"DocumentAttributeAnimated"},{"_":"DocumentAttributeFilename","file_name":"A.mp4"}]}}}`, RawMessage{MsgID: 4, GroupedID: 9007199254740993, DCID: 2, DocumentID: 9007199254740995, Video: true, Animated: true, MIMEType: "video/mp4", FileName: "A.mp4"}},
	}
	for _, c := range cases {
		got, err := ParseRawMessage([]byte(c.input))
		if err != nil || got != c.want {
			t.Errorf("输入 %s 解析为 %+v，错误 %v", c.input, got, err)
		}
		if got.DocumentID == 0 && got.FileUniqueID() != "" {
			t.Fatal("缺字段时不应生成指纹")
		}
	}
	for _, bad := range []string{`{"id":`, `{"id":1.5}`, `{"id":1,"raw":{"GroupedID":9223372036854775808}}`, `{}`} {
		if _, err := ParseRawMessage([]byte(bad)); err == nil {
			t.Errorf("非法消息未拒绝 %s", bad)
		}
	}
}

func TestUntypedAnimatedWhitespace(t *testing.T) {
	msg, err := ParseRawMessage([]byte(`{"id":8,"file":"动画.mp4","raw":{"Media":{"Document":{"Attributes":[{  }]}}}}`))
	if err != nil || !msg.Animated || DefaultRule().Filter(msg) != SkipAnimated {
		t.Fatalf("动图属性中的空白影响了识别 %+v %v", msg, err)
	}
}

func TestRenderExtensionAndLiteralData(t *testing.T) {
	o := pathOptions()
	o.Mode = "flat"
	o.Message.Caption = "{msg_id} #短标签"
	o.Message.FileName = "源.MKV"
	for _, pattern := range []string{"{title}.{ext}", "{title}{ext}", "{title}"} {
		o.Template = pattern
		got, err := RenderTargetPath(o)
		if err != nil || filepath.Base(got) != "{msg_id}.mkv" {
			t.Errorf("扩展名或标题替换错误 %q %q %v", pattern, got, err)
		}
	}
	o.Template = "[{tag}] {title}.{ext}"
	if got, err := RenderTargetPath(o); err != nil || filepath.Base(got) != "[短标签] {msg_id}.mkv" {
		t.Errorf("标签变量替换错误 %q %v", got, err)
	}
}

func TestInvalidRulesAndLayouts(t *testing.T) {
	for _, data := range []string{`{`, `{"exclude_regex":"["}`} {
		if _, err := DefaultRule().WithOverrides([]byte(data)); err == nil {
			t.Errorf("非法规则未被拒绝 %s", data)
		}
	}
	o := pathOptions()
	for _, mode := range []string{"unknown", "tvshow"} {
		o.Mode, o.EpisodeNum = mode, 0
		if _, err := RenderTargetPath(o); err == nil {
			t.Error("非法布局或未分配分集号")
		}
	}
	o.Mode, o.Channel = "flat", " .. "
	if _, err := RenderTargetPath(o); err == nil {
		t.Error("清洗后为空的频道名应拒绝")
	}
}

func video(id int64) RawMessage {
	return RawMessage{MsgID: id, GroupedID: 7, FileName: "Travel.MP4", Size: 5 << 20, DurationSec: 10, Height: 720}
}

func TestFilter(t *testing.T) {
	r := DefaultRule()
	r.MaxSizeMB = 8
	r.MaxDurationSec = 30
	r.MinHeight = 720
	r.ExcludeKeywords = []string{"广告", "AD"}
	r.ExcludeRegex = "推广|^ignore"
	r.IncludeKeywords = []string{"旅行", "travel"}
	for _, c := range []struct {
		name   string
		change func(*RawMessage)
		reason SkipReason
	}{
		{"边界", func(m *RawMessage) {}, ""},
		{"上限", func(m *RawMessage) { m.Size = 8 << 20; m.DurationSec = 30 }, ""},
		{"非视频", func(m *RawMessage) { m.FileName = "x.jpg"; m.Size = 1 }, SkipNotVideo},
		{"动图", func(m *RawMessage) { m.Animated = true; m.Size = 1 }, SkipAnimated},
		{"太小", func(m *RawMessage) { m.Size--; m.DurationSec = 0 }, SkipTooSmall},
		{"太大", func(m *RawMessage) { m.Size = 8<<20 + 1 }, SkipTooLarge},
		{"太短", func(m *RawMessage) { m.DurationSec = 9.9 }, SkipTooShort},
		{"太长", func(m *RawMessage) { m.DurationSec = 30.1 }, SkipTooLong},
		{"低分辨率", func(m *RawMessage) { m.Height = 719 }, SkipLowResolution},
		{"正文排除优先", func(m *RawMessage) { m.Caption = "广告 推广" }, SkipExcludedKeyword},
		{"文件名排除", func(m *RawMessage) { m.FileName = "ad.mp4" }, SkipExcludedKeyword},
		{"正文正则", func(m *RawMessage) { m.Caption = "推广" }, SkipExcludedRegex},
		{"文件名正则", func(m *RawMessage) { m.FileName = "ignore.mp4" }, SkipExcludedRegex},
		{"未包含", func(m *RawMessage) { m.FileName = "a.mp4" }, SkipMissingKeyword},
		{"正文包含", func(m *RawMessage) { m.FileName = "a.mp4"; m.Caption = "旅行" }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := video(1)
			c.change(&m)
			if got := r.Filter(m); got != c.reason {
				t.Errorf("得到 %q，期望 %q", got, c.reason)
			}
		})
	}
	for _, m := range []RawMessage{{Video: true}, {MIMEType: "VIDEO/test"}, {FileName: "a.mkv"}, {FileName: "a.mov"}, {FileName: "a.webm"}, {FileName: "a.ts"}, {FileName: "a.avi"}, {FileName: "a.M4V"}} {
		if (Rule{}).Filter(m) != "" {
			t.Errorf("应识别视频 %+v", m)
		}
	}
	r.ExcludeRegex = "["
	if r.Filter(video(1)) != SkipInvalidRegex {
		t.Fatal("非法正则未拒绝")
	}
}

func TestRuleOverride(t *testing.T) {
	global := DefaultRule()
	global.ExcludeKeywords = []string{"全局"}
	rule, err := global.WithOverrides([]byte(`{"allow_animated":true,"min_duration_sec":0,"exclude_keywords":["局部"]}`))
	m := video(1)
	m.Animated = true
	m.DurationSec = 0
	if err != nil || rule.Filter(m) != "" || rule.MinSizeMB != 5 || global.ExcludeKeywords[0] != "全局" || global.Filter(m) != SkipAnimated {
		t.Fatalf("覆盖结果 %+v，全局 %+v，错误 %v", rule, global, err)
	}
}

func TestMergeMediaGroup(t *testing.T) {
	member := video(18)
	member.Caption = "广告"
	rules := DefaultRule()
	rules.ExcludeKeywords = []string{"广告"}
	group := EvaluateGroup([]RawMessage{{MsgID: 1, GroupedID: 7, Caption: "主标题"}, member}, rules)
	if group[1].SkipReason != SkipExcludedKeyword {
		t.Error("继承标题不应绕过成员正文的黑名单")
	}
	bad := video(2002)
	bad.Size = 1
	msgs := []RawMessage{video(2004), bad, {MsgID: 1999, GroupedID: 7, FileName: "a.jpg", Caption: "海岸 #沿海"}, video(2000), video(2003)}
	got := MergeMediaGroup(msgs)
	if len(got) != 3 || msgs[0].MsgID != 2004 {
		t.Fatalf("结果数量错误或修改了输入 %+v", got)
	}
	for i, r := range got {
		if r.MsgID != []int64{2000, 2003, 2004}[i] || r.PartIndex != i+1 || r.PartTotal != 3 || r.Caption != "海岸 #沿海" || r.SkipReason != "" {
			t.Errorf("分集错误 %+v", r)
		}
	}
	r := DefaultRule()
	r.IncludeKeywords = []string{"海岸"}
	all := EvaluateGroup(msgs, r)
	if len(all) != 5 || all[0].SkipReason != SkipNotVideo || all[2].SkipReason != SkipTooSmall || all[2].PartIndex != 0 || all[4].PartTotal != 3 {
		t.Fatalf("过滤顺序错误 %+v", all)
	}
	lone := video(9)
	lone.GroupedID = 0
	mixed := MergeMediaGroup([]RawMessage{{MsgID: 2, GroupedID: 7, Caption: "文本标题"}, video(1), lone})
	if len(mixed) != 2 || mixed[0].Caption != "文本标题" || mixed[1].Caption != "" || mixed[0].PartTotal != 1 || mixed[1].PartTotal != 1 {
		t.Fatalf("混组 %+v", mixed)
	}
}

func pathOptions() PathOptions {
	return PathOptions{TargetDir: "out", Channel: "频道", Date: time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC), EpisodeNum: 1, Message: RuleResult{RawMessage: RawMessage{MsgID: 12, Caption: "https://example.com\n海岸 #风景", FileName: "素材.mp4"}}}
}

func TestRenderTargetPath(t *testing.T) {
	for _, c := range []struct{ mode, template, want string }{
		{"flat", "", "out/频道/[风景] 海岸_12.mp4"},
		{"movie", "", "out/频道/[风景] 海岸_12/[风景] 海岸_12.mp4"},
		{"tvshow", "", "out/频道/Season 2026/频道 S2026E0001 - [风景] 海岸.mp4"},
		{"flat", "{channel}_{year}_{month}_{date}_{tag}_{title}_{filename}_{msg_id}{part}.{ext}", "out/频道/频道_2026_02_2026-02-03_风景_海岸_素材_12.mp4"},
	} {
		o := pathOptions()
		o.Mode = c.mode
		o.Template = c.template
		got, err := RenderTargetPath(o)
		if err != nil || filepath.ToSlash(got) != c.want {
			t.Errorf("模式 %s 得到 %q，期望 %q，错误 %v", c.mode, got, c.want, err)
		}
	}
	o := pathOptions()
	o.Mode = "flat"
	o.Message.Caption = " https://example.org "
	if p, _ := RenderTargetPath(o); filepath.Base(p) != "素材_12.mp4" {
		t.Error(p)
	}
	o.Template = "[{tag}] {title}_{msg_id}"
	if p, _ := RenderTargetPath(o); filepath.Base(p) != "素材_12.mp4" {
		t.Errorf("空标签括号未清理: %q", p)
	}
	o.Template = ""
	o.Message.FileName = ""
	if p, _ := RenderTargetPath(o); filepath.Base(p) != "Video_12_12.mp4" {
		t.Error(p)
	}
}

func TestSmartTitleAndCleaning(t *testing.T) {
	cases := []struct {
		name     string
		caption  string
		fileName string
		part     [2]int
		wantBase string
	}{
		{
			name:     "跳过纯标签首行取正文并去重首标签",
			caption:  "#AuthorA\nAuthorA 11月新作 完整版测试内容",
			fileName: "AuthorA.mp4",
			wantBase: "[AuthorA] 11月新作 完整版测试内容_101.mp4",
		},
		{
			name:     "跳过多标签首行取次行标题",
			caption:  "#摄影 #风光 #4K\n\n【秋日山谷日落延时】\n\n详细说明文字",
			fileName: "50.mp4",
			wantBase: "[摄影] 【秋日山谷日落延时】_101.mp4",
		},
		{
			name:     "纯标签文案回退清洗广告水印后的原文件名",
			caption:  "#CreatorX #合集",
			fileName: "TG@adbot999_城市夜景航拍_CreatorX.mp4",
			part:     [2]int{1, 2},
			wantBase: "[CreatorX] 城市夜景航拍_CreatorX_101_P01.mp4",
		},
		{
			name:     "纯标签加无意义编号文件名时不重复标签",
			caption:  "#精选",
			fileName: "tw-18017.mp4",
			wantBase: "精选_101.mp4",
		},
		{
			name:     "去除Emoji与结尾句号与广告账号",
			caption:  "夏日海边漫步❤️微风吹拂 💚 _tele@promo99。\n\n作者 #海边",
			fileName: "12月6日 (12).mp4",
			wantBase: "[海边] 夏日海边漫步 微风吹拂_101.mp4",
		},
		{
			name:     "无标签正文直接命名并截断超长文案",
			caption:  strings.Repeat("汉", 60) + "。",
			fileName: "66.mp4",
			wantBase: strings.Repeat("汉", 45) + "_101.mp4",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := PathOptions{
				TargetDir: "out", Channel: "频道", Mode: "flat",
				Date: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
				Message: RuleResult{
					RawMessage: RawMessage{MsgID: 101, Caption: tc.caption, FileName: tc.fileName},
					PartIndex:  tc.part[0], PartTotal: tc.part[1],
				},
			}
			got, err := RenderTargetPath(o)
			if err != nil || filepath.Base(got) != tc.wantBase {
				t.Fatalf("得到 %q，期望 %q，错误 %v", filepath.Base(got), tc.wantBase, err)
			}
		})
	}
}

func TestRenderBudgetAndTraversal(t *testing.T) {
	o := pathOptions()
	o.Mode = "flat"
	o.Channel = " ../" + strings.Repeat("中", 100)
	o.Message.Caption = "a/\\:*?\"<>|..\x00" + strings.Repeat("🌊", 100)
	o.Message.PartIndex = 2
	o.Message.PartTotal = 3
	o.Message.MsgID = 2147483647
	o.Template = "{channel}_{title}_{title}_{msg_id}_{part}.{ext}"
	p, err := RenderTargetPath(o)
	name := filepath.Base(p)
	if err != nil || !utf8.ValidString(p) || len(filepath.Base(filepath.Dir(p))) > 64 || len(strings.TrimSuffix(name, ".mp4")) > 240-45 || !strings.HasSuffix(name, "_2147483647_P02.mp4") || strings.Contains(p, "..") || strings.ContainsAny(name, "/\\:*?\"<>|\x00") || strings.Count(filepath.ToSlash(p), "/") != 2 {
		t.Fatalf("不安全的路径 %q，错误 %v", p, err)
	}
	for _, template := range []string{"../../{title}", "..\\逃逸", "{bogus}", "{title}/a", "C:\\a", strings.Repeat("b", 196) + "{msg_id}.{ext}"} {
		o.Template = template
		if p, err := RenderTargetPath(o); err == nil {
			t.Errorf("模板应拒绝 %q -> %s", template, p)
		}
	}
}

func TestCategoryRulesAndPath(t *testing.T) {
	cfg := CategoryConfig{
		Enabled:       true,
		FallbackMode:  "uncategorized",
		Uncategorized: "其他",
		Rules: []CategoryRule{
			{Name: "风光摄影", Tags: []string{"#风光", "延时"}, Keywords: []string{"日落"}},
			{Name: "旅行记录", Tags: []string{"旅行", "Vlog"}},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []CategoryConfig{
		{Enabled: true, FallbackMode: "bad"},
		{Enabled: true, Uncategorized: "../escape"},
		{Enabled: true, Rules: []CategoryRule{{Name: "a/b", Tags: []string{"x"}}}},
		{Enabled: true, Rules: []CategoryRule{{Name: "空规则"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("应拒绝非法分类配置 %+v", bad)
		}
	}
	m1 := RawMessage{MsgID: 1, Caption: "海边视频 #vlog #风光", FileName: "1.mp4"}
	if got := cfg.Classify(m1); got != "风光摄影" {
		t.Fatalf("按顺序应命中第一条分类，得到 %q", got)
	}
	m2 := RawMessage{MsgID: 2, Caption: "周末日记", FileName: "海边日落.mp4"}
	if got := cfg.Classify(m2); got != "风光摄影" {
		t.Fatalf("关键词应命中分类，得到 %q", got)
	}
	m3 := RawMessage{MsgID: 3, Caption: "普通视频 #随拍", FileName: "3.mp4"}
	if got := cfg.Classify(m3); got != "其他" {
		t.Fatalf("未命中应回退未分类，得到 %q", got)
	}
	cfg.FallbackMode = "primary_tag"
	if got := cfg.Classify(m3); got != "随拍" {
		t.Fatalf("primary_tag 兜底应取首标签，得到 %q", got)
	}
	cfg.FallbackMode = "none"
	if got := cfg.Classify(m3); got != "" {
		t.Fatalf("none 兜底应返回空串，得到 %q", got)
	}
	o := pathOptions()
	o.Mode = "movie"
	o.Category = "风光摄影"
	got, err := RenderTargetPath(o)
	if err != nil || filepath.ToSlash(got) != "out/频道/风光摄影/[风景] 海岸_12/[风景] 海岸_12.mp4" {
		t.Fatalf("带分类归档路径异常 %q %v", got, err)
	}
	o.Category = "../逃逸"
	if _, err := RenderTargetPath(o); err == nil {
		t.Fatal("越界分类名未被拒绝")
	}
}
