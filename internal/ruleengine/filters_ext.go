package ruleengine

import (
	"path"
	"slices"
	"strconv"
	"strings"
)

// SourceScope 描述订阅级话题与发送人范围（#11、#12），保存在 sources.scope_json。
type SourceScope struct {
	TopicIDs           []int64  `json:"topic_ids"`
	IncludeGeneral     bool     `json:"include_general"`
	UnknownTopicPolicy string   `json:"unknown_topic_policy"`
	AllowSenders       []string `json:"allow_senders"`
	DenySenders        []string `json:"deny_senders"`
	AdminsOnly         bool     `json:"admins_only"`
}

// Empty 表示未设置任何范围限制，保持整群订阅的旧行为。
func (sc SourceScope) Empty() bool {
	return len(sc.TopicIDs) == 0 && !sc.IncludeGeneral && len(sc.AllowSenders) == 0 && len(sc.DenySenders) == 0 && !sc.AdminsOnly
}

// senderKey 生成 "user:123" 形式的稳定发送人键。
func senderKey(kind string, id int64) string {
	if kind == "" || id == 0 {
		return ""
	}
	return kind + ":" + strconv.FormatInt(id, 10)
}

func normalizeSenderKeys(list []string) []string {
	out := make([]string, 0, len(list))
	for _, key := range list {
		key = strings.ToLower(strings.TrimSpace(key))
		if key != "" {
			out = append(out, key)
		}
	}
	return out
}

// EvaluateScope 先校验话题范围，再按排除、允许、管理员顺序校验发送人。
// adminsSupported 为 false 时不得放宽 AdminsOnly，无法确认的消息进入待确认。
func (sc SourceScope) EvaluateScope(m RawMessage, adminsSupported bool) SkipReason {
	if len(sc.TopicIDs) > 0 || sc.IncludeGeneral {
		if m.TopicID > 0 {
			if !slices.Contains(sc.TopicIDs, m.TopicID) {
				return SkipTopicMismatch
			}
		} else if m.IsForumTopic || m.ReplyToMsgID == 0 {
			// 论坛主区或普通群消息视为"普通话题"。
			if !sc.IncludeGeneral {
				return SkipTopicMismatch
			}
		} else {
			switch sc.UnknownTopicPolicy {
			case "skip":
				return SkipTopicMismatch
			default:
			}
		}
	}
	deny := normalizeSenderKeys(sc.DenySenders)
	allow := normalizeSenderKeys(sc.AllowSenders)
	if len(deny) > 0 || len(allow) > 0 || sc.AdminsOnly {
		key := strings.ToLower(senderKey(m.SenderKind, m.SenderID))
		if key == "" {
			// 匿名或身份缺失时严格拒绝，不能靠昵称推断。
			return SkipSenderFiltered
		}
		if slices.Contains(deny, key) {
			return SkipSenderFiltered
		}
		if len(allow) > 0 && !slices.Contains(allow, key) {
			return SkipSenderFiltered
		}
		if sc.AdminsOnly && (!adminsSupported || !m.IsAdmin) {
			return SkipSenderFiltered
		}
	}
	return ""
}

var subtitleExtensions = []string{"srt", "ass", "ssa", "vtt"}

const maxSubtitleSize = 10 << 20

// IsSubtitleAttachment 识别不超过 10 MiB 的外挂字幕附件（#36）。
// 返回去扩展名的主文件名、扩展名和语言标记；伪装成字幕的可执行文件不通过。
func IsSubtitleAttachment(m RawMessage) (stem, ext, lang string, ok bool) {
	name := strings.TrimSpace(m.FileName)
	if name == "" || m.Size <= 0 || m.Size > maxSubtitleSize {
		return "", "", "", false
	}
	base := path.Base(strings.ReplaceAll(name, "\\", "/"))
	ext = strings.ToLower(strings.TrimPrefix(path.Ext(base), "."))
	if !slices.Contains(subtitleExtensions, ext) {
		return "", "", "", false
	}
	stem = strings.TrimSuffix(base, path.Ext(base))
	// 影片.zh-Hans.srt -> 影片 / zh-Hans
	if i := strings.LastIndex(stem, "."); i > 0 {
		candidate := stem[i+1:]
		if isLangTag(candidate) {
			lang = candidate
			stem = stem[:i]
		}
	}
	if stem == "" {
		return "", "", "", false
	}
	return stem, ext, lang, true
}

// isLangTag 接受 zh、en、zh-Hans、pt-BR、chi 等常见语言标记。
func isLangTag(tag string) bool {
	if tag == "" || len(tag) > 12 {
		return false
	}
	for _, part := range strings.Split(tag, "-") {
		if part == "" || len(part) > 8 {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return false
			}
		}
	}
	return true
}
