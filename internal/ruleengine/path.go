package ruleengine

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type PathOptions struct {
	TargetDir, Channel, Category, Mode, Template string
	Date                                         time.Time
	EpisodeNum                                   int
	Message                                      RuleResult
}

func isEmojiOrNoise(r rune) bool {
	return r == '\u200b' || r == '\u200d' || r == '\ufe0e' || r == '\ufe0f' || r == '\u20e3' ||
		(r >= 0x1F000 && r <= 0x1FAFF) ||
		(r >= 0x2600 && r <= 0x27BF) ||
		(r >= 0x2300 && r <= 0x23FF) ||
		(r >= 0x2B00 && r <= 0x2BFF) ||
		(r >= 0xFE00 && r <= 0xFE0F) ||
		(r >= 0xE0100 && r <= 0xE01EF)
}

func isWindowsReservedStem(stem string) bool {
	switch strings.ToUpper(strings.TrimSpace(stem)) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func escapeWindowsReservedName(s string) string {
	if s == "" {
		return ""
	}
	stem, _, _ := strings.Cut(s, ".")
	if isWindowsReservedStem(stem) {
		return "_" + s
	}
	return s
}

func sanitize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return -1
		case isEmojiOrNoise(r):
			return ' '
		case strings.ContainsRune("/\\:*?\"<>|", r):
			return '_'
		}
		return r
	}, s)
	s = strings.ReplaceAll(s, "..", "")
	s = multiSpace.ReplaceAllString(s, " ")
	s = strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '.' })
	if runtime.GOOS == "windows" {
		return escapeWindowsReservedName(s)
	}
	return s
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

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimFunc(s[:i], func(r rune) bool {
				return unicode.IsSpace(r) || strings.ContainsRune("._-，,。、；;！!？?|", r)
			})
		}
		count++
	}
	return s
}

var (
	urlLine         = regexp.MustCompile(`(?i)^(?:(?:https?://|tg://|www\.|t\.me/)\S+\s*)+$`)
	inlineURL       = regexp.MustCompile(`(?i)(?:https?://|tg://|www\.|t\.me/)\S+`)
	adHandle        = regexp.MustCompile(`(?i)(?:^|[\s_\-.|])(?:(?:tg|tele|telegram)[\s_\-.]*)?@[a-z0-9_]{3,}`)
	tailTags        = regexp.MustCompile(`(?:\s*#[\pL\pM\pN_]+)+$`)
	midTagHash      = regexp.MustCompile(`(^|\s)#([\pL\pM\pN_]+)`)
	tagMetaWords    = regexp.MustCompile(`(?i)(?:作者|出处|来源|标签|合集|关键词|tags?|from|by|via)`)
	genericFileName = regexp.MustCompile(`(?i)^(?:\d+|(?:tw|vid|video|img|image|doc|document|file|clip|movie|mp4|mov|tg|telegram|screen|rec|cam|wx|qq|douyin|tiktok)[_\-\s]*\d+(?:[_\-\s]*\d+)*|\d{4}[-_.]?\d{2}[-_.]?\d{2}(?:[T_\-\s]\d{2}[-_:.]?\d{2}[-_:.]?\d{2})?(?:\s*\(\d+\))?|\d{1,2}月\d{1,2}日(?:\s*\(\d+\))?|[0-9a-f]{16,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)
	multiSpace      = regexp.MustCompile(`\s+`)
	multiUnder      = regexp.MustCompile(`_{2,}`)
	emptyBrackets   = regexp.MustCompile(`(?:\[\s*\]|\(\s*\)|【\s*】)`)
	variable        = regexp.MustCompile(`\{[^{}]*\}`)
)

func stripAdHandles(s string) string {
	s = inlineURL.ReplaceAllString(s, " ")
	for {
		next := adHandle.ReplaceAllString(s, " ")
		if next == s {
			break
		}
		s = next
	}
	return s
}

func isTagOnlyLine(line string) bool {
	s := stripAdHandles(line)
	s = hashtag.ReplaceAllString(s, " ")
	s = tagMetaWords.ReplaceAllString(s, " ")
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func trimDecorations(s string) string {
	s = multiSpace.ReplaceAllString(s, " ")
	s = multiUnder.ReplaceAllString(s, "_")
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("._-|·：:，,。、", r)
	})
}

// PrimaryTag 返回消息中首个清洗后的标签（不含井号），用于归类前缀与 {tag} 变量。
func (m RawMessage) PrimaryTag() string {
	for _, raw := range m.Hashtags() {
		tag := truncateRunes(trimDecorations(sanitize(raw)), 24)
		if tag != "" {
			return tag
		}
	}
	return ""
}

// CleanFileName 返回去除扩展名、频道广告水印与非法字符后的原始文件名。
func (m RawMessage) CleanFileName() string {
	name := path.Base(strings.ReplaceAll(m.FileName, "\\", "/"))
	stem := strings.TrimSuffix(name, path.Ext(name))
	stem = stripAdHandles(stem)
	stem = midTagHash.ReplaceAllString(stem, "$1$2")
	return trimDecorations(sanitize(stem))
}

const maxTitleRunes = 45

// Title 智能提取并清洗视频标题：跳过纯链接与纯标签行，纯标签消息优先回退有意义的原始文件名。
func (m RawMessage) Title() string {
	for _, line := range strings.Split(m.Caption, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || urlLine.MatchString(line) || isTagOnlyLine(line) {
			continue
		}
		cleaned := stripAdHandles(line)
		cleaned = tailTags.ReplaceAllString(cleaned, "")
		cleaned = midTagHash.ReplaceAllString(cleaned, "$1$2")
		cleaned = trimDecorations(sanitize(cleaned))
		if cleaned != "" {
			return truncateRunes(cleaned, maxTitleRunes)
		}
	}
	cleanName := m.CleanFileName()
	if cleanName != "" && !genericFileName.MatchString(cleanName) {
		return truncateRunes(cleanName, maxTitleRunes)
	}
	if tag := m.PrimaryTag(); tag != "" {
		return tag
	}
	if cleanName != "" {
		return truncateRunes(cleanName, maxTitleRunes)
	}
	return fmt.Sprintf("Video_%d", m.MsgID)
}

// DisplayTitle 返回带首标签归类前缀的展示标题（如 "[黑椒盖饭] 标题"），避免与标题重复。
func (m RawMessage) DisplayTitle() string {
	title := m.Title()
	tag := m.PrimaryTag()
	if tag == "" || strings.EqualFold(title, tag) {
		return title
	}
	lowerTitle := strings.ToLower(title)
	lowerTag := strings.ToLower(tag)
	if strings.HasPrefix(lowerTitle, "["+lowerTag+"]") || strings.HasPrefix(lowerTitle, "【"+lowerTag+"】") {
		return title
	}
	for _, sep := range []string{" ", "_", "-", "：", ":"} {
		if strings.HasPrefix(lowerTitle, lowerTag+sep) {
			if rest := trimDecorations(title[len(tag)+len(sep):]); rest != "" {
				title = rest
			}
			break
		}
	}
	return "[" + tag + "] " + title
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
	category := ""
	if strings.TrimSpace(o.Category) != "" {
		category, err = safeFolderName(o.Category)
		if err != nil {
			return "", errors.New("分类目录名无效")
		}
		dir = filepath.Join(dir, category)
	}
	custom := strings.TrimSpace(o.Template) != ""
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
		pattern = first(pattern, "{title}_{msg_id}"+suffix)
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
	titleSource := m.DisplayTitle()
	if custom {
		titleSource = m.Title()
	}
	values := map[string]string{
		"{channel}":  channel,
		"{category}": category,
		"{year}":     year,
		"{month}":    date.Format("01"),
		"{date}":     date.Format("2006-01-02"),
		"{msg_id}":   strconv.FormatInt(m.MsgID, 10),
		"{tag}":      m.PrimaryTag(),
		"{filename}": first(m.CleanFileName(), fmt.Sprintf("Video_%d", m.MsgID)),
		"{part}":     part,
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
		title = truncate(titleSource, remaining/count)
	}
	rendered := render(title)
	if custom && (values["{tag}"] == "" || values["{category}"] == "") {
		rendered = emptyBrackets.ReplaceAllString(rendered, "")
	}
	stem := sanitize(rendered)
	if custom && runtime.GOOS == "windows" && (values["{tag}"] == "" || values["{category}"] == "") {
		stem = escapeWindowsReservedName(trimDecorations(stem))
	}
	if stem == "" || !filepath.IsLocal(stem) || len(stem) > budget {
		return "", errors.New("文件名无效")
	}
	if o.Mode == "movie" {
		dir = filepath.Join(dir, stem)
	}
	return filepath.Join(dir, stem+ext), nil
}
