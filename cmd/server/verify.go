package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/downloader"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

type verifyCheck struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Manual string `json:"manual"`
}

type verifyReport struct {
	Time        string        `json:"time"`
	Platform    string        `json:"platform"`
	ExpectedTDL string        `json:"expected_tdl"`
	Version     string        `json:"version"`
	Verdict     string        `json:"verdict"`
	Checks      []verifyCheck `json:"checks"`
}

func newReport() verifyReport {
	r := verifyReport{Time: time.Now().UTC().Format(time.RFC3339), Platform: runtime.GOOS + "/" + runtime.GOARCH, ExpectedTDL: tdl.Version, Verdict: "PENDING"}
	for i, v := range [][2]string{
		{"--raw 导出字段完整性", "用 --peer 指定测试会话，覆盖视频、动图、混合合集、缺失字段、64 位 ID 和已编辑消息，与客户端逐项核对。"},
		{"跨频道并发下载", "在两个频道准备相同消息 ID，以 tdl dl -f A.json -f B.json 下载。删除一条后复测退出码和产物。"},
		{"中断与批次恢复", "下载大文件时发送 SIGINT，以相同清单加 --continue 重启，记录已完成项与中断项重传字节。"},
		{"临时文件与完成判定", "对同一下载采样 stat 的 size 和 blocks，核对终端完成事件、异常残留与文件哈希。"},
		{"代理环境变量", "在受控网络中分别仅设 ALL_PROXY、HTTP_PROXY、TDL_PROXY，核对每次握手及目标 DC。"},
		{"Peer ID 一致性", "用 chat ls、export、dl 核对空收藏夹、普通群、超级群及公私频道的类型与数字 ID。"},
		{"ffmpeg 权限与截帧", "以飞牛应用用户执行 --sample 实际视频，再移除 ffmpeg 验证仅生成 NFO。"},
		{"飞牛安装包", "在 x86 和 arm 实机安装并检查回调、桌面权限和 start/stop/status。"},
		{"HOME 隔离", "以 package 用户跟踪文件写入，核对系统 HOME 未变化，重启后验证原会话可用。"},
		{"双会话并行", "同一账号分别扫码授权 control 和 download，同时导出及下载，确认无锁冲突或踢线。"},
		{"登录交互", "实测 QR 刷新、手机验证码、两步验证、取消、超时回收和未加密桌面多账号选择。"},
		{"逐任务完成判定", "混合成功、失败、消息删除和 --skip-same，核对各任务状态与最终文件。"},
		{"增量边界", "在空频道依次发送首条视频和纯文本，检查水位及连续 ID 窗口无遗漏或重复。"},
		{"进程组终止与恢复", "下载中分别注入 SIGINT、SIGTERM、SIGKILL，重启后验证 BoltDB 解锁及已验证和未验证产物分类。"},
		{"共享目录与防覆盖", "对各已授权存储池执行 --target，撤销 ACL 后复测，并核对跨卷复制和断电恢复。"},
		{"HTTPS 与桌面入口", "在飞牛桌面确认 iframe、CSP、Secure Cookie、CSRF、WebSocket 连接及跨域拒绝。"},
		{"敏感信息巡检", "用一次性测试凭据核对进程列表、应用和 tdl 日志、SQLite 审计及诊断包，均不得留明文。"},
		{"代理端到端", "设置 VERIFY_TDL_PROXY 后执行 --peer。在隔离测试网络禁用直连，核对导出和下载全部流量。"},
	} {
		r.Checks = append(r.Checks, verifyCheck{ID: i + 1, Name: v[0], Status: "manual", Manual: v[1]})
	}
	return r
}

func (r *verifyReport) record(id int, detail string, err error) {
	c := &r.Checks[id-1]
	c.Status = "partial"
	if err != nil {
		c.Status = "failed"
		detail = strings.TrimSpace(detail + " " + err.Error())
		r.Verdict = "NO-GO"
	}
	c.Detail = redact.RedactString(detail)
}

func (r verifyReport) write(out io.Writer, format string) error {
	if format == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Phase 0 验收报告\n\n%s · %s · %s\n\ntdl 要求 %s，实测 %s\n\n", r.Time, r.Platform, r.Verdict, r.ExpectedTDL, r.Version)
	b.WriteString("| 编号 | 验证项 | 状态 | 实测证据 | 待人工验证 |\n|---:|---|---|---|---|\n")
	for _, c := range r.Checks {
		status := map[string]string{"failed": "失败", "partial": "部分实测", "manual": "待人工", "degraded": "降级"}[c.Status]
		detail := strings.NewReplacer("|", "\\|", "\n", " ", "\r", " ").Replace(c.Detail)
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s |\n", c.ID, c.Name, status, detail, c.Manual)
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func verifyTDL(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("verify-tdl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "json", "报告格式 json 或 markdown")
	bin := fs.String("tdl", os.Getenv("TDL_BIN"), "tdl 可执行文件，默认读取 TDL_BIN 或 PATH")
	ff := fs.String("ffmpeg", "", "可信 ffmpeg 绝对路径")
	sample := fs.String("sample", "", "本地视频文件，省略时自动生成短视频")
	target := fs.String("target", "", "已授权共享目录，默认使用首个共享目录或临时目录")
	raw := fs.String("raw", "", "本地 tdl chat export --raw 导出文件")
	peer := fs.String("peer", "", "停服后用已有 control 会话实测导出，例如 channel:123；代理从 VERIFY_TDL_PROXY 读取")
	var downloads []string
	fs.Func("download", "停服后下载指定实测视频，例如 channel:123/1。可重复指定，每个对话限一条，最多四个对话，总计 128 MiB，结束自动清理", func(value string) error {
		downloads = append(downloads, value)
		return nil
	})
	strict := fs.Bool("strict", false, "有待人工项目时也返回非零退出码")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.PrintDefaults()
			return nil
		}
		return errors.New("无法解析验收参数，请运行 verify-tdl --help")
	}
	if fs.NArg() != 0 || (*format != "json" && *format != "markdown" && *format != "md") || (*raw != "" && *peer != "") {
		return errors.New("请检查报告格式和参数，--raw 与 --peer 只能选一个")
	}
	if *bin == "" {
		*bin = "tdl"
	}
	root, err := os.MkdirTemp("", "tg-fnos-verify-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	r := newReport()
	c := config.Config{PkgVar: root, TDLBin: *bin}
	a, err := tdl.New(c, "")
	if err == nil {
		r.Version, err = a.Version(ctx)
	}
	if err != nil {
		r.Version = "未通过"
		r.record(9, "tdl 版本或隔离启动失败", err)
	} else {
		r.probeIsolation(ctx, c)
	}
	if *raw != "" {
		messages, e := readRawSample(*raw)
		r.record(1, "本地样本。"+summarize(messages), e)
	}
	if *peer != "" || len(downloads) > 0 {
		r.probeLive(ctx, *bin, *peer, downloads)
	}
	detail, e := probeFrame(ctx, root, *ff, *sample)
	if e != nil {
		r.record(7, strings.TrimSpace(detail+" "+e.Error())+"，可降级为仅生成 NFO", nil)
		r.Checks[6].Status = "degraded"
	} else {
		r.record(7, detail, nil)
	}
	detail, e = probeProcessGroup(ctx)
	if detail != "" || e != nil {
		r.record(14, detail, e)
	}
	roots := filepath.SplitList(os.Getenv("TRIM_DATA_SHARE_PATHS"))
	dir := root
	if *target == "" && len(roots) > 0 {
		*target = roots[0]
	}
	if *target != "" {
		dir, err = config.ValidateAllowedPath(*target, roots)
	} else {
		err = nil
	}
	method := ""
	if err == nil {
		method, err = downloader.ProbePublish(dir)
	}
	info := "临时目录"
	if *target != "" {
		info = "授权目录"
	}
	if err != nil {
		r.record(15, info+"发布失败", err)
	} else {
		info += " " + method + " 发布与重名拒绝通过，文件 fsync 成功"
		if runtime.GOOS == "linux" {
			info += "，目录 fsync 成功"
		} else {
			info += "，目录 fsync 待 Linux 实测"
		}
		r.record(15, info, nil)
	}
	r.record(17, "用合成测试凭据核验结构化日志与 SQLite 审计记录", probeRedaction(ctx, root))
	if err = r.write(out, *format); err != nil {
		return err
	}
	if r.Verdict == "NO-GO" {
		return errors.New("部分验收检查失败，详见报告")
	}
	if *strict {
		return errors.New("仍有待人工验证的项目")
	}
	return ctx.Err()
}
