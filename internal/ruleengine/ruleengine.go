package ruleengine

import (
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Rule struct {
	AllowAnimated   bool     `json:"allow_animated"`
	MinSizeMB       int64    `json:"min_size_mb"`
	MaxSizeMB       int64    `json:"max_size_mb"`
	MinDurationSec  float64  `json:"min_duration_sec"`
	MaxDurationSec  float64  `json:"max_duration_sec"`
	MinHeight       int      `json:"min_height"`
	ExcludeKeywords []string `json:"exclude_keywords"`
	ExcludeRegex    string   `json:"exclude_regex"`
	IncludeKeywords []string `json:"include_keywords"`
}

func DefaultRule() Rule { return Rule{MinSizeMB: 5, MinDurationSec: 10} }

// WithOverrides 只覆盖源显式指定的字段，零值可关闭已有阈值。
func (r Rule) WithOverrides(data []byte) (Rule, error) {
	r.IncludeKeywords = slices.Clone(r.IncludeKeywords)
	r.ExcludeKeywords = slices.Clone(r.ExcludeKeywords)
	if len(data) > 0 {
		if err := json.Unmarshal(data, &r); err != nil {
			return Rule{}, err
		}
	}
	if _, err := regexp.Compile(r.ExcludeRegex); err != nil {
		return Rule{}, err
	}
	return r, nil
}

type SkipReason string

const (
	SkipNotVideo        SkipReason = "not_video"
	SkipAnimated        SkipReason = "animated"
	SkipTooSmall        SkipReason = "too_small"
	SkipTooLarge        SkipReason = "too_large"
	SkipTooShort        SkipReason = "too_short"
	SkipTooLong         SkipReason = "too_long"
	SkipLowResolution   SkipReason = "low_resolution"
	SkipExcludedKeyword SkipReason = "excluded_keyword"
	SkipExcludedRegex   SkipReason = "excluded_regex"
	SkipMissingKeyword  SkipReason = "missing_keyword"
	SkipInvalidRegex    SkipReason = "invalid_regex"
)

func videoExtension(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".mp4", ".mkv", ".mov", ".webm", ".ts", ".avi", ".m4v":
		return ext
	}
	return ""
}

func containsKeyword(words []string, caption, name, member string) bool {
	for _, word := range words {
		word = strings.ToLower(strings.TrimSpace(word))
		if word != "" && (strings.Contains(caption, word) || strings.Contains(name, word) || strings.Contains(member, word)) {
			return true
		}
	}
	return false
}

// Filter 返回第一个跳过原因，空串表示通过。启用下限时缺失元数据按零处理。
func (r Rule) Filter(m RawMessage) SkipReason {
	return r.filter(m, "")
}

// 合集主标题供命名使用，成员自身的正文仍参与关键词及正则过滤。
func (r Rule) filter(m RawMessage, member string) SkipReason {
	const mb = 1 << 20
	switch {
	case !m.Video && !strings.HasPrefix(strings.ToLower(m.MIMEType), "video/") && videoExtension(m.FileName) == "":
		return SkipNotVideo
	case m.Animated && !r.AllowAnimated:
		return SkipAnimated
	case m.Size/mb < r.MinSizeMB:
		return SkipTooSmall
	case r.MaxSizeMB > 0 && m.Size > 0 && (m.Size-1)/mb >= r.MaxSizeMB:
		return SkipTooLarge
	case m.DurationSec < r.MinDurationSec:
		return SkipTooShort
	case r.MaxDurationSec > 0 && m.DurationSec > r.MaxDurationSec:
		return SkipTooLong
	case m.Height < r.MinHeight:
		return SkipLowResolution
	}
	caption, name := strings.ToLower(m.Caption), strings.ToLower(m.FileName)
	lowerMember := strings.ToLower(member)
	if containsKeyword(r.ExcludeKeywords, caption, name, lowerMember) {
		return SkipExcludedKeyword
	}
	if r.ExcludeRegex != "" {
		re, err := regexp.Compile(r.ExcludeRegex)
		if err != nil {
			return SkipInvalidRegex
		}
		if re.MatchString(m.Caption) || re.MatchString(m.FileName) || (member != "" && re.MatchString(member)) {
			return SkipExcludedRegex
		}
	}
	if len(r.IncludeKeywords) > 0 && !containsKeyword(r.IncludeKeywords, caption, name, lowerMember) {
		return SkipMissingKeyword
	}
	return ""
}

type RuleResult struct {
	RawMessage
	SkipReason           SkipReason
	PartIndex, PartTotal int
}

// EvaluateGroup 处理同一对话的消息副本，保留被过滤项供调用方记录审计。
func EvaluateGroup(msgs []RawMessage, r Rule) []RuleResult {
	sorted := slices.Clone(msgs)
	slices.SortStableFunc(sorted, func(a, b RawMessage) int { return cmp.Compare(a.MsgID, b.MsgID) })
	captions := make(map[int64]string)
	for _, m := range sorted {
		if m.GroupedID != 0 && captions[m.GroupedID] == "" && strings.TrimSpace(m.Caption) != "" {
			captions[m.GroupedID] = m.Caption
		}
	}
	results := make([]RuleResult, len(sorted))
	totals := make(map[int64]int)
	for i, m := range sorted {
		var member string
		if caption := captions[m.GroupedID]; caption != "" {
			member = m.Caption
			m.Caption = caption
		}
		result := RuleResult{RawMessage: m, SkipReason: r.filter(m, member)}
		if result.SkipReason == "" {
			if m.GroupedID == 0 {
				result.PartIndex, result.PartTotal = 1, 1
			} else {
				totals[m.GroupedID]++
				result.PartIndex = totals[m.GroupedID]
			}
		}
		results[i] = result
	}
	for i, m := range results {
		if m.GroupedID != 0 && m.SkipReason == "" {
			results[i].PartTotal = totals[m.GroupedID]
		}
	}
	return results
}

// MergeMediaGroup 按默认规则仅返回通过过滤的成员。
func MergeMediaGroup(msgs []RawMessage) []RuleResult {
	return slices.DeleteFunc(EvaluateGroup(msgs, DefaultRule()), func(m RuleResult) bool { return m.SkipReason != "" })
}
