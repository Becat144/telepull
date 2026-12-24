package ruleengine

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	SkipExcludedTag   SkipReason = "excluded_tag"
	SkipTagNotMatched SkipReason = "tag_not_matched"
	SkipRuleSkipped   SkipReason = "rule_skip"
)

type SavedContextTagConfig struct {
	Enabled    bool     `json:"enabled"`
	TTLMinutes int      `json:"ttl_minutes"`
	ResetTags  []string `json:"reset_tags,omitempty"`
}

type RoutingMatch struct {
	Tags           []string `json:"tags"`
	TagMatch       string   `json:"tag_match"`
	ExcludeTags    []string `json:"exclude_tags,omitempty"`
	Keywords       []string `json:"keywords,omitempty"`
	MinHeight      int      `json:"min_height,omitempty"`
	MinDurationSec float64  `json:"min_duration_sec,omitempty"`
	MinSizeMB      int64    `json:"min_size_mb,omitempty"`
}

type RoutingTarget struct {
	TargetDir      string   `json:"target_dir,omitempty"`
	CategorySubdir string   `json:"category_subdir,omitempty"`
	NoSubdir       bool     `json:"no_subdir,omitempty"`
	MediaMode      string   `json:"media_mode,omitempty"`
	NamingTemplate string   `json:"naming_template,omitempty"`
	Priority       int64    `json:"priority,omitempty"`
	NFOGenres      []string `json:"nfo_genres,omitempty"`
	ExtraNFOTags   []string `json:"extra_nfo_tags,omitempty"`
}

type RoutingRule struct {
	ID      string        `json:"id,omitempty"`
	Name    string        `json:"name"`
	Enabled *bool         `json:"enabled,omitempty"`
	Action  string        `json:"action,omitempty"`
	Match   RoutingMatch  `json:"match"`
	Target  RoutingTarget `json:"target"`
}

type RoutingConfig struct {
	RoutingMode      string                `json:"routing_mode"`
	TagIngestMode    string                `json:"tag_ingest_mode"`
	ExcludeTags      []string              `json:"exclude_tags,omitempty"`
	MultiMatchPolicy string                `json:"multi_match_policy"`
	FallbackMode     string                `json:"fallback_mode"`
	UncategorizedDir string                `json:"uncategorized_dir"`
	SavedContextTag  SavedContextTagConfig `json:"saved_context_tag"`
	Rules            []RoutingRule         `json:"rules"`
}

type ResolvedRoute struct {
	RuleName       string   `json:"rule_name,omitempty"`
	TargetDir      string   `json:"target_dir,omitempty"`
	CategorySubdir string   `json:"category_subdir,omitempty"`
	MediaMode      string   `json:"media_mode,omitempty"`
	NamingTemplate string   `json:"naming_template,omitempty"`
	Priority       int64    `json:"priority,omitempty"`
	NFOGenres      []string `json:"nfo_genres,omitempty"`
	ExtraNFOTags   []string `json:"extra_nfo_tags,omitempty"`
}

type RoutingDecision struct {
	SkipReason      SkipReason      `json:"skip_reason,omitempty"`
	EffectiveTags   []string        `json:"effective_tags"`
	MatchedTags     []string        `json:"matched_tags"`
	Primary         ResolvedRoute   `json:"primary"`
	SecondaryRoutes []ResolvedRoute `json:"secondary_routes,omitempty"`
}

type DiscoveredTag struct {
	Tag          string   `json:"tag"`
	VideoCount   int      `json:"video_count"`
	MessageCount int      `json:"message_count"`
	TotalBytes   int64    `json:"total_bytes,omitempty"`
	SampleTitles []string `json:"sample_titles,omitempty"`
}

func DefaultRoutingConfig() RoutingConfig {
	return RoutingConfig{
		RoutingMode:      "inherit_global",
		TagIngestMode:    "all",
		MultiMatchPolicy: "first_match",
		FallbackMode:     "none",
		UncategorizedDir: "未分类",
		SavedContextTag: SavedContextTagConfig{
			Enabled:    false,
			TTLMinutes: 10,
			ResetTags:  []string{"结束", "重置", "clear"},
		},
		Rules: []RoutingRule{},
	}
}

func RoutingFromCategories(c CategoryConfig) RoutingConfig {
	norm := c.Normalize()
	out := DefaultRoutingConfig()
	out.RoutingMode = "custom_only"
	if !norm.Enabled {
		out.FallbackMode = "none"
		return out
	}
	out.FallbackMode = norm.FallbackMode
	out.UncategorizedDir = norm.Uncategorized
	for i, r := range norm.Rules {
		out.Rules = append(out.Rules, RoutingRule{
			ID:     fmt.Sprintf("cat_%d", i+1),
			Name:   r.Name,
			Action: "download",
			Match: RoutingMatch{
				Tags:     slices.Clone(r.Tags),
				TagMatch: "any",
				Keywords: slices.Clone(r.Keywords),
			},
			Target: RoutingTarget{
				CategorySubdir: r.Name,
				NFOGenres:      []string{r.Name},
			},
		})
	}
	return out.Normalize()
}

func cleanTagList(in []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range in {
		t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(raw), "#"))
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if !seen[key] {
			seen[key] = true
			out = append(out, t)
		}
	}
	return out
}

func cleanWordList(in []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, raw := range in {
		w := strings.TrimSpace(raw)
		if w == "" {
			continue
		}
		key := strings.ToLower(w)
		if !seen[key] {
			seen[key] = true
			out = append(out, w)
		}
	}
	return out
}

func (c RoutingConfig) Normalize() RoutingConfig {
	out := c
	out.RoutingMode = strings.TrimSpace(out.RoutingMode)
	if out.RoutingMode == "" {
		out.RoutingMode = "inherit_global"
	}
	out.TagIngestMode = strings.TrimSpace(out.TagIngestMode)
	if out.TagIngestMode == "" {
		out.TagIngestMode = "all"
	}
	out.MultiMatchPolicy = strings.TrimSpace(out.MultiMatchPolicy)
	if out.MultiMatchPolicy == "" {
		out.MultiMatchPolicy = "first_match"
	}
	out.FallbackMode = strings.TrimSpace(out.FallbackMode)
	if out.FallbackMode == "" {
		out.FallbackMode = "none"
	}
	out.UncategorizedDir = strings.TrimSpace(out.UncategorizedDir)
	if out.UncategorizedDir == "" {
		out.UncategorizedDir = "未分类"
	}
	out.ExcludeTags = cleanTagList(out.ExcludeTags)
	if out.SavedContextTag.TTLMinutes <= 0 {
		out.SavedContextTag.TTLMinutes = 10
	}
	if out.SavedContextTag.TTLMinutes > 1440 {
		out.SavedContextTag.TTLMinutes = 1440
	}
	out.SavedContextTag.ResetTags = cleanTagList(out.SavedContextTag.ResetTags)
	if len(out.SavedContextTag.ResetTags) == 0 {
		out.SavedContextTag.ResetTags = []string{"结束", "重置", "clear"}
	}
	rules := make([]RoutingRule, 0, len(c.Rules))
	for i, r := range c.Rules {
		item := r
		item.ID = strings.TrimSpace(item.ID)
		if item.ID == "" {
			item.ID = fmt.Sprintf("rule_%d", i+1)
		}
		item.Name = strings.TrimSpace(item.Name)
		item.Action = strings.TrimSpace(item.Action)
		if item.Action == "" {
			item.Action = "download"
		}
		item.Match.Tags = cleanTagList(item.Match.Tags)
		item.Match.TagMatch = strings.TrimSpace(item.Match.TagMatch)
		if item.Match.TagMatch == "" {
			item.Match.TagMatch = "any"
		}
		item.Match.ExcludeTags = cleanTagList(item.Match.ExcludeTags)
		item.Match.Keywords = cleanWordList(item.Match.Keywords)
		item.Target.TargetDir = strings.TrimSpace(item.Target.TargetDir)
		item.Target.CategorySubdir = strings.TrimSpace(item.Target.CategorySubdir)
		item.Target.MediaMode = strings.TrimSpace(item.Target.MediaMode)
		item.Target.NamingTemplate = strings.TrimSpace(item.Target.NamingTemplate)
		item.Target.NFOGenres = cleanWordList(item.Target.NFOGenres)
		item.Target.ExtraNFOTags = cleanTagList(item.Target.ExtraNFOTags)
		if item.Name == "" && len(item.Match.Tags) == 0 && len(item.Match.Keywords) == 0 {
			continue
		}
		rules = append(rules, item)
	}
	out.Rules = rules
	return out
}

func (c RoutingConfig) Validate() error {
	norm := c.Normalize()
	switch norm.RoutingMode {
	case "inherit_global", "append_global", "custom_only":
	default:
		return errors.New("路由模式无效，仅支持 inherit_global、append_global 或 custom_only")
	}
	switch norm.TagIngestMode {
	case "all", "whitelist_only":
	default:
		return errors.New("标签接收模式无效，仅支持 all 或 whitelist_only")
	}
	switch norm.MultiMatchPolicy {
	case "first_match", "hardlink_all":
	default:
		return errors.New("多标签命中策略无效，仅支持 first_match 或 hardlink_all")
	}
	switch norm.FallbackMode {
	case "uncategorized", "primary_tag", "none":
	default:
		return errors.New("未命中兜底策略无效，仅支持 uncategorized、primary_tag 或 none")
	}
	if norm.FallbackMode != "none" {
		if _, err := safeFolderName(norm.UncategorizedDir); err != nil {
			return fmt.Errorf("未分类目录名无效: %w", err)
		}
	}
	for i, r := range norm.Rules {
		if r.Name == "" {
			return fmt.Errorf("第 %d 条路由规则缺少名称", i+1)
		}
		switch r.Action {
		case "download", "skip":
		default:
			return fmt.Errorf("规则 %q 动作无效", r.Name)
		}
		switch r.Match.TagMatch {
		case "any", "all":
		default:
			return fmt.Errorf("规则 %q 标签匹配逻辑无效", r.Name)
		}
		if len(r.Match.Tags) == 0 && len(r.Match.Keywords) == 0 && r.Match.MinHeight <= 0 && r.Match.MinDurationSec <= 0 && r.Match.MinSizeMB <= 0 {
			return fmt.Errorf("规则 %q 至少需要配置一个 #标签、关键词或媒体条件", r.Name)
		}
		if r.Match.MinHeight < 0 || r.Match.MinDurationSec < 0 || r.Match.MinSizeMB < 0 {
			return fmt.Errorf("规则 %q 媒体过滤阈值不能为负数", r.Name)
		}
		if r.Action == "download" {
			subdir := r.resolvedSubdir()
			if subdir != "" {
				if _, err := safeFolderName(subdir); err != nil {
					return fmt.Errorf("规则 %q 分类子目录名无效: %w", r.Name, err)
				}
			}
			if r.Target.MediaMode != "" {
				switch r.Target.MediaMode {
				case "tvshow", "movie", "flat":
				default:
					return fmt.Errorf("规则 %q 媒体布局无效", r.Name)
				}
			}
			if r.Target.NamingTemplate != "" {
				mode := first(r.Target.MediaMode, "tvshow")
				if _, err := RenderTargetPath(PathOptions{Channel: "频道", Mode: mode, Template: r.Target.NamingTemplate, EpisodeNum: 1}); err != nil {
					return fmt.Errorf("规则 %q 命名模板无效: %w", r.Name, err)
				}
			}
			if r.Target.Priority < 0 || r.Target.Priority > 2147483647 {
				return fmt.Errorf("规则 %q 优先级超出范围", r.Name)
			}
		}
	}
	return nil
}

func (r RoutingRule) resolvedSubdir() string {
	if r.Target.NoSubdir {
		return ""
	}
	if r.Target.CategorySubdir != "" {
		return r.Target.CategorySubdir
	}
	if r.Target.TargetDir == "" {
		return r.Name
	}
	return ""
}

func ParseSourceRouting(rawJSON string) (RoutingConfig, error) {
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" || trimmed == "{}" {
		return DefaultRoutingConfig(), nil
	}
	var cfg RoutingConfig
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return RoutingConfig{}, fmt.Errorf("订阅路由规则格式错误: %w", err)
	}
	norm := cfg.Normalize()
	return norm, norm.Validate()
}

func EffectiveRouting(sourceCfg, globalCfg RoutingConfig) RoutingConfig {
	s := sourceCfg.Normalize()
	g := globalCfg.Normalize()
	switch s.RoutingMode {
	case "custom_only":
		return s
	case "append_global":
		merged := s
		merged.Rules = append(slices.Clone(s.Rules), g.Rules...)
		merged.ExcludeTags = cleanTagList(append(slices.Clone(s.ExcludeTags), g.ExcludeTags...))
		// 全局白名单是管理员显式收紧的过滤边界，追加订阅规则不得静默放开。
		if g.TagIngestMode == "whitelist_only" {
			merged.TagIngestMode = "whitelist_only"
		}
		return merged
	default: // inherit_global
		merged := g
		merged.RoutingMode = "inherit_global"
		if len(s.ExcludeTags) > 0 {
			merged.ExcludeTags = cleanTagList(append(slices.Clone(s.ExcludeTags), g.ExcludeTags...))
		}
		if s.SavedContextTag.Enabled {
			merged.SavedContextTag = s.SavedContextTag
		}
		if s.TagIngestMode == "whitelist_only" {
			merged.TagIngestMode = "whitelist_only"
		}
		return merged
	}
}

func EvaluateRouting(m RawMessage, contextTags []string, eff RoutingConfig) RoutingDecision {
	norm := eff.Normalize()
	ownTags := m.Hashtags()
	effTags := slices.Clone(ownTags)
	if len(effTags) == 0 && len(contextTags) > 0 {
		effTags = cleanTagList(contextTags)
	}
	if effTags == nil {
		effTags = []string{}
	}
	tagMap := make(map[string]string, len(effTags))
	for _, t := range effTags {
		key := strings.ToLower(strings.TrimSpace(t))
		if key != "" && tagMap[key] == "" {
			tagMap[key] = t
		}
	}
	for _, ex := range norm.ExcludeTags {
		if _, hit := tagMap[strings.ToLower(ex)]; hit {
			return RoutingDecision{SkipReason: SkipExcludedTag, EffectiveTags: effTags}
		}
	}
	haystack := strings.ToLower(m.Caption + "\n" + m.FileName)
	const mb = 1 << 20
	var matchedRoutes []ResolvedRoute
	var matchedTags []string
	seenMatchedTag := make(map[string]bool)

	for _, r := range norm.Rules {
		if r.Enabled != nil && !*r.Enabled {
			continue
		}
		if !matchRule(r.Match, m, tagMap, haystack, mb) {
			continue
		}
		if r.Action == "skip" {
			return RoutingDecision{SkipReason: SkipRuleSkipped, EffectiveTags: effTags}
		}
		for _, want := range r.Match.Tags {
			if orig, ok := tagMap[strings.ToLower(want)]; ok && !seenMatchedTag[strings.ToLower(orig)] {
				seenMatchedTag[strings.ToLower(orig)] = true
				matchedTags = append(matchedTags, orig)
			}
		}
		subdir := ""
		if rawSub := r.resolvedSubdir(); rawSub != "" {
			if safe, err := safeFolderName(rawSub); err == nil {
				subdir = safe
			}
		}
		genres := slices.Clone(r.Target.NFOGenres)
		if len(genres) == 0 && r.Name != "" {
			genres = []string{r.Name}
		}
		route := ResolvedRoute{
			RuleName:       r.Name,
			TargetDir:      r.Target.TargetDir,
			CategorySubdir: subdir,
			MediaMode:      r.Target.MediaMode,
			NamingTemplate: r.Target.NamingTemplate,
			Priority:       r.Target.Priority,
			NFOGenres:      genres,
			ExtraNFOTags:   slices.Clone(r.Target.ExtraNFOTags),
		}
		matchedRoutes = append(matchedRoutes, route)
		if norm.MultiMatchPolicy != "hardlink_all" {
			break
		}
	}

	if len(matchedRoutes) > 0 {
		if matchedTags == nil {
			matchedTags = []string{}
		}
		dec := RoutingDecision{
			EffectiveTags: effTags,
			MatchedTags:   matchedTags,
			Primary:       matchedRoutes[0],
		}
		if len(matchedRoutes) > 1 {
			dec.SecondaryRoutes = matchedRoutes[1:]
		}
		return dec
	}

	if norm.TagIngestMode == "whitelist_only" {
		return RoutingDecision{SkipReason: SkipTagNotMatched, EffectiveTags: effTags}
	}

	fallbackSubdir := ""
	switch norm.FallbackMode {
	case "none":
		fallbackSubdir = ""
	case "primary_tag":
		for _, t := range effTags {
			if safe, err := safeFolderName(t); err == nil && safe != "" {
				fallbackSubdir = safe
				break
			}
		}
		if fallbackSubdir == "" {
			if safe, err := safeFolderName(norm.UncategorizedDir); err == nil {
				fallbackSubdir = safe
			} else {
				fallbackSubdir = "未分类"
			}
		}
	case "uncategorized":
		if safe, err := safeFolderName(norm.UncategorizedDir); err == nil {
			fallbackSubdir = safe
		} else {
			fallbackSubdir = "未分类"
		}
	}
	return RoutingDecision{
		EffectiveTags: effTags,
		MatchedTags:   []string{},
		Primary:       ResolvedRoute{CategorySubdir: fallbackSubdir},
	}
}

func matchRule(cond RoutingMatch, m RawMessage, tagMap map[string]string, haystack string, mb int64) bool {
	for _, ex := range cond.ExcludeTags {
		if _, hit := tagMap[strings.ToLower(ex)]; hit {
			return false
		}
	}
	if cond.MinHeight > 0 && m.Height < cond.MinHeight {
		return false
	}
	if cond.MinDurationSec > 0 && m.DurationSec < cond.MinDurationSec {
		return false
	}
	if cond.MinSizeMB > 0 && m.Size/mb < cond.MinSizeMB {
		return false
	}
	hasTagCond := len(cond.Tags) > 0
	hasKwCond := len(cond.Keywords) > 0
	if !hasTagCond && !hasKwCond {
		return cond.MinHeight > 0 || cond.MinDurationSec > 0 || cond.MinSizeMB > 0
	}
	kwMatched := false
	for _, kw := range cond.Keywords {
		if strings.Contains(haystack, strings.ToLower(kw)) {
			kwMatched = true
			break
		}
	}
	if cond.TagMatch == "all" {
		for _, want := range cond.Tags {
			if _, ok := tagMap[strings.ToLower(want)]; !ok {
				return false
			}
		}
		if hasKwCond && !kwMatched {
			return false
		}
		return true
	}
	for _, want := range cond.Tags {
		if _, ok := tagMap[strings.ToLower(want)]; ok {
			return true
		}
	}
	return kwMatched
}

// IsPureTagTextMessage 识别收藏夹遥控器中的纯标签控制消息（不含视频媒体）。
func IsPureTagTextMessage(m RawMessage, resetTags []string) (tags []string, isReset bool, ok bool) {
	if m.Video || strings.HasPrefix(strings.ToLower(m.MIMEType), "video/") || videoExtension(m.FileName) != "" || m.Size > 0 && m.FileName != "" {
		return nil, false, false
	}
	rawTags := m.Hashtags()
	if len(rawTags) == 0 {
		return nil, false, false
	}
	for _, line := range strings.Split(m.Caption, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !isTagOnlyLine(line) {
			return nil, false, false
		}
	}
	resetMap := make(map[string]bool, len(resetTags))
	for _, rt := range resetTags {
		resetMap[strings.ToLower(strings.TrimSpace(strings.TrimLeft(rt, "#")))] = true
	}
	for _, t := range rawTags {
		if resetMap[strings.ToLower(t)] {
			return nil, true, true
		}
	}
	return cleanTagList(rawTags), false, true
}

// DiscoverTags 统计一批消息中的高频 #标签，优先按包含视频的消息次数排序。
func DiscoverTags(msgs []RawMessage, topN int) []DiscoveredTag {
	if topN <= 0 {
		topN = 50
	}
	type agg struct {
		display string
		videos  int
		total   int
		bytes   int64
		samples []string
	}
	byKey := make(map[string]*agg)
	for _, m := range msgs {
		tags := m.Hashtags()
		if len(tags) == 0 {
			continue
		}
		isVideo := m.Video || strings.HasPrefix(strings.ToLower(m.MIMEType), "video/") || videoExtension(m.FileName) != ""
		title := ""
		if isVideo {
			title = m.Title()
		}
		for _, t := range tags {
			key := strings.ToLower(strings.TrimSpace(t))
			if key == "" {
				continue
			}
			entry := byKey[key]
			if entry == nil {
				entry = &agg{display: t}
				byKey[key] = entry
			}
			entry.total++
			if isVideo {
				entry.videos++
				if m.Size > 0 {
					entry.bytes += m.Size
				}
				if title != "" && len(entry.samples) < 2 && !slices.Contains(entry.samples, title) {
					entry.samples = append(entry.samples, title)
				}
			}
		}
	}
	out := make([]DiscoveredTag, 0, len(byKey))
	for _, v := range byKey {
		out = append(out, DiscoveredTag{
			Tag:          v.display,
			VideoCount:   v.videos,
			MessageCount: v.total,
			TotalBytes:   v.bytes,
			SampleTitles: v.samples,
		})
	}
	slices.SortFunc(out, func(a, b DiscoveredTag) int {
		if c := cmp.Compare(b.VideoCount, a.VideoCount); c != 0 {
			return c
		}
		if c := cmp.Compare(b.MessageCount, a.MessageCount); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Tag), strings.ToLower(b.Tag))
	})
	if len(out) > topN {
		out = out[:topN]
	}
	return out
}
