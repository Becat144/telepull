// Package ruleengine 提供不依赖外部状态的消息解析、过滤、合集归并与命名。
package ruleengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type RawMessage struct {
	MsgID, GroupedID, Date      int64
	DocumentID, DCID, Size      int64
	FileName, MIMEType, Caption string
	Video, Animated             bool
	DurationSec                 float64
	Width, Height               int
}

func (m RawMessage) FileUniqueID() string {
	if m.DCID <= 0 || m.DocumentID == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", m.DCID, m.DocumentID)
}

var (
	hashtag        = regexp.MustCompile(`#[\pL\pM\pN_]+`)
	emptyAttribute = regexp.MustCompile(`^\{\s*\}$`)
)

// Hashtags 返回按首次出现顺序去重的标签，不含井号。
func (m RawMessage) Hashtags() []string {
	var tags []string
	seen := make(map[string]bool)
	for _, tag := range hashtag.FindAllString(m.Caption, -1) {
		if !seen[tag] {
			tags = append(tags, tag[1:])
			seen[tag] = true
		}
	}
	return tags
}

// intID 兼容带引号的整数，避免经由浮点数丢失精度。
type intID int64

func (v *intID) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	n, err := strconv.ParseInt(strings.Trim(string(b), "\""), 10, 64)
	*v = intID(n)
	return err
}

type messageJSON struct {
	ID, GroupedID       intID
	Group               intID `json:"grouped_id"`
	Date                int64
	Message, Text, File string
	Media               struct {
		Document struct {
			ID, DCID   intID
			DC         intID `json:"dc_id"`
			Size       int64
			MIMEType   string
			MIME       string `json:"mime_type"`
			Attributes []json.RawMessage
		}
	}
}

type attribute struct {
	Constructor    string `json:"_"`
	Type, FileName string
	File           string `json:"file_name"`
	Duration       *float64
	W, H           int
}

// ParseRawMessage 接受 tdl 导出的 messages 单项，也接受其 raw 对象。
func ParseRawMessage(data []byte) (RawMessage, error) {
	var envelope struct {
		messageJSON
		Raw *messageJSON
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return RawMessage{}, err
	}
	raw := envelope.Raw
	if raw == nil {
		raw = &envelope.messageJSON
	}
	doc := raw.Media.Document
	m := RawMessage{
		MsgID:      int64(first(raw.ID, envelope.ID)),
		GroupedID:  int64(first(raw.GroupedID, raw.Group)),
		Date:       first(raw.Date, envelope.Date),
		Caption:    first(raw.Message, raw.Text, envelope.Text),
		FileName:   envelope.File,
		DocumentID: int64(doc.ID),
		DCID:       int64(first(doc.DCID, doc.DC)),
		Size:       doc.Size,
		MIMEType:   first(doc.MIMEType, doc.MIME),
	}
	if m.MsgID <= 0 {
		return RawMessage{}, errors.New("缺少有效消息 ID")
	}
	for _, b := range doc.Attributes {
		var a attribute
		if err := json.Unmarshal(b, &a); err != nil {
			return RawMessage{}, err
		}
		kind := strings.ToLower(first(a.Constructor, a.Type))
		// gotd 默认序列化不带类型名。视频同时有时长和画幅，音频只有时长。
		switch {
		case kind == "documentattributevideo" || (kind == "" && a.Duration != nil && (a.W > 0 || a.H > 0)):
			m.Video = true
			m.Width, m.Height = a.W, a.H
			if a.Duration != nil {
				m.DurationSec = *a.Duration
			}
		// 无字段的构造器无法仅凭 JSON 区分，保守地按动图处理。
		case kind == "documentattributeanimated" || emptyAttribute.Match(b):
			m.Animated = true
		case a.FileName != "" || a.File != "":
			m.FileName = first(a.FileName, a.File)
		}
	}
	return m, nil
}

func first[T comparable](values ...T) T {
	var zero T
	for _, v := range values {
		if v != zero {
			return v
		}
	}
	return zero
}
