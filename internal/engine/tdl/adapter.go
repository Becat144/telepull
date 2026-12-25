// Package tdl 适配固定版本的 tdl 命令行。调用方通过 engine.Sessions 串行化同一命名空间。
package tdl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

const Version = "v0.20.4"

var (
	_            engine.TelegramEngine = (*Adapter)(nil)
	versionLine                        = regexp.MustCompile("(?m)^Version: v?0\\.20\\.4\\r?$")
	floodPattern                       = regexp.MustCompile("(?i)FLOOD[_ ](?:PREMIUM[_ ])?WAIT(?:[_ :(]+|[^0-9\\r\\n]{1,20})([0-9]{1,9})")
	errOffline                         = engine.ErrOffline
)

type Adapter struct {
	cfg             config.Config
	proxyMu         sync.RWMutex
	proxy           string
	proxyProviderMu sync.RWMutex
	proxyProvider   proxy.Provider
	versionMu       sync.Mutex
	checked         bool
}

func New(cfg config.Config, proxyURL string) (*Adapter, error) {
	if !filepath.IsAbs(cfg.PkgVar) || filepath.Dir(cfg.PkgVar) == cfg.PkgVar {
		return nil, errors.New("应用目录无效")
	}
	if proxyURL != "" {
		if _, err := parseProxy(proxyURL); err != nil {
			return nil, err
		}
	}
	bin, err := exec.LookPath(cfg.TDLBin)
	if err != nil || !filepath.IsAbs(bin) {
		return nil, errors.New("未找到可信的 tdl 可执行文件")
	}
	bin, err = filepath.EvalSymlinks(bin)
	if err != nil {
		return nil, err
	}
	stat, err := os.Stat(bin)
	if err != nil || !stat.Mode().IsRegular() || runtime.GOOS != "windows" && stat.Mode().Perm()&0002 != 0 || runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(bin), ".exe") {
		return nil, errors.New("tdl 文件类型或权限不安全")
	}
	cfg.TDLBin = bin
	cfg.PkgVar = filepath.Clean(cfg.PkgVar)
	cleanStreamCaches(cfg.PkgVar)
	return &Adapter{cfg: cfg, proxy: proxyURL}, nil
}

func (*Adapter) Mode() string { return "tdl" }

func (a *Adapter) Version(ctx context.Context) (string, error) {
	a.versionMu.Lock()
	defer a.versionMu.Unlock()
	if !a.checked {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		b, err := a.execute(ctx, "control", "", nil, []string{"version"})
		if err != nil {
			return "", err
		}
		if !versionLine.Match(b) {
			return "", errors.New("仅支持 tdl " + Version)
		}
		a.checked = true
	}
	return Version, nil
}

func privateDir(path string) error {
	if err := config.EnsurePrivateDir(path); err != nil {
		return errors.New("tdl 私有目录无效")
	}
	return nil
}

func (a *Adapter) home(ns string) (string, error) {
	if ns != "control" && ns != "download" {
		return "", errors.New("未知命名空间")
	}
	root := filepath.Join(a.cfg.PkgVar, "tdl_home")
	dir := filepath.Join(root, ns)
	for _, p := range []string{root, dir, filepath.Join(dir, "data"), filepath.Join(dir, ".tdl"), filepath.Join(dir, ".tdl", "log"), filepath.Join(dir, ".tdl", "extensions"), filepath.Join(a.cfg.PkgVar, "tmp"), filepath.Join(a.cfg.PkgVar, "tmp", "tdl_tmp")} {
		if err := privateDir(p); err != nil {
			return "", err
		}
	}
	db := filepath.Join(dir, "data", ns)
	if st, err := os.Lstat(db); err == nil {
		if !st.Mode().IsRegular() {
			return "", errors.New("会话文件不安全")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return dir, nil
}

// Logout 仅清除该命名空间的本机授权。v0.20.4 没有远程注销命令。
func (a *Adapter) Logout(ctx context.Context, ns string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := a.home(ns)
	if err != nil {
		return err
	}
	if err = os.Remove(filepath.Join(dir, "data", ns)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return clearLogs(filepath.Join(dir, ".tdl", "log"))
}

// 仅保留进程运行期间的原生日志，移除上次异常退出及轮转残留，避免记录凭据。
func clearLogs(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return errors.New("tdl 日志目录包含异常子目录")
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

type output struct {
	cancel  context.CancelCauseFunc
	tail    []byte
	data    bytes.Buffer
	capture bool
	login   *loginSession
	offline bool
	failed  map[string]bool
}

var failedItem = regexp.MustCompile("\\(([0-9]+)\\):([0-9]+) -> [^\\r\\n]*? error:")

func (w *output) Write(p []byte) (int, error) {
	if w.capture {
		if w.data.Len()+len(p) > 32<<20 {
			w.cancel(errors.New("tdl 输出超限"))
			return len(p), nil
		}
		w.data.Write(p)
	}
	// 记录固定格式事件。原始终端内容可能含密码，禁止拼接进错误或日志。
	w.tail = append(w.tail, p...)
	if m := floodPattern.FindSubmatch(w.tail); m != nil {
		seconds, _ := strconv.Atoi(string(m[1]))
		w.cancel(&engine.FloodWaitError{Wait: time.Duration(max(1, seconds)) * time.Second})
	}
	if bytes.Contains(w.tail, []byte("not authorized. please login first")) || bytes.Contains(w.tail, []byte("AUTH_KEY_UNREGISTERED")) || bytes.Contains(w.tail, []byte("SESSION_REVOKED")) {
		w.offline = true
	}
	if w.failed != nil && bytes.Contains(w.tail, []byte(" error:")) {
		for _, m := range failedItem.FindAllSubmatch(w.tail, -1) {
			w.failed[string(m[1])+"_"+string(m[2])] = true
		}
	}
	if w.login != nil {
		w.login.consume(p)
	}
	if len(w.tail) > 4096 {
		w.tail = append(w.tail[:0], w.tail[len(w.tail)-4096:]...)
	}
	// 结构化事件解析后只保留脱敏的短尾段，用于识别跨次写入的事件。
	w.tail = []byte(redact.RedactString(string(w.tail)))
	return len(p), nil
}

type invocation struct {
	runCmd func(*exec.Cmd) error
	login  *loginSession
	failed map[string]bool
}

func (a *Adapter) run(ctx context.Context, ns, proxy string, opt *invocation, args ...string) ([]byte, error) {
	if _, err := a.Version(ctx); err != nil {
		return nil, err
	}
	return a.execute(ctx, ns, proxy, opt, args)
}

func (a *Adapter) execute(ctx context.Context, ns, proxy string, opt *invocation, args []string) (data []byte, err error) {
	dir, err := a.home(ns)
	if err != nil {
		return nil, err
	}
	logs := filepath.Join(dir, ".tdl", "log")
	if err = clearLogs(logs); err != nil {
		return nil, err
	}
	logPath := filepath.Join(logs, "latest.log")
	if runtime.GOOS == "linux" {
		// v0.20.4 固定使用 lumberjack 打开 latest.log。将原生日志并入子进程的
		// stderr 管道，避免凭据短暂写盘。目录只读，阻止轮转时回退到普通文件。
		if err = os.Symlink("/proc/self/fd/2", logPath); err != nil {
			return nil, err
		}
		if err = os.Chmod(logs, 0500); err != nil && !(config.SynoACLTolerant() && errors.Is(err, syscall.EPERM)) {
			return nil, err
		}
	}
	defer func() {
		if runtime.GOOS == "linux" {
			if e := os.Chmod(logs, 0700); e != nil && !(config.SynoACLTolerant() && errors.Is(e, syscall.EPERM)) && err == nil {
				err = e
			}
		}
		if e := clearLogs(logs); e != nil && err == nil {
			err = e
		}
	}()
	tmp := filepath.Join(a.cfg.PkgVar, "tmp", "tdl_tmp")
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	storage := "type=bolt," + csvPath("path="+filepath.Join(dir, "data"))
	cmd := exec.CommandContext(ctx, a.cfg.TDLBin, append([]string{"--ns", ns, "--storage", storage}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "USERPROFILE=" + dir, "TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp, "TERM=xterm", "NO_COLOR=1", "LANG=C.UTF-8"}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	if proxy != "" {
		cmd.Env = append(cmd.Env, "TDL_PROXY="+proxy, "ALL_PROXY="+proxy, "HTTP_PROXY="+proxy, "HTTPS_PROXY="+proxy)
	}
	childproc.Configure(cmd)
	out := &output{cancel: cancel, capture: args[0] == "version" || args[0] == "chat" && args[1] == "ls"}
	if opt != nil {
		out.login = opt.login
		out.failed = opt.failed
	}
	stderr := out
	if out.capture {
		stderr = &output{cancel: cancel}
	}
	cmd.Stdout = out
	cmd.Stderr = stderr
	// 部分 RPC 失败仅写入上游文件。异步跟读，结束时再读末尾后清理。
	end := make(chan error, 1)
	go func() {
		if out.login != nil {
			end <- runInteractive(cmd, out.login, out)
			return
		}
		if opt != nil && opt.runCmd != nil {
			end <- opt.runCmd(cmd)
			return
		}
		end <- cmd.Run()
	}()
	native := &output{cancel: cancel}
	var offset int64
	readLog := func() {
		if runtime.GOOS == "linux" {
			return
		}
		f, e := os.Open(logPath)
		if e != nil {
			return
		}
		defer f.Close()
		if info, e := f.Stat(); e == nil && info.Size() < offset {
			offset = 0
		}
		if _, e := f.Seek(offset, io.SeekStart); e == nil {
			n, _ := io.Copy(native, io.LimitReader(f, 1<<20))
			offset += n
		}
	}
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			readLog()
		case e := <-end:
			readLog()
			if cause := context.Cause(ctx); cause != nil {
				return nil, cause
			}
			if e != nil {
				if out.offline || stderr.offline || native.offline {
					return nil, errOffline
				}
				var exit *exec.ExitError
				if errors.As(e, &exit) {
					return nil, fmt.Errorf("tdl 执行失败，退出码 %d", exit.ExitCode())
				}
				return nil, errors.New("tdl 启动或通信失败")
			}
			return out.data.Bytes(), nil
		}
	}
}
