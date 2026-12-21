package ruleengine

import (
	"testing"
)

func TestRoutingWhitelistAndCombinators(t *testing.T) {
	cfg := RoutingConfig{
		RoutingMode:   "custom_only",
		TagIngestMode: "whitelist_only",
		ExcludeTags:   []string{"#广告", "抽奖"},
		Rules: []RoutingRule{
			{
				Name:   "跳过预告",
				Action: "skip",
				Match:  RoutingMatch{Tags: []string{"纪录片", "预告"}, TagMatch: "all"},
			},
			{
				Name:   "4K纪录片",
				Action: "download",
				Match: RoutingMatch{
					Tags:        []string{"#纪录片", "4K"},
					TagMatch:    "all",
					ExcludeTags: []string{"片段"},
					MinHeight:   2160,
				},
				Target: RoutingTarget{
					TargetDir:      "/vol1/doc4k",
					CategorySubdir: "自然精选",
					MediaMode:      "movie",
					Priority:       10,
				},
			},
			{
				Name:   "普通纪录片",
				Action: "download",
				Match:  RoutingMatch{Tags: []string{"纪录片", "BBC"}, TagMatch: "any"},
			},
		},
	}.Normalize()

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	// 1) 命中源黑名单标签 -> excluded_tag
	d1 := EvaluateRouting(RawMessage{MsgID: 1, Caption: "新品发布 #纪录片 #广告", Video: true, Height: 2160}, nil, cfg)
	if d1.SkipReason != SkipExcludedTag {
		t.Fatalf("expected excluded_tag, got %+v", d1)
	}

	// 2) 命中显式 skip 规则 -> rule_skip
	d2 := EvaluateRouting(RawMessage{MsgID: 2, Caption: "地球脉动先导 #纪录片 #预告", Video: true, Height: 2160}, nil, cfg)
	if d2.SkipReason != SkipRuleSkipped {
		t.Fatalf("expected rule_skip, got %+v", d2)
	}

	// 3) 命中 AND + MinHeight 规则 -> 跨目录 + movie + 高优
	d3 := EvaluateRouting(RawMessage{MsgID: 3, Caption: "地球脉动正片 #纪录片 #4k", Video: true, Height: 2160}, nil, cfg)
	if d3.SkipReason != "" || d3.Primary.RuleName != "4K纪录片" || d3.Primary.TargetDir != "/vol1/doc4k" || d3.Primary.CategorySubdir != "自然精选" || d3.Primary.MediaMode != "movie" || d3.Primary.Priority != 10 {
		t.Fatalf("unexpected AND match result: %+v", d3)
	}

	// 4) 分辨率不足 2160p -> 回落命中第二条 OR 规则（普通纪录片）
	d4 := EvaluateRouting(RawMessage{MsgID: 4, Caption: "蓝色星球 #纪录片 #4K", Video: true, Height: 1080}, nil, cfg)
	if d4.SkipReason != "" || d4.Primary.RuleName != "普通纪录片" || d4.Primary.CategorySubdir != "普通纪录片" {
		t.Fatalf("expected fallback to 普通纪录片, got %+v", d4)
	}

	// 5) 未命中任何标签且处于 whitelist_only 模式 -> tag_not_matched
	d5 := EvaluateRouting(RawMessage{MsgID: 5, Caption: "日常随拍 #生活", Video: true, Height: 1080}, nil, cfg)
	if d5.SkipReason != SkipTagNotMatched {
		t.Fatalf("expected tag_not_matched, got %+v", d5)
	}

	// 6) 收藏夹无标签视频通过 contextTags 继承 -> 成功命中普通纪录片
	d6 := EvaluateRouting(RawMessage{MsgID: 6, Caption: "转发无文案视频", Video: true, Height: 1080}, []string{"BBC"}, cfg)
	if d6.SkipReason != "" || d6.Primary.RuleName != "普通纪录片" {
		t.Fatalf("expected context tag match, got %+v", d6)
	}
}

func TestHardlinkMultiMatchAndTagDiscovery(t *testing.T) {
	cfg := RoutingConfig{
		RoutingMode:      "custom_only",
		TagIngestMode:    "all",
		MultiMatchPolicy: "hardlink_all",
		Rules: []RoutingRule{
			{Name: "4K专区", Match: RoutingMatch{Tags: []string{"4K"}, TagMatch: "any"}},
			{Name: "科幻片", Match: RoutingMatch{Tags: []string{"科幻"}, TagMatch: "any"}},
		},
	}.Normalize()

	dec := EvaluateRouting(RawMessage{MsgID: 10, Caption: "星际穿越 #4K #科幻", Video: true}, nil, cfg)
	if dec.Primary.CategorySubdir != "4K专区" || len(dec.SecondaryRoutes) != 1 || dec.SecondaryRoutes[0].CategorySubdir != "科幻片" {
		t.Fatalf("hardlink_all failed: %+v", dec)
	}

	// 纯标签控制消息识别
	tags, reset, ok := IsPureTagTextMessage(RawMessage{MsgID: 11, Caption: "#纪录片 #4K"}, []string{"结束", "重置"})
	if !ok || reset || len(tags) != 2 || tags[0] != "纪录片" {
		t.Fatalf("pure tag parse failed: tags=%v reset=%v ok=%v", tags, reset, ok)
	}
	_, reset, ok = IsPureTagTextMessage(RawMessage{MsgID: 12, Caption: "#结束"}, []string{"结束"})
	if !ok || !reset {
		t.Fatalf("reset tag parse failed: reset=%v ok=%v", reset, ok)
	}
	if _, _, ok := IsPureTagTextMessage(RawMessage{MsgID: 13, Caption: "#纪录片", Video: true}, []string{"结束"}); ok {
		t.Fatal("video message must not be treated as pure text control tag")
	}

	// 热门标签嗅探排序
	discovered := DiscoverTags([]RawMessage{
		{MsgID: 1, Caption: "片一 #科幻 #4K", Video: true},
		{MsgID: 2, Caption: "片二 #4K", Video: true},
		{MsgID: 3, Caption: "置顶公告 #公告", Video: false},
	}, 10)
	if len(discovered) != 3 || discovered[0].Tag != "4K" || discovered[0].VideoCount != 2 || discovered[1].Tag != "科幻" {
		t.Fatalf("unexpected discovered tags: %+v", discovered)
	}
}

func TestEffectiveRoutingPreservesGlobalWhitelist(t *testing.T) {
	global := RoutingConfig{
		RoutingMode:   "custom_only",
		TagIngestMode: "whitelist_only",
		ExcludeTags:   []string{"广告"},
		Rules: []RoutingRule{
			{Name: "全局纪录片", Match: RoutingMatch{Tags: []string{"纪录片"}, TagMatch: "any"}},
		},
	}
	sourceAppend := RoutingConfig{
		RoutingMode: "append_global",
		Rules: []RoutingRule{
			{Name: "订阅美食", Match: RoutingMatch{Tags: []string{"美食"}, TagMatch: "any"}},
		},
	}
	eff := EffectiveRouting(sourceAppend, global)
	if eff.TagIngestMode != "whitelist_only" {
		t.Fatalf("append_global 丢失全局白名单: %+v", eff)
	}
	if len(eff.Rules) != 2 || eff.Rules[0].Name != "订阅美食" || eff.Rules[1].Name != "全局纪录片" {
		t.Fatalf("append_global 规则顺序异常: %+v", eff.Rules)
	}
	// 未命中任何规则的视频在合并后仍应被白名单拦截
	if d := EvaluateRouting(RawMessage{MsgID: 1, Caption: "日常 #生活", Video: true}, nil, eff); d.SkipReason != SkipTagNotMatched {
		t.Fatalf("合并配置未拦截未命中视频: %+v", d)
	}
	// 命中全局规则仍放行；黑名单合并生效
	if d := EvaluateRouting(RawMessage{MsgID: 2, Caption: "地球 #纪录片", Video: true}, nil, eff); d.SkipReason != "" {
		t.Fatalf("全局规则命中被误拦: %+v", d)
	}
	if d := EvaluateRouting(RawMessage{MsgID: 3, Caption: "美食推广 #美食 #广告", Video: true}, nil, eff); d.SkipReason != SkipExcludedTag {
		t.Fatalf("合并黑名单未生效: %+v", d)
	}
	// inherit_global 与 custom_only 语义回归
	if eff := EffectiveRouting(DefaultRoutingConfig(), global); eff.TagIngestMode != "whitelist_only" {
		t.Fatalf("inherit_global 丢失全局白名单: %+v", eff)
	}
	custom := RoutingConfig{RoutingMode: "custom_only", TagIngestMode: "all"}
	if eff := EffectiveRouting(custom, global); eff.TagIngestMode != "all" {
		t.Fatalf("custom_only 应完全独立于全局: %+v", eff)
	}
}
