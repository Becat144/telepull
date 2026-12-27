package tdl

import (
	"bytes"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

func TestLoginSessionWriteStdinClosedDoesNotPanic(t *testing.T) {
	var buf bytes.Buffer
	s := &loginSession{stdin: &buf, prompted: map[string]bool{}}
	if err := s.writeStdin("hello"); err != nil || buf.String() != "hello" {
		t.Fatalf("正常写标准输入失败: err=%v buf=%q", err, buf.String())
	}
	s.mu.Lock()
	s.closed = true
	s.stdin = nil
	s.mu.Unlock()
	if err := s.writeStdin("world"); err == nil {
		t.Fatal("关闭后的会话写入应返回错误")
	}
	if err := s.Send("world"); err == nil {
		t.Fatal("关闭后的会话 Send 应返回错误")
	}
	// 关闭后自动应答与 survey 响应不得因悬空句柄 panic。
	s.consume([]byte("\x1b[999;999f\x1b[6nDo you want to logout existing desktop session?"))
	if buf.String() != "hello" {
		t.Fatalf("关闭后不应再写入标准输入: %q", buf.String())
	}
}

func TestConPTYDesktopListFragmentedChunks(t *testing.T) {
	// 从 Windows ConPTY 中运行 Survey v2.3.7 的三账号菜单截取，读键前没有显示光标序列。
	full := "\x1b[?25l\x1b[H? Choose a user id:  [Use arrows to move, type to filter]\x1b[K\r\n> 10001\r\n  20002\r\n  30003"
	events := make(chan engine.LoginEvent, 4)
	s := &loginSession{stdin: &bytes.Buffer{}, conpty: true, prompted: map[string]bool{}, emit: func(e engine.LoginEvent) { events <- e }}
	for i := range []byte(full) {
		s.consume([]byte{full[i]})
		if i == len(full)-3 {
			time.Sleep(350 * time.Millisecond)
			if len(events) != 0 {
				t.Fatal("慢分片不应提前发布截断的账号")
			}
		}
	}
	s.consume([]byte("\x1b[H? Choose a user id: z  [Use arrows to move, type to filter]\x1b[K\r\n"))
	if s.stdin.(*bytes.Buffer).String() != "z\x7f" {
		t.Fatal("未恢复筛选条件")
	}
	s.consume([]byte("\x1b[H? Choose a user id:  [Use arrows to move, type to filter]"))
	select {
	case got := <-events:
		if got.Kind != "desktop_account" || got.Data != "[\"10001\",\"20002\",\"30003\"]" {
			t.Fatalf("账号列表错误: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到账号列表")
	}
	if err := s.Send("30003"); err != nil {
		t.Fatal(err)
	}
}
