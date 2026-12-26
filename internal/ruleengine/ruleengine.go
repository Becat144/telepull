package ruleengine

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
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
	// #24 横竖屏筛选。空值继承，显式 all 取消限制。
	Orientation       string  `json:"orientation"`
	RatioMin          float64 `json:"ratio_min"`
	RatioMax          float64 `json:"ratio_max"`
	UnknownDimensions string  `json:"unknown_dimensions"`
	// #25 视频编码筛选，未知编码可下载后复核。
	AllowedCodecs []string `json:"allowed_codecs"`
	UnknownCodec  string   `json:"unknown_codec"`
	// #26 文件格式筛选，黑名单优先于白名单。
	ExtensionsAllow  []string `json:"extensions_allow"`
	ExtensionsDeny   []string `json:"extensions_deny"`
	MissingExtension string   `json:"missing_extension"`
}

func DefaultRule() Rule { return Rule{MinSizeMB: 5, MinDurationSec: 10} }

// WithOverrides 只覆盖源显式指定的字段，零值可关闭已有阈值。
func (r Rule) WithOverrides(data []byte) (Rule, error) {
	r.IncludeKeywords = slices.Clone(r.IncludeKeywords)
	r.ExcludeKeywords = slices.Clone(r.ExcludeKeywords)
	r.AllowedCodecs = slices.Clone(r.AllowedCodecs)
	r.ExtensionsAllow = slices.Clone(r.ExtensionsAllow)
	r.ExtensionsDeny = slices.Clone(r.ExtensionsDeny)
	if len(data) > 0 {
		if err := json.Unmarshal(data, &r); err != nil {
			return Rule{}, err
		}
	}
	if _, err := regexp.Compile(r.ExcludeRegex); err != nil {
		return Rule{}, err
	}
	r.AllowedCodecs = normalizeCodecs(r.AllowedCodecs)
	r.ExtensionsAllow = normalizeExtensions(r.ExtensionsAllow)
	r.ExtensionsDeny = normalizeExtensions(r.ExtensionsDeny)
	switch r.Orientation {
	case "", "all", "landscape", "portrait", "square":
	default:
		return Rule{}, errors.New("方向筛选值无效")
	}
	switch r.UnknownDimensions {
	case "", "allow", "skip":
	default:
		return Rule{}, errors.New("未知尺寸策略无效")
	}
	switch r.UnknownCodec {
	case "", "allow", "skip", "probe_after_download":
	default:
		return Rule{}, errors.New("未知编码策略无效")
	}
	switch r.MissingExtension {
	case "", "allow", "skip":
	default:
		return Rule{}, errors.New("缺失扩展名策略无效")
	}
	if r.RatioMin < 0 || r.RatioMax < 0 || r.RatioMax > 0 && r.RatioMin > r.RatioMax {
		return Rule{}, errors.New("宽高比范围无效")
	}
	if lo, hi, ok := orientationBounds(r.Orientation); ok {
		if r.RatioMin > 0 {
			lo = max(lo, r.RatioMin)
		}
		if r.RatioMax > 0 {
			hi = min(hi, r.RatioMax)
		}
		if lo > hi {
			return Rule{}, errors.New("方向与宽高比范围的交集为空")
		}
	}
	for _, ext := range append(slices.Clone(r.ExtensionsAllow), r.ExtensionsDeny...) {
		if !validExtension(ext) {
			return Rule{}, errors.New("扩展名只能包含字母和数字")
		}
	}
	return r, nil
}

type SkipReason string

const (
	SkipNotVideo          SkipReason = "not_video"
	SkipAnimated          SkipReason = "animated"
	SkipTooSmall          SkipReason = "too_small"
	SkipTooLarge          SkipReason = "too_large"
	SkipTooShort          SkipReason = "too_short"
	SkipTooLong           SkipReason = "too_long"
	SkipLowResolution     SkipReason = "low_resolution"
	SkipExcludedKeyword   SkipReason = "excluded_keyword"
	SkipExcludedRegex     SkipReason = "excluded_regex"
	SkipMissingKeyword    SkipReason = "missing_keyword"
	SkipInvalidRegex      SkipReason = "invalid_regex"
	SkipOrientation       SkipReason = "orientation_mismatch"
	SkipUnknownDimensions SkipReason = "unknown_dimensions"
	SkipCodec             SkipReason = "codec_mismatch"
	SkipUnknownCodec      SkipReason = "unknown_codec"
	SkipExtension         SkipReason = "extension_filtered"
	SkipMissingExtension  SkipReason = "missing_extension"
	SkipTopicMismatch     SkipReason = "topic_mismatch"
	SkipSenderFiltered    SkipReason = "sender_filtered"
	SkipAdFiltered        SkipReason = "ad_filtered"
	SkipAdReview          SkipReason = "ad_review"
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
	if reason := r.filterMediaShape(m); reason != "" {
		return reason
	}
	return ""
}

// orientationBounds 返回方向对应的宽高比闭区间。近方形取 0.95 至 1.05。
func orientationBounds(orientation string) (lo, hi float64, ok bool) {
	switch orientation {
	case "landscape":
		return 1.05, math.Inf(1), true
	case "portrait":
		return 0, 0.95, true
	case "square":
		return 0.95, 1.05, true
	}
	return 0, 0, false
}

// DisplayDimensions 按旋转标记换算显示宽高，90/270 度交换宽高。
func (m RawMessage) DisplayDimensions() (width, height int) {
	width, height = m.Width, m.Height
	rotation := ((m.Rotation % 360) + 360) % 360
	if rotation == 90 || rotation == 270 {
		width, height = height, width
	}
	return width, height
}

func validExtension(ext string) bool {
	if ext == "" {
		return false
	}
	for _, c := range ext {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func normalizeExtensions(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool)
	for _, ext := range list {
		ext = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), "."))
		if ext != "" && !seen[ext] {
			seen[ext] = true
			out = append(out, ext)
		}
	}
	return out
}

func normalizeCodecs(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool)
	for _, codec := range list {
		codec = NormalizeCodec(codec)
		if codec != "" && !seen[codec] {
			seen[codec] = true
			out = append(out, codec)
		}
	}
	return out
}

// NormalizeCodec 归一化编码别名，未知别名统一小写；绝不按容器后缀猜测编码。
func NormalizeCodec(codec string) string {
	codec = strings.ToLower(strings.TrimSpace(codec))
	switch codec {
	case "avc1", "h264", "h.264", "x264", "avc":
		return "h264"
	case "hev1", "hvc1", "h265", "h.265", "hevc", "x265":
		return "hevc"
	case "av01", "av1":
		return "av1"
	case "vp09", "vp9":
		return "vp9"
	}
	return codec
}

// lastExtension 取原始文件名最后一个扩展名，video.mp4.exe 得到 exe。
func lastExtension(name string) string {
	base := name
	if i := strings.LastIndexAny(base, "/\\"); i >= 0 {
		base = base[i+1:]
	}
	i := strings.LastIndex(base, ".")
	if i <= 0 || i == len(base)-1 {
		return ""
	}
	return strings.ToLower(base[i+1:])
}

// filterMediaShape 实现 #24 方向、#25 编码与 #26 扩展名筛选。
func (r Rule) filterMediaShape(m RawMessage) SkipReason {
	width, height := m.DisplayDimensions()
	hasOrientation := r.Orientation != "" && r.Orientation != "all"
	hasRatio := r.RatioMin > 0 || r.RatioMax > 0
	if hasOrientation || hasRatio {
		if width <= 0 || height <= 0 {
			if r.UnknownDimensions == "skip" {
				return SkipUnknownDimensions
			}
		} else {
			ratio := float64(width) / float64(height)
			lo, hi := 0.0, math.Inf(1)
			if boundsLo, boundsHi, ok := orientationBounds(r.Orientation); ok {
				lo, hi = boundsLo, boundsHi
			}
			if r.RatioMin > 0 {
				lo = max(lo, r.RatioMin)
			}
			if r.RatioMax > 0 {
				hi = min(hi, r.RatioMax)
			}
			if ratio < lo || ratio > hi {
				return SkipOrientation
			}
		}
	}
	if len(r.AllowedCodecs) > 0 {
		codec := NormalizeCodec(m.CodecHint)
		if codec == "" {
			switch r.UnknownCodec {
			case "skip":
				return SkipUnknownCodec
			case "probe_after_download":
				// 下载后由媒体探测复核，此处放行。
			default:
			}
		} else if !slices.Contains(r.AllowedCodecs, codec) {
			return SkipCodec
		}
	}
	if len(r.ExtensionsAllow) > 0 || len(r.ExtensionsDeny) > 0 || r.MissingExtension != "" {
		ext := lastExtension(m.FileName)
		if ext == "" {
			if r.MissingExtension == "skip" {
				return SkipMissingExtension
			}
		} else {
			if slices.Contains(r.ExtensionsDeny, ext) {
				return SkipExtension
			}
			if len(r.ExtensionsAllow) > 0 && !slices.Contains(r.ExtensionsAllow, ext) {
				return SkipExtension
			}
		}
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
