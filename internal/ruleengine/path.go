package ruleengine

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type PathOptions struct {
	TargetDir, Channel, Mode, Template string
	Date                               time.Time
	EpisodeNum                         int
	Message                            RuleResult
}

func sanitize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return -1
		case strings.ContainsRune("/\\:*?\"<>|", r):
			return '_'
		}
		return r
	}, s)
	s = strings.ReplaceAll(s, "..", "")
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '.' })
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var (
	urlLine  = regexp.MustCompile(`(?i)^(?:(?:https?://|tg://|www\.|t\.me/)\S+\s*)+$`)
	tailTags = regexp.MustCompile(`(?:\s+#[\pL\pM\pN_]+)+$`)
	variable = regexp.MustCompile(`\{[^{}]*\}`)
)

func (m RawMessage) Title() string {
	for _, line := range strings.Split(m.Caption, "\n") {
		line = strings.TrimSpace(line)
		if urlLine.MatchString(line) {
			continue
		}
		// 短标签可作为标题的一部分，长串标签只用于媒体元数据。
		if tags := tailTags.FindString(line); utf8.RuneCountInString(tags) > 32 {
			line = strings.TrimSuffix(line, tags)
		}
		if title := sanitize(line); title != "" {
			return title
		}
	}
	name := path.Base(strings.ReplaceAll(m.FileName, "\\", "/"))
	if title := sanitize(strings.TrimSuffix(name, path.Ext(name))); title != "" {
		return title
	}
	return fmt.Sprintf("Video_%d", m.MsgID)
}

// ChannelName 统一归档路径和自定义海报使用的频道目录名。
func ChannelName(title string) (string, error) {
	channel := sanitize(truncate(sanitize(title), 64))
	if channel == "" || !filepath.IsLocal(channel) {
		return "", errors.New("频道名无效")
	}
	return channel, nil
}

// RenderTargetPath 只生成路径，不访问文件系统。目标根目录由调用方预先授权。
// 自定义模板只定义文件名，末尾的 {ext} 可带点或省略，扩展名自动补全。
func RenderTargetPath(o PathOptions) (string, error) {
	m := o.Message
	channel, err := ChannelName(o.Channel)
	if err != nil {
		return "", err
	}
	date := o.Date
	if date.IsZero() {
		date = time.Unix(m.Date, 0).UTC()
	}
	year := date.Format("2006")
	ext := first(videoExtension(m.FileName), ".mp4")
	part := ""
	if m.PartTotal > 1 {
		part = fmt.Sprintf("P%02d", m.PartIndex)
	}
	dir := filepath.Join(o.TargetDir, channel)
	pattern := o.Template
	suffix := ""
	if part != "" {
		suffix = "_{part}"
	}
	switch o.Mode {
	case "tvshow":
		if o.EpisodeNum < 1 {
			return "", errors.New("缺少已分配的分集编号")
		}
		dir = filepath.Join(dir, "Season "+year)
		pattern = first(pattern, fmt.Sprintf("{channel} S%sE%04d - {title}", year, o.EpisodeNum)+suffix)
	case "movie":
		pattern = first(pattern, "{date}_{title}_{msg_id}"+suffix)
	case "flat":
		pattern = first(pattern, "{title}_{msg_id}"+suffix)
	default:
		return "", errors.New("未知归档模式")
	}
	if strings.ContainsAny(pattern, "/\\") || strings.Contains(pattern, "..") {
		return "", errors.New("模板不能包含路径")
	}
	if strings.HasSuffix(pattern, "{ext}") {
		pattern = strings.TrimSuffix(strings.TrimSuffix(pattern, "{ext}"), ".")
	}
	if strings.Contains(pattern, "{ext}") || strings.ContainsAny(variable.ReplaceAllString(pattern, ""), "{}") {
		return "", errors.New("模板变量格式错误")
	}
	values := map[string]string{
		"{channel}": channel,
		"{year}":    year,
		"{month}":   date.Format("01"),
		"{date}":    date.Format("2006-01-02"),
		"{msg_id}":  strconv.FormatInt(m.MsgID, 10),
		"{part}":    part,
	}
	// 固定段先占用预算，重复的标题占位符平分剩余字节。替换值不再解析为模板。
	count := strings.Count(pattern, "{title}")
	unknown := false
	render := func(title string) string {
		return variable.ReplaceAllStringFunc(pattern, func(key string) string {
			if key == "{title}" {
				return title
			}
			value, ok := values[key]
			if !ok {
				unknown = true
			}
			return value
		})
	}
	const budget = 240 - 45
	remaining := budget - len(render(""))
	if unknown || remaining < 0 {
		return "", errors.New("模板含未知变量或固定部分超长")
	}
	title := ""
	if count > 0 {
		title = truncate(m.Title(), remaining/count)
	}
	stem := sanitize(render(title))
	if stem == "" || !filepath.IsLocal(stem) || len(stem) > budget {
		return "", errors.New("文件名无效")
	}
	if o.Mode == "movie" {
		dir = filepath.Join(dir, stem)
	}
	return filepath.Join(dir, stem+ext), nil
}
