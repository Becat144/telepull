package tdl

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const sampleProxy = "socks5://test:private-value@127.0.0.1:2048"

// 同一测试二进制兼作离线 tdl，真实地检查子进程环境、参数和管道。
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--ns" {
		os.Exit(fakeTDL(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeTDL(args []string) int {
	arg := func(name string) string {
		i := slices.Index(args, name)
		if i < 0 || i+1 == len(args) {
			return ""
		}
		return args[i+1]
	}
	cwd, _ := os.Getwd()
	home := os.Getenv("HOME")
	tmp := filepath.Join(filepath.Dir(filepath.Dir(home)), "tmp", "tdl_tmp")
	storage, err := csv.NewReader(strings.NewReader(arg("--storage"))).Read()
	if err != nil || !slices.Equal(storage, []string{"type=bolt", "path=" + filepath.Join(home, "data")}) {
		return 14
	}
	for _, dir := range []string{home, tmp, filepath.Join(home, "data")} {
		if st, e := os.Lstat(dir); e != nil || !st.IsDir() || runtime.GOOS == "linux" && st.Mode().Perm() != 0700 {
			return 15
		}
	}
	if home != cwd || filepath.Base(home) != arg("--ns") || os.Getenv("USERPROFILE") != home || os.Getenv("TMPDIR") != tmp || os.Getenv("TDL_DEBUG") != "" || os.Getenv("LEAK_TEST") != "" || strings.Contains(strings.Join(args, " "), "private-value") || slices.Contains(args, "-p") {
		return 11
	}
	modeBytes, _ := os.ReadFile("mode")
	mode := string(modeBytes)
	if slices.Contains(args, "version") {
		if mode == "wrong" {
			fmt.Println("Version: v0.20.40")
		} else {
			fmt.Println("Version: 0.20.4")
		}
		return 0
	}
	if mode == "block" {
		time.Sleep(time.Minute)
	}
	if mode == "flood" {
		fmt.Fprint(os.Stderr, "FLOOD_")
		time.Sleep(10 * time.Millisecond)
		fmt.Fprintln(os.Stderr, "WAIT_42")
		time.Sleep(time.Minute)
	}
	if mode == "nativeflood" {
		os.WriteFile(filepath.Join(".tdl", "log", "latest.log"), []byte("FLOOD_WAIT_33\n"), 0600)
		time.Sleep(time.Minute)
	}
	if mode == "secret" {
		fmt.Fprintln(os.Stderr, sampleProxy)
		os.WriteFile(filepath.Join(".tdl", "log", "latest.log"), []byte("password=private-value\n"), 0600)
		return 3
	}
	if mode == "unauthorized" {
		fmt.Fprintln(os.Stderr, "not authorized. please login first")
		return 3
	}
	if mode == "proxy" && os.Getenv("TDL_PROXY") != sampleProxy {
		return 12
	}
	switch {
	case slices.Contains(args, "ls"):
		if arg("-o") != "json" {
			return 1
		}
		fmt.Println("[{\"id\":5,\"type\":\"private\",\"visible_name\":\"甲\",\"username\":\"aaa\"},{\"id\":49,\"type\":\"channel\"},{\"id\":4,\"type\":\"group\",\"username\":\"-\"},{\"id\":56,\"type\":\"group\"}]")
	case slices.Contains(args, "export"):
		if !slices.Contains(args, "--all") {
			return 2
		}
		data := "{\"id\":42,\"messages\":[]}"
		if mode == "badid" {
			data = "{\"id\":41,\"messages\":[]}"
		}
		if arg("-T") == "id" && arg("-c") == "42" && arg("-i") == "5,5" && slices.Contains(args, "--raw") {
			data = "{\"id\":42,\"messages\":[{\"id\":5,\"raw\":{\"ID\":5,\"PeerID\":{\"ChannelID\":42}}}]}"
		} else if arg("-T") == "id" {
			if arg("-c") != "channelName" || arg("-i") != "4,10" || !slices.Contains(args, "--raw") || !slices.Contains(args, "--with-content") {
				return 2
			}
			data = "{\"id\":42,\"messages\":[{\"id\":5,\"raw\":{\"ID\":5,\"PeerID\":{\"ChannelID\":42},\"Message\":\"测试\"}},{\"id\":4,\"raw\":{\"ID\":4,\"PeerID\":{\"ChannelID\":42}}}]}"
		} else if arg("-T") != "last" || arg("-i") != "1" || arg("-c") != "" {
			return 3
		}
		if err := os.WriteFile(arg("-o"), []byte(data), 0600); err != nil {
			return 4
		}
	case slices.Contains(args, "dl"):
		if arg("--template") != "{{ .DialogID }}_{{ .MessageID }}" || arg("-t") != "3" || arg("-l") != "2" || arg("-f") == "" || !slices.Contains(args, "--restart") {
			return 5
		}
		dir := arg("-d")
		for _, name := range []string{"42_5", "42_6", "42_7"} {
			if err := os.WriteFile(filepath.Join(dir, name+".tmp"), []byte("123"), 0600); err != nil {
				return 6
			}
		}
		os.Rename(filepath.Join(dir, "42_5.tmp"), filepath.Join(dir, "42_5"))
		os.Rename(filepath.Join(dir, "42_7.tmp"), filepath.Join(dir, "42_7"))
		fmt.Println("test(42):7 -> " + filepath.Join(dir, "42_7") + " error: write error")
		return 7
	case slices.Contains(args, "login"):
		r := bufio.NewReader(os.Stdin)
		ask := func(msg, want string) bool {
			fmt.Print(msg)
			v, err := r.ReadString('\n')
			return err == nil && strings.TrimRight(v, "\r\n") == want
		}
		switch arg("-T") {
		case "qr":
			fmt.Print("Scan QR code with your Telegram app...\n█████████\n█▀ █  ▀ █\n█████████\n\x1b[A\x1b[A\x1b[A")
			fmt.Print("█████████\n█▀█ ▀▀  █\n█████████\n\x1b[A\x1b[A\x1b[A")
		case "code":
			if !ask("Enter your phone number:", "+12345678901") || !ask("\x1b[1mEnter Code:\x1b[0m", "98765") {
				return 9
			}
		case "desktop":
			data, err := os.ReadFile(filepath.Join(arg("-d"), "key_datas"))
			if err != nil || string(data) != "plain" || !ask("Choose a user id:  [Use arrows to move, type to filter]\n> 11111\n  22222\n\x1b7\x1b[1A\x1b[0G", "\x1b[B") || !ask("Do you want to logout existing desktop session?", "n") {
				return 10
			}
			return 0
		default:
			return 4
		}
		if !ask("Enter 2FA Password:", "secret2FA") {
			return 8
		}
		fmt.Println("Login successfully! ID: 42, Username: sample")
	default:
		return 13
	}
	return 0
}

func TestFragmentedSurvey(t *testing.T) {
	var input strings.Builder
	var events []engine.LoginEvent
	s := &loginSession{stdin: &input, prompted: map[string]bool{}, emit: func(e engine.LoginEvent) { events = append(events, e) }}
	for _, part := range []string{"\x1b[999;999f\x1b[", "6n\x1b8\x1b[6", "nChoose a user id:  [Use arrows to move, type to filter]\r\n> 12", "345\r\n  67890\r\n\x1b7\x1b[1A\x1b[0G"} {
		s.consume([]byte(part))
	}
	if input.String() != "\x1b[48;160R\x1b[1;1R" || len(events) != 1 || events[0].Data != "[\"12345\",\"67890\"]" {
		t.Fatalf("终端应答或分段账号解析错误 %q %v", input.String(), events)
	}
}

func newFake(t *testing.T, mode string) (*Adapter, config.Config) {
	t.Helper()
	t.Setenv("LEAK_TEST", "must not inherit")
	t.Setenv("TDL_DEBUG", "true")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{PkgVar: filepath.Join(t.TempDir(), "私有,目录"), TDLBin: exe, AllowedRoots: []string{t.TempDir()}}
	home := filepath.Join(cfg.PkgVar, "tdl_home", "control")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "mode"), []byte(mode), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, sampleProxy)
	if err != nil {
		t.Fatal(err)
	}
	return a, cfg
}

func TestContract(t *testing.T) {
	a, cfg := newFake(t, "proxy")
	ctx := context.Background()
	if v, err := a.Version(ctx); err != nil || v != "v0.20.4" {
		t.Fatal(v, err)
	}
	if info, err := a.ProbeAuth(ctx, "control"); err != nil || info.UserID != 42 || !info.Online {
		t.Fatal(info, err)
	}
	if _, err := a.ProbeAuth(ctx, "../bad"); err == nil {
		t.Fatal("接受非法命名空间")
	}
	d, err := a.ListDialogs(ctx, "control")
	if err != nil || len(d) != 4 || d[0].PeerKey != "user:5" || d[0].TDLChatArg != "aaa" || d[1].PeerKey != "channel:49" || d[2].PeerKey != "chat:4" || d[3].PeerKey != "channel:56" {
		t.Fatal(d, err)
	}
	r := engine.ExportRequest{PeerKey: "channel:42", ChatArg: "channelName", FromID: 4, ToID: 10}
	out, err := a.ExportMessages(ctx, "control", r)
	if err != nil || len(out.Messages) != 2 || out.Messages[0].MsgID != 4 || out.Messages[1].Caption != "测试" {
		t.Fatal(out, err)
	}
	r.PeerKey = "user:42"
	if _, err := a.ExportMessages(ctx, "control", r); err == nil {
		t.Fatal("未校验原始消息类型")
	}
	r.ToID = 2004
	if _, err := a.ExportMessages(ctx, "control", r); err == nil {
		t.Fatal("未限制窗口")
	}
	file := filepath.Join(cfg.PkgVar, "tdl_home", "control", "data", "control")
	if err := os.WriteFile(file, []byte("session"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Logout(ctx, "control"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestFailures(t *testing.T) {
	for _, mode := range []string{"wrong", "secret", "flood", "nativeflood", "block", "unauthorized", "badid"} {
		t.Run(mode, func(t *testing.T) {
			a, cfg := newFake(t, mode)
			timeout := 3 * time.Second
			if mode == "block" {
				timeout = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			var err error
			if mode == "badid" {
				_, err = a.ExportMessages(ctx, "control", engine.ExportRequest{PeerKey: "saved:42", Last: 1})
			} else {
				var info engine.AccountInfo
				info, err = a.ProbeAuth(ctx, "control")
				if mode == "unauthorized" {
					if err != nil || info.Online {
						t.Fatal(info, err)
					}
					return
				}
			}
			if err == nil || strings.Contains(err.Error(), "private-value") {
				t.Fatal(err)
			}
			switch mode {
			case "block":
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			case "flood", "nativeflood":
				var fw *engine.FloodWaitError
				want := 42 * time.Second
				if mode == "nativeflood" {
					want = 33 * time.Second
				}
				if !errors.As(err, &fw) || fw.Wait != want {
					t.Fatal(err)
				}
			case "secret":
				data, _ := os.ReadFile(filepath.Join(cfg.PkgVar, "tdl_home", "control", ".tdl", "log", "latest.log"))
				if strings.Contains(string(data), "private-value") {
					t.Fatal("原生日志泄露")
				}
			}
		})
	}
}

func TestPartialDownload(t *testing.T) {
	a, cfg := newFake(t, "")
	dir := filepath.Join(cfg.PkgVar, "tmp", "batch_1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "chat_0.json")
	if err := os.WriteFile(manifest, []byte("{\"id\":42,\"messages\":[{\"id\":5,\"file\":\"x\",\"type\":\"message\"},{\"id\":6,\"file\":\"x\",\"type\":\"message\"},{\"id\":7,\"file\":\"x\",\"type\":\"message\"}]}"), 0600); err != nil {
		t.Fatal(err)
	}
	req := engine.DownloadBatchRequest{Dir: dir, ManifestFiles: []string{manifest}, Threads: 3, Limit: 2}
	for i := int64(5); i <= 7; i++ {
		req.Items = append(req.Items, engine.DownloadItem{Task: store.Task{ID: i, MsgID: i, PeerKey: "channel:42", FileSize: 3}, Path: filepath.Join(dir, fmt.Sprintf("42_%d", i))})
	}
	if _, err := a.batchArgs(engine.DownloadBatchRequest{Dir: dir, ManifestFiles: req.ManifestFiles, Items: req.Items[:1], Limit: 1, Threads: 1}); err == nil {
		t.Fatal("接受含额外消息的批次清单")
	}
	req.CanContinue = true
	if args, err := a.batchArgs(req); err != nil || !slices.Contains(args, "--continue") || slices.Contains(args, "--restart") {
		t.Fatal("批次恢复参数错误", err)
	}
	req.CanContinue = false
	for i := range req.Items {
		req.Items[i].Task.PeerKey = "saved:42"
	}
	if out, err := a.DownloadBatch(context.Background(), "control", req, nil); err == nil || len(out.CompletedTaskIDs) > 0 {
		t.Fatal("允许数字 ID 解析到错误的对话类型")
	}
	for i := range req.Items {
		req.Items[i].Task.PeerKey = "channel:42"
	}
	out, err := a.DownloadBatch(context.Background(), "control", req, nil)
	if err == nil || !slices.Equal(out.CompletedTaskIDs, []int64{5}) || len(out.TaskErrors) != 2 {
		t.Fatal(out, err)
	}
	out, err = a.DownloadBatch(context.Background(), "control", req, nil)
	if err == nil || len(out.CompletedTaskIDs) != 0 {
		t.Fatal("重用了上次残留", out, err)
	}
}

func TestLoginCancel(t *testing.T) {
	a, cfg := newFake(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	ready := make(chan struct{}, 1)
	s, err := a.StartLoginCode(ctx, "control", func(e engine.LoginEvent) { ready <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Cancel()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if runtime.GOOS == "linux" {
		p := filepath.Join(cfg.PkgVar, "tdl_home", "control", ".tdl", "log", "latest.log")
		if path, err := os.Readlink(p); err != nil || path != "/proc/self/fd/2" {
			t.Fatal("生产原生日志未隔离", path, err)
		}
	}
	if s.Send("code\nextra") == nil {
		t.Fatal("允许一次提交多项")
	}
	s.Cancel()
	if !errors.Is(s.Wait(), context.Canceled) {
		t.Fatal("取消未回收登录子进程")
	}
}

func TestLogin(t *testing.T) {
	for _, mode := range []string{"qr", "code", "desktop"} {
		t.Run(mode, func(t *testing.T) {
			a, cfg := newFake(t, "")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			events := make(chan engine.LoginEvent, 8)
			emit := func(evt engine.LoginEvent) { events <- evt }
			var s engine.LoginSession
			var err error
			var want []string
			switch mode {
			case "code":
				s, err = a.StartLoginCode(ctx, "control", emit)
				want = []string{"phone", "code", "password"}
			case "qr":
				s, err = a.StartLoginQR(ctx, "control", emit)
				want = []string{"qr", "qr", "password"}
			case "desktop":
				src := filepath.Join(cfg.AllowedRoots[0], "tdata")
				if err := os.MkdirAll(src, 0700); err != nil {
					t.Fatal(err)
				}
				original := filepath.Join(src, "key_datas")
				if err := os.WriteFile(original, []byte("plain"), 0600); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if b, e := os.ReadFile(original); e != nil || string(b) != "plain" {
						t.Fatal("用户原件被改动")
					}
				}()
				s, err = a.ImportDesktopUnencrypted(ctx, "control", engine.DesktopImport{Path: src}, emit)
				want = []string{"desktop_account"}
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.Cancel()
			for _, kind := range want {
				select {
				case e := <-events:
					if e.Kind != kind {
						t.Fatalf("期望 %s，实际 %s", kind, e.Kind)
					}
					if kind == "qr" {
						if !strings.Contains(e.Data, "█▀") {
							t.Fatal("二维码不完整")
						}
						continue
					}
					if kind == "desktop_account" {
						var ids []string
						if json.Unmarshal([]byte(e.Data), &ids) != nil || len(ids) != 2 {
							t.Fatal("账户选择无效")
						}
					}
					if err := s.Send(map[string]string{"phone": "+12345678901", "code": "98765", "password": "secret2FA", "desktop_account": "22222"}[kind]); err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err(), s.Wait())
				}
			}
			if err := s.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
