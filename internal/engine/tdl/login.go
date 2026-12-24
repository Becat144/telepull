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
	ansi       = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	qrBlock    = regexp.MustCompile("((?:[ ▀▄█]+\\r?\\n){3,})(?:\x1b\\[1?A)+")
	accountRow = regexp.MustCompile("(?m)^[ >❯▶]*([0-9]+)[ \\t]*\\r?$")
)

type loginSession struct {
	cancel     context.CancelFunc
	done       chan struct{}
	err        error
	emit       func(engine.LoginEvent)
	mu         sync.Mutex
	stdin      io.Writer
	pending    string
	choices    []string
	transcript string
	dsr        string
	prompted   map[string]bool
}

func (s *loginSession) Wait() error { <-s.done; return s.err }

func (s *loginSession) Cancel() { s.cancel() }

func (s *loginSession) Send(input string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == "" || s.stdin == nil {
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
	_, err := io.WriteString(s.stdin, input+enter)
	return err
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
		s.mu.Lock()
		_, _ = io.WriteString(s.stdin, answer)
		s.mu.Unlock()
		s.dsr = rest
	}
	if len(s.dsr) > 64 {
		s.dsr = s.dsr[len(s.dsr)-64:]
	}
	s.transcript += string(p)
	if len(s.transcript) > 32768 {
		s.transcript = s.transcript[len(s.transcript)-32768:]
	}
	// ToSmallString 输出完整字符画后用 ANSI 光标上移刷新，保留白边。
	for {
		i := qrBlock.FindStringSubmatchIndex(s.transcript)
		if i == nil {
			break
		}
		qr := s.transcript[i[2]:i[3]]
		if strings.ContainsAny(qr, "▀▄█") && s.emit != nil {
			s.emit(engine.LoginEvent{Kind: "qr", Data: strings.ReplaceAll(qr, "\r", "")})
		}
		s.transcript = s.transcript[i[1]:]
	}
	clean := ansi.ReplaceAllString(s.transcript, "")
	for _, item := range []struct{ match, kind string }{{"Enter your phone number:", "phone"}, {"Enter Code:", "code"}, {"Enter 2FA Password:", "password"}} {
		if strings.Contains(clean, item.match) {
			s.prompt(item.kind, "", nil)
		}
	}
	if _, options, ok := strings.Cut(clean, "Choose a user id:"); ok && !s.prompted["desktop_account"] {
		// survey.RenderWithCursorOffset 在全部选项写完后发出保存光标序列。
		// 等待该标记，避免管道恰好在账号数字中间分段而选错用户。
		if strings.Contains(options, "[Use arrows") && !strings.Contains(options, "\x1b7") {
			return
		}
		var ids []string
		for _, m := range accountRow.FindAllStringSubmatch(options, -1) {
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
		_, _ = io.WriteString(s.stdin, "n"+enter)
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
