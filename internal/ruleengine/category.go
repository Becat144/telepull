package ruleengine

import (
	"errors"
	"fmt"
	"strings"
)

// CategoryRule 定义一组标签/关键词到单个归档子目录名的映射，按顺序命中第一条。
type CategoryRule struct {
	Name     string   `json:"name"`
	Tags     []string `json:"tags"`
	Keywords []string `json:"keywords,omitempty"`
}

// CategoryConfig 控制按 #标签 自动分类归档目录的行为。
type CategoryConfig struct {
	Enabled       bool           `json:"enabled"`
	FallbackMode  string         `json:"fallback_mode"`
	Uncategorized string         `json:"uncategorized"`
	Rules         []CategoryRule `json:"rules"`
}

func DefaultCategoryConfig() CategoryConfig {
	return CategoryConfig{
		Enabled:       false,
		FallbackMode:  "uncategorized",
		Uncategorized: "未分类",
		Rules:         []CategoryRule{},
	}
}

// Normalize 清洗空白与前导井号，并补全默认兜底策略。
func (c CategoryConfig) Normalize() CategoryConfig {
	out := CategoryConfig{
		Enabled:       c.Enabled,
		FallbackMode:  strings.TrimSpace(c.FallbackMode),
		Uncategorized: strings.TrimSpace(c.Uncategorized),
		Rules:         make([]CategoryRule, 0, len(c.Rules)),
	}
	if out.FallbackMode == "" {
		out.FallbackMode = "uncategorized"
	}
	if out.Uncategorized == "" {
		out.Uncategorized = "未分类"
	}
	for _, r := range c.Rules {
		item := CategoryRule{Name: strings.TrimSpace(r.Name)}
		for _, t := range r.Tags {
			t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#"))
			if t != "" {
				item.Tags = append(item.Tags, t)
			}
		}
		for _, kw := range r.Keywords {
			kw = strings.TrimSpace(kw)
			if kw != "" {
				item.Keywords = append(item.Keywords, kw)
			}
		}
		if item.Name != "" || len(item.Tags) > 0 || len(item.Keywords) > 0 {
			out.Rules = append(out.Rules, item)
		}
	}
	return out
}

// Validate 校验分类目录名安全性和规则完整性。
func (c CategoryConfig) Validate() error {
	norm := c.Normalize()
	switch norm.FallbackMode {
	case "uncategorized", "primary_tag", "none":
	default:
		return errors.New("未命中兜底策略无效，仅支持 uncategorized、primary_tag 或 none")
	}
	if norm.FallbackMode != "none" {
		if _, err := safeFolderName(norm.Uncategorized); err != nil {
			return fmt.Errorf("未分类目录名无效: %w", err)
		}
	}
	for i, r := range norm.Rules {
		if _, err := safeFolderName(r.Name); err != nil {
			return fmt.Errorf("第 %d 条分类目录名无效: %w", i+1, err)
		}
		if len(r.Tags) == 0 && len(r.Keywords) == 0 {
			return fmt.Errorf("分类 %q 至少需要配置一个标签或关键词", r.Name)
		}
	}
	return nil
}

func safeFolderName(raw string) (string, error) {
	if strings.ContainsAny(raw, "/\\") || strings.Contains(raw, "..") {
		return "", errors.New("目录名不能包含路径分隔符或 ..")
	}
	return ChannelName(raw)
}

// Classify 根据配置规则将消息归类到单个安全的子目录名；未启用或无需子目录时返回空串。
func (c CategoryConfig) Classify(m RawMessage) string {
	if !c.Enabled {
		return ""
	}
	norm := c.Normalize()
	tagSet := make(map[string]bool)
	for _, t := range m.Hashtags() {
		tagSet[strings.ToLower(strings.TrimSpace(t))] = true
	}
	haystack := strings.ToLower(m.Caption + "\n" + m.FileName)
	for _, r := range norm.Rules {
		dirName, err := safeFolderName(r.Name)
		if err != nil {
			continue
		}
		matched := false
		for _, want := range r.Tags {
			if tagSet[strings.ToLower(want)] {
				matched = true
				break
			}
		}
		if !matched {
			for _, kw := range r.Keywords {
				if strings.Contains(haystack, strings.ToLower(kw)) {
					matched = true
					break
				}
			}
		}
		if matched {
			return dirName
		}
	}
	switch norm.FallbackMode {
	case "none":
		return ""
	case "primary_tag":
		if t := m.PrimaryTag(); t != "" {
			if dirName, err := safeFolderName(t); err == nil {
				return dirName
			}
		}
	}
	dirName, err := safeFolderName(norm.Uncategorized)
	if err != nil {
		return "未分类"
	}
	return dirName
}
