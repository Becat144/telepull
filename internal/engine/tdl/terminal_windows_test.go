//go:build windows

package tdl

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"golang.org/x/sys/windows"
)

type syncWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
	s   *loginSession
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.buf.Write(p)
	w.mu.Unlock()
	if w.s != nil {
		w.s.consume(p)
	}
	return len(p), nil
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func copyHelperExe(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// 复制为非 .test.exe 扩展名的真实可执行文件，触发 runInteractive 自动走 Win32 ConPTY 分支。
	dst := filepath.Join(t.TempDir(), "tdl-conpty-helper.exe")
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestWindowsConPTYInteractiveAndCancel(t *testing.T) {
	switch os.Getenv("TG_TEST_CONPTY_MODE") {
	case "interactive":
		var inMode, outMode uint32
		if err := windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &inMode); err != nil {
			fmt.Fprintf(os.Stderr, "stdin not attached to console: %v\n", err)
			os.Exit(21)
		}
		if err := windows.GetConsoleMode(windows.Handle(os.Stdout.Fd()), &outMode); err != nil {
			fmt.Fprintf(os.Stderr, "stdout not attached to console: %v\n", err)
			os.Exit(22)
		}
		r := bufio.NewReader(os.Stdin)
		fmt.Print("Enter your phone number:")
		phone, err := r.ReadString('\n')
		if err != nil || strings.TrimRight(phone, "\r\n") != "+8613800138000" {
			os.Exit(23)
		}
		fmt.Print("Enter Code:")
		code, err := r.ReadString('\n')
		if err != nil || strings.TrimRight(code, "\r\n") != "65432" {
			os.Exit(24)
		}
		fmt.Println("CONPTY_LOGIN_OK")
		return
	case "cancel":
		fmt.Print("Enter your phone number:")
		time.Sleep(time.Minute)
		return
	}

	helperExe := copyHelperExe(t)
	if isGoTestBinary(helperExe) {
		t.Fatalf("辅助可执行文件不应匹配 .test.exe: %s", helperExe)
	}

	// 1. 测试真实 ConPTY 启动、标准输入输出交互与正常退出回收
	t.Run("interactive_roundtrip", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		events := make(chan engine.LoginEvent, 8)
		sess := &loginSession{
			done:     make(chan struct{}),
			cancel:   cancel,
			prompted: map[string]bool{},
			emit:     func(ev engine.LoginEvent) { events <- ev },
		}
		out := &syncWriter{s: sess}
		cmd := exec.CommandContext(ctx, helperExe, "-test.run=^TestWindowsConPTYInteractiveAndCancel$")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "TG_TEST_CONPTY_MODE=interactive")

		doneErr := make(chan error, 1)
		go func() {
			doneErr <- runInteractive(ctx, cmd, sess, out)
		}()

		for _, item := range []struct {
			kind  string
			reply string
		}{
			{"phone", "+8613800138000"},
			{"code", "65432"},
		} {
			select {
			case ev := <-events:
				if ev.Kind != item.kind {
					t.Fatalf("期望事件 %s，实际 %s", item.kind, ev.Kind)
				}
				if err := sess.Send(item.reply); err != nil {
					t.Fatalf("ConPTY 发送 %s 失败: %v", item.kind, err)
				}
			case err := <-doneErr:
				t.Fatalf("ConPTY 提前退出 (%s): err=%v output=%q", item.kind, err, out.String())
			case <-ctx.Done():
				t.Fatalf("等待 ConPTY 事件 %s 超时: output=%q", item.kind, out.String())
			}
		}

		select {
		case err := <-doneErr:
			if err != nil {
				t.Fatalf("ConPTY 正常退出应返回 nil，实际: %v (output=%q)", err, out.String())
			}
		case <-ctx.Done():
			t.Fatalf("等待 ConPTY 进程退出超时: output=%q", out.String())
		}
		if !strings.Contains(out.String(), "CONPTY_LOGIN_OK") {
			t.Fatalf("未捕获完整尾部输出: %q", out.String())
		}
	})

	// 2. 测试 context 取消时立即回收 ConPTY 与子进程句柄不阻塞不泄漏
	t.Run("context_cancel_cleanup", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		ready := make(chan struct{}, 1)
		sess := &loginSession{
			done:     make(chan struct{}),
			cancel:   cancel,
			prompted: map[string]bool{},
			emit: func(ev engine.LoginEvent) {
				if ev.Kind == "phone" {
					select {
					case ready <- struct{}{}:
					default:
					}
				}
			},
		}
		out := &syncWriter{s: sess}
		cmd := exec.CommandContext(ctx, helperExe, "-test.run=^TestWindowsConPTYInteractiveAndCancel$")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "TG_TEST_CONPTY_MODE=cancel")

		doneErr := make(chan error, 1)
		go func() {
			doneErr <- runInteractive(ctx, cmd, sess, out)
		}()

		select {
		case <-ready:
		case <-time.After(8 * time.Second):
			cancel()
			t.Fatalf("等待 ConPTY 启动超时: output=%q", out.String())
		}

		startCancel := time.Now()
		cancel()
		select {
		case err := <-doneErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("取消后应返回 context.Canceled，实际: %v", err)
			}
			if time.Since(startCancel) > 4*time.Second {
				t.Fatalf("ConPTY 取消回收耗时过长: %s", time.Since(startCancel))
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ConPTY 取消后阻塞未退出（存在管道或句柄泄漏）")
		}
	})
}

func TestConPTYVTSequencesParsing(t *testing.T) {
	var input strings.Builder
	ch := make(chan engine.LoginEvent, 4)
	var events []engine.LoginEvent
	s := &loginSession{
		stdin:    &input,
		enter:    "\r",
		conpty:   true,
		prompted: map[string]bool{},
		emit:     func(e engine.LoginEvent) { ch <- e },
	}
	// 模拟 ConPTY 注入 OSC 窗口标题、隐藏光标、行列绝对光标定位的 QR + 桌面多账号列表输出
	s.consume([]byte("\x1b]0;C:\\TelePull\\bin\\tdl.exe\x07\x1b[?25l\x1b[1;1H█████████\x1b[K\r\n█▀ █  ▀ █\x1b[K\r\n█████████\x1b[K\r\n\x1b[1;1H"))
	s.consume([]byte("\x1b[5;1HChoose a user id:\x1b[2C[Use arrows to move]\x1b[6;1H> 10001\x1b[7;1H  20002\x1b[5;20H\x1b[?25h"))

	s.consume([]byte("\x1b[H? Choose a user id: z  [Use arrows to move]\x1b[H? Choose a user id:  [Use arrows to move]"))
	for len(events) < 2 {
		select {
		case e := <-ch:
			events = append(events, e)
		case <-time.After(2 * time.Second):
			t.Fatal("等待终端事件超时")
		}
	}
	if len(events) != 2 || events[0].Kind != "qr" || events[1].Kind != "desktop_account" || events[1].Data != `["10001","20002"]` {
		t.Fatalf("ConPTY VT 序列解析不符: %+v", events)
	}
}
