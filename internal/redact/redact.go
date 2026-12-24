// Package redact 为日志、审计记录和诊断数据提供统一脱敏。
package redact

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"regexp"
	"strings"
)

const mask = "[REDACTED]"
const fields = `(?:password(?:[_.-]?hash)?|passwd|passphrase|passcode|pwd|2fa|two[_.-]?factor|otp|uuid|(?:login|phone|verification|auth|sms)[_.-]?code|phone(?:[_.-]?number)?|mobile|jwt|cookies?|authorization|token|session(?:[_.-]?(?:id|string))?|secret|(?:auth|api|private|secret|session|encryption|reality|public)[_.-]?key|api[_.-]?hash|short[_.-]?id|subscription[_.-]?url|sub[_.-]?url|proxy[_.-]?(?:url|uri|link|password|passwd|pwd|auth|token|user|username)|node[_.-]?uri|share[_.-]?link|验证码|手机号|密码|密钥|口令)`

var (
	privateKey  = regexp.MustCompile(`(?i)(?:` + fields + `|(?:^|[_.-])(?:key|code))$`)
	proxyShare  = regexp.MustCompile(`(?i)\b((?:vless|vmess|trojan|ss|hysteria2|hy2|anytls)://)[^\s"'<>)\]}]+`)
	credentials = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s@]+@`)
	botURLToken = regexp.MustCompile(`(?i)(/bot)[0-9]{5,16}:[A-Za-z0-9_-]{16,}`)
	jwtToken    = regexp.MustCompile(`\beyJ[\w-]+\.[\w-]+\.[\w-]*`)
	phone       = regexp.MustCompile(`(?:\+\d|\b1[3-9])(?:[ ().-]*\d){8,14}\b`)
	header      = regexp.MustCompile(`(?im)\b((?:set-)?cookie|authorization|proxy-authorization)\s*[:=][^\r\n]*`)
	named       = regexp.MustCompile(`(?i)((?:` + fields + `|\b(?:code|key))["']?[ \t]*(?:[:=：]|为[:：]?|\bis\b|[ \t])[ \t]*)(?:"(?:\\.|[^"\\])*"|'[^']*'|[^\r\n]+)`)
)

func RedactString(s string) string {
	if strings.HasPrefix(strings.TrimSpace(s), "{") {
		var obj map[string]any
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		if json.Valid([]byte(s)) && d.Decode(&obj) == nil {
			b, err := json.Marshal(RedactMap(obj))
			if err != nil {
				return mask
			}
			return string(b)
		}
	}
	s = proxyShare.ReplaceAllString(s, "${1}"+mask)
	s = credentials.ReplaceAllString(s, "${1}"+mask+"@")
	s = botURLToken.ReplaceAllString(s, "${1}"+mask)
	s = header.ReplaceAllString(s, "${1}: "+mask)
	s = named.ReplaceAllString(s, "${1}"+mask)
	s = jwtToken.ReplaceAllString(s, mask)
	return phone.ReplaceAllString(s, mask)
}

func sensitive(k string) bool {
	return !strings.EqualFold(k, "peer_key") && !strings.EqualFold(k, "error_code") && privateKey.MatchString(k)
}

func RedactMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	privateValue := false
	for k, v := range in {
		if name, ok := v.(string); ok && strings.EqualFold(k, "key") && sensitive(name) {
			privateValue = true
		}
	}
	for k, v := range in {
		if sensitive(k) || privateValue && strings.EqualFold(k, "value") {
			out[RedactString(k)] = mask
		} else {
			out[RedactString(k)] = clean(v)
		}
	}
	return out
}

func clean(v any) any {
	switch x := v.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return v
	case string:
		return RedactString(x)
	case error:
		return RedactString(x.Error())
	case []byte:
		return RedactString(string(x))
	case map[string]any:
		return RedactMap(x)
	case []any:
		values := make([]any, len(x))
		for i, v := range x {
			values[i] = clean(v)
		}
		return values
	default:
		// 先展开自定义结构体和有类型的集合，避免底层 Handler 再次输出原始字段。
		b, err := json.Marshal(v)
		if err != nil {
			return mask
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var decoded any
		if d.Decode(&decoded) != nil {
			return mask
		}
		return clean(decoded)
	}
}

type handler struct {
	slog.Handler
	privateGroup bool
	privateValue bool
}

func NewHandler(next slog.Handler) slog.Handler { return handler{Handler: next} }

func sanitizeAttrs(attrs []slog.Attr, privateValue bool) bool {
	for _, a := range attrs {
		if strings.EqualFold(a.Key, "key") && sensitive(a.Value.Resolve().String()) {
			privateValue = true
		}
	}
	for i, a := range attrs {
		attrs[i] = sanitize(a, privateValue)
	}
	return privateValue
}

func sanitize(a slog.Attr, privateValue bool) slog.Attr {
	if sensitive(a.Key) || privateValue && strings.EqualFold(a.Key, "value") {
		return slog.String(RedactString(a.Key), mask)
	}
	a.Key = RedactString(a.Key)
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		attrs := append([]slog.Attr(nil), v.Group()...)
		sanitizeAttrs(attrs, false)
		a.Value = slog.GroupValue(attrs...)
	case slog.KindString:
		a.Value = slog.StringValue(RedactString(v.String()))
	case slog.KindAny:
		a.Value = slog.AnyValue(clean(v.Any()))
	default:
		a.Value = v
	}
	return a
}

func (h handler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, RedactString(r.Message), r.PC)
	if !h.privateGroup {
		attrs := make([]slog.Attr, 0, r.NumAttrs())
		r.Attrs(func(a slog.Attr) bool { attrs = append(attrs, a); return true })
		sanitizeAttrs(attrs, h.privateValue)
		out.AddAttrs(attrs...)
	}
	return h.Handler.Handle(ctx, out)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if h.privateGroup {
		return h
	}
	h.privateValue = sanitizeAttrs(attrs, h.privateValue)
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h handler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(RedactString(name))
	h.privateGroup = h.privateGroup || sensitive(name)
	return h
}
