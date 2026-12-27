// 命令 tg-fnos-dl 提供服务启动、管理员恢复和实机验收入口。
package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/auth"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/server"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

var (
	version   = "2.5.6"
	commit    string
	buildTime string
)

const usage = "用法 tg-fnos-dl [serve | healthcheck | reorg [--dry-run] | reset-password [--stdin | --password 密码] | verify-tdl [--help] | version]"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, redact.RedactString(err.Error()))
		os.Exit(1)
	}
}

func printVersion(out io.Writer) error {
	revision, built := commit, buildTime
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && revision == "" {
				revision = setting.Value
			}
			if setting.Key == "vcs.modified" && setting.Value == "true" && commit == "" {
				revision += "-dirty"
			}
		}
	}
	if revision == "" {
		revision = "unknown"
	}
	if built == "" {
		built = "unknown"
	}
	_, err := fmt.Fprintf(out, "tg-fnos-dl %s\ncommit %s\nbuild %s\n%s %s/%s\ntdl %s\n", version, revision, built, runtime.Version(), runtime.GOOS, runtime.GOARCH, tdl.Version)
	return err
}

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) (err error) {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "help", "-h", "--help":
		_, err = fmt.Fprintln(out, usage)
		return err
	case "version", "--version":
		return printVersion(out)
	case "healthcheck":
		if len(args) != 0 {
			return errors.New(usage)
		}
		return runHealthcheck(ctx, out)
	case "verify-tdl":
		return verifyTDL(ctx, args, out)
	case "reset-password", "reorg":
	case "serve":
		if len(args) != 0 {
			return errors.New(usage)
		}
	default:
		return errors.New(usage)
	}

	c, err := config.Load()
	if err != nil {
		return err
	}
	if cmd == "serve" || cmd == "reorg" {
		lock, e := lockOwner(c.PkgVar)
		if e != nil {
			return e
		}
		defer lock.Close()
	}
	if cmd == "serve" {
		log, e := openLog(filepath.Join(c.PkgVar, "logs", "app.log"), 20<<20)
		if e != nil {
			return e
		}
		old := slog.Default()
		slog.SetDefault(newLogger(log))
		defer func() {
			if err != nil {
				slog.Error("服务退出", "error", err)
			}
			slog.SetDefault(old)
			err = errors.Join(err, log.Close())
		}()
	}
	db, err := store.Open(filepath.Join(c.PkgVar, "db", "app.db"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Checkpoint(), db.Close()) }()
	manager, err := auth.New(db, c.SecretKey)
	if err != nil {
		return err
	}
	if cmd == "reorg" {
		return runReorg(ctx, args, db, out)
	}
	if cmd == "reset-password" {
		pw, e := readPassword(args, in)
		if e != nil {
			return e
		}
		if e = manager.ResetPassword(ctx, pw); e != nil {
			return e
		}
		// 重置成功后清理尚未消费的首次初始化令牌文件，避免旧令牌继续被使用。
		_ = os.Remove(filepath.Join(c.PkgVar, "setup.token"))
		_, err = fmt.Fprintln(out, "管理员密码已重置，旧会话已失效。")
		return err
	}

	_, err = db.Setting("admin_password_hash")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	init, err := c.ConsumeInit(err == nil)
	if err != nil {
		return err
	}
	if init != nil {
		if err = manager.Initialize(ctx, init.AdminPassword); err != nil {
			return err
		}
		if init.ProxyURL != "" {
			if err = server.SaveProxy(ctx, db, c.SecretKey, init.ProxyURL); err != nil {
				return err
			}
		}
		_ = os.Remove(filepath.Join(c.PkgVar, "setup.token"))
	}
	proxyState, err := proxy.LoadState(db, c.SecretKey)
	if err != nil {
		return err
	}
	singBoxBin, singBoxErr := config.DiscoverSingBox(c.SingBoxBin)
	if singBoxErr != nil {
		singBoxBin = ""
	}
	proxyMgr := proxy.NewManager(proxyState.Profile, proxyState.Catalog, proxy.ManagerConfig{
		Core: &proxy.SingBoxCore{
			BinPath: singBoxBin,
			WorkDir: filepath.Join(c.PkgVar, "tmp"),
		},
		BlockedPorts: []uint16{uint16(c.ServicePort)},
	})
	defer proxyMgr.Close()
	if proxyState.Profile.Mode == proxy.ModeBuiltin {
		// 使用服务级 ctx 启动代理核心，避免超时 ctx 误杀常驻子进程；等待上限 10s，失败不阻断 Web 管理台启动。
		startDone := make(chan error, 1)
		go func() { startDone <- proxyMgr.Start(ctx) }()
		select {
		case pErr := <-startDone:
			if pErr != nil {
				slog.Warn("内置代理核心启动失败，管理台保持可用且已拒绝静默直连", "error", pErr, "code", proxy.ErrorCode(pErr))
			}
		case <-time.After(10 * time.Second):
			slog.Warn("内置代理核心启动超时，将继续在后台等待并拒绝静默直连")
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		_ = proxyMgr.Start(ctx)
	}
	api, err := makeEngine(c)
	if err != nil {
		return err
	}
	if setter, ok := api.(interface{ SetProxyProvider(proxy.Provider) }); ok {
		setter.SetProxyProvider(proxyMgr)
	}
	server.Version = version
	s, err := server.NewWithProxy(ctx, c, db, api, proxyMgr, proxyState.Profile, proxyState.Catalog)
	if err != nil {
		return err
	}
	defer s.Close()
	slog.Info("启动服务", "version", version, "engine", api.Mode(), "port", c.ServicePort, "gateway_socket", c.GatewaySocket, "gateway_prefix", c.GatewayPrefix)
	return s.Serve(ctx)
}

func readPassword(args []string, in io.Reader) (string, error) {
	var pw string
	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == "--stdin":
		line, err := bufio.NewReader(io.LimitReader(in, 75)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", errors.New("读取密码失败")
		}
		pw = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	case len(args) == 2 && args[0] == "--password":
		pw = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "--password="):
		pw = strings.TrimPrefix(args[0], "--password=")
	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
		pw = args[0]
	default:
		return "", errors.New(usage)
	}
	if strings.TrimSpace(pw) == "" || len(pw) > 72 || strings.ContainsAny(pw, "\r\n\x00") {
		return "", errors.New("密码不能为空、包含换行或超过 72 字节")
	}
	return pw, nil
}

func makeEngine(c config.Config) (engine.TelegramEngine, error) {
	if c.EngineMode == "tdl" {
		return tdl.New(c, "")
	}
	path := os.Getenv("MOCK_VIDEO_PATH")
	if path == "" {
		return mock.New(), nil
	}
	duration := 12.0
	if value := os.Getenv("MOCK_VIDEO_DURATION_SEC"); value != "" {
		seconds, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, errors.New("MOCK_VIDEO_DURATION_SEC 必须为正数")
		}
		duration = seconds
	}
	return mock.NewWithVideo(path, duration)
}
