package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/tdl"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func probeRedaction(ctx context.Context, dir string) error {
	const marker = "VERIFY_ONLY_SENTINEL"
	const message = "socks5://tester:" + marker + "@localhost:1080"
	var logs bytes.Buffer
	newLogger(&logs).Info(message, "password", marker)
	db, err := store.Open(filepath.Join(dir, "verify.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	if err = db.Write(ctx, func(tx *store.Tx) error {
		return tx.Audit(store.AuditLog{Level: "info", Category: "verify", Message: message, DetailJSON: `{"password":"` + marker + `"}`})
	}); err != nil {
		return err
	}
	rows, err := db.AuditLogs(1)
	if err != nil || len(rows) != 1 {
		return errors.New("无法读回验收审计记录")
	}
	for _, data := range [][]byte{logs.Bytes(), []byte(rows[0].Message), []byte(rows[0].DetailJSON)} {
		if bytes.Contains(data, []byte(marker)) || !bytes.Contains(data, []byte("[REDACTED]")) {
			return errors.New("检测到未脱敏的测试凭据")
		}
	}
	return nil
}

// 使用无会话的临时 HOME，测试代理只接收握手，不转发或接收任何登录输入。
func (r *verifyReport) probeIsolation(ctx context.Context, c config.Config) {
	err := probeHandshake(ctx, c)
	r.record(5, "注入 TDL_PROXY、ALL_PROXY、HTTP_PROXY、HTTPS_PROXY，实测本机 SOCKS5 握手", err)
	home := filepath.Join(c.PkgVar, "tdl_home", "control")
	file := filepath.Join(home, "data", "control")
	dir, e := os.Lstat(home)
	info, dbErr := os.Lstat(file)
	if e != nil || !dir.IsDir() || runtime.GOOS != "windows" && dir.Mode().Perm() != 0700 || dbErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		r.record(9, "", errors.New("未观察到安全隔离的 HOME 和非空 BoltDB"))
		return
	}
	r.record(9, fmt.Sprintf("隔离 HOME 权限 %04o，独立 BoltDB %d 字节", dir.Mode().Perm(), info.Size()), nil)
}

func probeHandshake(ctx context.Context, c config.Config) error {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer ln.Close()
	a, err := tdl.New(c, "socks5://"+ln.Addr().String())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	login, err := a.StartLoginCode(ctx, "control", nil)
	if err != nil {
		return err
	}
	defer func() { login.Cancel(); _ = login.Wait() }()
	conn, err := ln.AcceptTCP()
	if err != nil {
		return errors.New("超时或未收到 tdl 的代理连接")
	}
	defer conn.Close()
	if err = conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	var hello [2]byte
	if _, err = io.ReadFull(conn, hello[:]); err != nil || hello[0] != 5 || hello[1] == 0 {
		return errors.New("未收到有效 SOCKS5 握手")
	}
	return nil
}

func readRawSample(path string) ([]engine.Message, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128<<20 {
		return nil, errors.New("导出文件无效或超过 128 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var doc struct {
		ID       int64
		Messages []json.RawMessage
	}
	dec := json.NewDecoder(io.LimitReader(f, 128<<20))
	if dec.Decode(&doc) != nil || dec.Decode(new(any)) != io.EOF || doc.ID <= 0 || doc.Messages == nil {
		return nil, errors.New("导出文件格式无效")
	}
	var messages []engine.Message
	for _, data := range doc.Messages {
		var entry struct {
			ID  int64
			Raw *struct{ ID int64 }
		}
		m, e := ruleengine.ParseRawMessage(data)
		if e != nil || json.Unmarshal(data, &entry) != nil || entry.Raw == nil || m.MsgID != entry.ID {
			return nil, errors.New("样本缺少 --raw 字段或消息 ID 无效")
		}
		messages = append(messages, engine.Message{RawMessage: m, JSON: string(data)})
	}
	return messages, nil
}

func summarize(messages []engine.Message) string {
	var videos, animated, groups, large, edited int
	for _, m := range messages {
		if m.Video {
			videos++
		}
		if m.Animated {
			animated++
		}
		if m.GroupedID != 0 {
			groups++
		}
		if m.DocumentID > 1<<53 || m.DocumentID < -(1<<53) {
			large++
		}
		var item struct{ Raw struct{ EditDate int64 } }
		if json.Unmarshal([]byte(m.JSON), &item) == nil && item.Raw.EditDate > 0 {
			edited++
		}
	}
	return fmt.Sprintf("消息 %d，视频 %d，动图 %d，合集成员 %d，大整数文档 ID %d，编辑 %d", len(messages), videos, animated, groups, large, edited)
}

// 仅在明确指定 --peer 或 --download 后独占真实会话，报告中不输出正文或会话信息。
func (r *verifyReport) probeLive(ctx context.Context, bin, peer string, downloads []string) {
	check := 1
	if peer == "" {
		check = 2
	}
	c, err := config.Load()
	if err != nil {
		r.record(check, "", err)
		return
	}
	lock, err := lockOwner(c.PkgVar)
	if err != nil {
		r.record(check, "", err)
		return
	}
	defer lock.Close()
	st, err := os.Lstat(filepath.Join(c.PkgVar, "tdl_home", "control", "data", "control"))
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
		r.record(check, "", errors.New("未找到已登录的 control 会话文件"))
		return
	}
	c.TDLBin = bin
	proxy := os.Getenv("VERIFY_TDL_PROXY")
	a, err := tdl.New(c, proxy)
	if err != nil {
		r.record(check, "", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if proxy != "" {
		result, e := a.TestProxy(ctx, proxy, "control")
		r.record(18, fmt.Sprintf("代理握手 %t，DC %t，RPC %t，耗时 %d ms", result.ProxyOK, result.DCOK, result.RPCOK, result.RTT.Milliseconds()), e)
		if e != nil || !result.RPCOK {
			r.record(check, "", errors.New("代理探测未通过或会话未登录"))
			return
		}
	}
	if peer != "" {
		r.probeExport(ctx, a, peer)
	}
	if len(downloads) > 0 {
		dir, e := os.MkdirTemp(filepath.Join(c.PkgVar, "tmp"), "verify-batch-*")
		if e != nil {
			r.record(2, "", e)
			return
		}
		defer os.RemoveAll(dir)
		req, e := prepareBatch(ctx, a, dir, downloads)
		if e != nil {
			r.record(2, "", e)
			return
		}
		r.probeBatch(ctx, a, req)
	}
}

func (r *verifyReport) probeExport(ctx context.Context, a *tdl.Adapter, peer string) {
	kind, id, err := engine.ParsePeerKey(peer)
	if err != nil {
		r.record(1, "", errors.New("无效 peer_key"))
		return
	}
	req := engine.ExportRequest{PeerKey: peer, Last: 50}
	if kind != "saved" {
		dialogs, e := a.ListDialogs(ctx, "control")
		if e != nil {
			r.record(6, "", e)
			return
		}
		for _, d := range dialogs {
			if d.PeerKey == peer {
				req.ChatArg = d.TDLChatArg
				break
			}
		}
		if req.ChatArg == "" {
			r.record(6, "", errors.New("chat ls 中未找到指定对话"))
			return
		}
	}
	data, err := a.ExportMessages(ctx, "control", req)
	r.record(1, "tdl chat export --all --with-content --raw -T last -i 50。"+summarize(data.Messages), err)
	if err != nil {
		return
	}
	if data.DialogID != id {
		r.record(6, "", errors.New("对话 ID 不一致"))
		return
	}
	r.record(6, fmt.Sprintf("已核对 %s 类型对话 ID 及 %d 条消息的身份", kind, len(data.Messages)), nil)
	if len(data.Messages) == 0 {
		r.record(13, "导出成功，当前对话为空", nil)
		return
	}
	last := data.Messages[len(data.Messages)-1].MsgID
	req.Last, req.FromID, req.ToID = 0, last, last
	one, e := a.ExportMessages(ctx, "control", req)
	if e == nil && (len(one.Messages) != 1 || one.Messages[0].MsgID != last) {
		e = errors.New("单条 ID 区间未能重现末条消息")
	}
	r.record(13, "tdl chat export -T id 实测单条闭区间", e)
}

func probeFrame(ctx context.Context, dir, custom, input string) (string, error) {
	ff, err := config.DiscoverFFmpeg(custom)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(ff)
	if err != nil {
		return "", err
	}
	detail := fmt.Sprintf("%s，权限 %04o", ff, info.Mode().Perm())
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	run := func(args ...string) error {
		cmd := exec.CommandContext(ctx, ff, append([]string{"-nostdin", "-v", "error"}, args...)...)
		childproc.Configure(cmd)
		return childproc.Run(cmd)
	}
	if input == "" {
		input = filepath.Join(dir, "bench.mp4")
		if err = run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=10", "-t", "1", "-c:v", "mpeg4", input); err != nil {
			return detail, fmt.Errorf("生成测试样本失败 %w", err)
		}
		detail += "，合成样本"
	} else if st, e := os.Stat(input); e != nil || !st.Mode().IsRegular() {
		return detail, errors.New("视频样本必须为本地常规文件")
	}
	out := filepath.Join(dir, "frame.jpg")
	start := time.Now()
	if err = run("-ss", "0", "-i", input, "-frames:v", "1", "-q:v", "2", out); err != nil {
		return detail, fmt.Errorf("截帧失败 %w", err)
	}
	elapsed := time.Since(start)
	f, err := os.Open(out)
	if err != nil {
		return detail, err
	}
	defer f.Close()
	im, err := jpeg.DecodeConfig(f)
	if err != nil {
		return detail, err
	}
	return fmt.Sprintf("%s，截帧 %d×%d，耗时 %d ms", detail, im.Width, im.Height, elapsed.Milliseconds()), nil
}
