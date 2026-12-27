package tdl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

var (
	osc         = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	cupRowStart = regexp.MustCompile("\x1b\\[[0-9]+;1[Hf]")
	cufSpaces   = regexp.MustCompile("\x1b\\[[0-9]+C")
	ansi        = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b[@-_]")
	qrInlineVT  = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[mKhlG]")
	qrBlock     = regexp.MustCompile("((?:[ ▀▄█]+\\r?\\n){3,})(?:(?:\x1b\\[[0-9]*A)+|\x1b\\[[0-9]+;[0-9]+[Hf])")
	accountRow  = regexp.MustCompile("(?m)^[ >❯▶]*([0-9]+)[ \\t]*\\r?$")
)

type loginSession struct {
	cancel       context.CancelFunc
	done         chan struct{}
	err          error
	emit         func(engine.LoginEvent)
	mu           sync.Mutex
	stdin        io.Writer
	enter        string
	conpty       bool
	pending      string
	choices      []string
	transcript   string
	dsr          string
	prompted     map[string]bool
	accountProbe int
	closed       bool
}

func (s *loginSession) enterSeq() string {
	if s.enter != "" {
		return s.enter
	}
	return defaultEnter
}

// writeStdinLocked 在持有 s.mu 时写入登录标准输入，已关闭或句柄置空时返回错误而非 panic。
func (s *loginSession) writeStdinLocked(data string) error {
	if s.closed || s.stdin == nil {
		return errors.New("登录会话已关闭")
	}
	_, err := io.WriteString(s.stdin, data)
	return err
}

// writeStdin 在锁保护下写入登录会话标准输入。
func (s *loginSession) writeStdin(data string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeStdinLocked(data)
}

func (s *loginSession) Wait() error { <-s.done; return s.err }

func (s *loginSession) Cancel() { s.cancel() }

func (s *loginSession) Send(input string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.pending == "" || s.stdin == nil {
		return errors.New("当前没有待回答的登录提示")
	}
	if strings.TrimSpace(input) == "" || len(input) > 1024 || strings.IndexFunc(input, unicode.IsControl) >= 0 {
		return errors.New("登录输入无效")
	}
	if s.pending == "desktop_account" {
		index := slices.Index(s.choices, input)
		if index < 0 {
			return errors.New("请选择列表中的账号")
		}
		input = strings.Repeat("\x1b[B", index)
	}
	s.pending = ""
	return s.writeStdinLocked(input + s.enterSeq())
}

func (s *loginSession) prompt(kind, data string, choices []string) {
	if s.prompted[kind] {
		return
	}
	s.prompted[kind] = true
	s.mu.Lock()
	s.pending = kind
	s.choices = choices
	s.mu.Unlock()
	if s.emit != nil {
		s.emit(engine.LoginEvent{Kind: kind, Data: data})
	}
}

func stripVTTranscript(raw string, conpty bool) string {
	out := osc.ReplaceAllString(raw, "")
	if conpty {
		out = cupRowStart.ReplaceAllString(out, "\n")
		out = cufSpaces.ReplaceAllString(out, " ")
	}
	return ansi.ReplaceAllString(out, "")
}

// Windows Survey 读键前不输出结束符。用不匹配数字账号的过滤字符请求重绘，
// 收到过滤后的提示再退格。只有确认恢复原菜单，才能按第一帧的完整行号选择。
func (s *loginSession) accountFrame(options string) (string, bool) {
	const prompt = "Choose a user id:"
	if s.accountProbe == 0 {
		if !accountRow.MatchString(options) || s.writeStdin("z") != nil {
			return "", false
		}
		s.accountProbe = 1
	}
	first, rest, ok := strings.Cut(options, prompt)
	if !ok || !strings.HasPrefix(strings.TrimSpace(rest), "z") {
		return "", false
	}
	if s.accountProbe == 1 {
		if s.writeStdin("\x7f") != nil {
			return "", false
		}
		s.accountProbe = 2
	}
	if !strings.Contains(rest, prompt) {
		return "", false
	}
	first = strings.TrimRight(first, " \r\n\t")
	first = strings.TrimSuffix(first, "?")
	return first, true
}

// survey 通过终端位置报告确认屏幕大小和光标位置。只向调用者转交结构化事件。
func (s *loginSession) consume(p []byte) {
	s.dsr += string(p)
	for {
		before, rest, found := strings.Cut(s.dsr, "\x1b[6n")
		if !found {
			break
		}
		answer := "\x1b[1;1R"
		if strings.Contains(before, "\x1b[999;999f") {
			answer = "\x1b[48;160R"
		}
		_ = s.writeStdin(answer)
		s.dsr = rest
	}
	if len(s.dsr) > 64 {
		s.dsr = s.dsr[len(s.dsr)-64:]
	}
	s.transcript += string(p)
	if len(s.transcript) > 32768 {
		s.transcript = s.transcript[len(s.transcript)-32768:]
	}
	s.mu.Lock()
	isConPTY := s.conpty
	s.mu.Unlock()

	// ToSmallString 输出完整字符画后用 ANSI 光标上移（或 ConPTY 光标定位）刷新，保留白边。
	for {
		qrSource := s.transcript
		if isConPTY {
			qrSource = osc.ReplaceAllString(qrSource, "")
			qrSource = qrInlineVT.ReplaceAllString(qrSource, "")
		}
		i := qrBlock.FindStringSubmatchIndex(qrSource)
		if i == nil && isConPTY {
			// 兼容 ConPTY 以 \x1b[row;1H 代替换行渲染每行二维码的场景：保留末尾光标跳转锚点。
			normRows := cupRowStart.ReplaceAllStringFunc(qrSource, func(m string) string {
				return "\n" + m
			})
			normRows = regexp.MustCompile("([ ▀▄█]+)\n\x1b\\[[0-9]+;1[Hf]").ReplaceAllString(normRows, "$1\n")
			if i = qrBlock.FindStringSubmatchIndex(normRows); i != nil {
				qrSource = normRows
			}
		}
		if i == nil {
			break
		}
		qr := qrSource[i[2]:i[3]]
		if strings.ContainsAny(qr, "▀▄█") && s.emit != nil {
			s.emit(engine.LoginEvent{Kind: "qr", Data: strings.ReplaceAll(qr, "\r", "")})
		}
		s.transcript = qrSource[i[1]:]
	}
	// 保留 \x1b7 供非 ConPTY survey 完整度检测后再剥离剩余控制序列。
	rawForCheck := osc.ReplaceAllString(s.transcript, "")
	if isConPTY {
		rawForCheck = cupRowStart.ReplaceAllString(rawForCheck, "\n")
		rawForCheck = cufSpaces.ReplaceAllString(rawForCheck, " ")
	}
	cleanKeepSave := regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]").ReplaceAllString(rawForCheck, "")
	clean := stripVTTranscript(s.transcript, isConPTY)
	for _, item := range []struct{ match, kind string }{{"Enter your phone number:", "phone"}, {"Enter Code:", "code"}, {"Enter 2FA Password:", "password"}} {
		if strings.Contains(clean, item.match) {
			s.prompt(item.kind, "", nil)
		}
	}
	if _, options, ok := strings.Cut(cleanKeepSave, "Choose a user id:"); ok && !s.prompted["desktop_account"] {
		if !isConPTY {
			// survey.RenderWithCursorOffset 在全部选项写完后发出保存光标序列。
			// 等待该标记，避免管道恰好在账号数字中间分段而选错用户。
			if strings.Contains(options, "[Use arrows") && !strings.Contains(options, "\x1b7") {
				return
			}
		}
		cleanOptions := strings.ReplaceAll(options, "\x1b7", "")
		cleanOptions = strings.ReplaceAll(cleanOptions, "\x1b8", "")
		if isConPTY {
			var ready bool
			cleanOptions, ready = s.accountFrame(cleanOptions)
			if !ready {
				return
			}
		}
		var ids []string
		for _, m := range accountRow.FindAllStringSubmatch(cleanOptions, -1) {
			ids = append(ids, m[1])
		}
		if len(ids) > 0 {
			data, _ := json.Marshal(ids)
			s.prompt("desktop_account", string(data), ids)
		}
	}
	if strings.Contains(clean, "Do you want to logout existing desktop session?") && !s.prompted["declined"] {
		s.prompted["declined"] = true
		s.mu.Lock()
		_ = s.writeStdinLocked("n" + s.enterSeq())
		s.mu.Unlock()
	}
}

func (a *Adapter) login(ctx context.Context, ns string, emit func(engine.LoginEvent), cleanup func(), args ...string) (engine.LoginSession, error) {
	if _, err := a.home(ns); err != nil {
		cleanup()
		return nil, err
	}
	rawProxy, release, err := a.acquireProxy(ctx)
	if err != nil {
		cleanup()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	s := &loginSession{done: make(chan struct{}), cancel: cancel, emit: emit, prompted: map[string]bool{}}
	go func() {
		defer close(s.done)
		defer cancel()
		defer cleanup()
		defer release()
		_, s.err = a.run(ctx, ns, rawProxy, &invocation{login: s}, args...)
		s.mu.Lock()
		s.closed = true
		s.stdin = nil
		s.pending = ""
		s.mu.Unlock()
		s.dsr = ""
		s.transcript = ""
	}()
	return s, nil
}

func (a *Adapter) StartLoginQR(ctx context.Context, ns string, emit func(engine.LoginEvent)) (engine.LoginSession, error) {
	return a.login(ctx, ns, emit, func() {}, "login", "-T", "qr")
}

func (a *Adapter) StartLoginCode(ctx context.Context, ns string, emit func(engine.LoginEvent)) (engine.LoginSession, error) {
	return a.login(ctx, ns, emit, func() {}, "login", "-T", "code")
}
