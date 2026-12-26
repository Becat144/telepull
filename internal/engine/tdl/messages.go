package tdl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
)

func (a *Adapter) ProbeAuth(ctx context.Context, ns string) (engine.AccountInfo, error) {
	rawProxy, release, err := a.acquireProxy(ctx)
	if err != nil {
		return engine.AccountInfo{}, err
	}
	defer release()
	return a.probe(ctx, ns, rawProxy)
}

func (a *Adapter) probe(ctx context.Context, ns, proxy string) (engine.AccountInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	raw, err := a.export(ctx, ns, proxy, []string{"chat", "export", "-T", "last", "-i", "1", "--all"})
	if errors.Is(err, errOffline) {
		return engine.AccountInfo{}, nil
	}
	if err != nil {
		return engine.AccountInfo{}, err
	}
	return engine.AccountInfo{UserID: raw.ID, Online: true}, nil
}

func (a *Adapter) ListDialogs(ctx context.Context, ns string) ([]engine.Dialog, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rawProxy, release, err := a.acquireProxy(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	b, err := a.run(ctx, ns, rawProxy, nil, "chat", "ls", "-o", "json")
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID             int64
		Type, Username string
		Name           string `json:"visible_name"`
	}
	if json.Unmarshal(b, &list) != nil {
		return nil, errors.New("tdl 对话列表格式错误")
	}
	var dialogs []engine.Dialog
	seen := make(map[int64]string)
	for _, d := range list {
		kind := d.Type
		switch kind {
		case "private":
			kind = "user"
		case "group":
			// 上游 processChat 对普通群固定输出 "-"，超级群走 processChannel。
			if d.Username == "-" {
				kind = "chat"
				d.Username = ""
			} else {
				kind = "channel"
			}
		case "channel":
		default:
			continue
		}
		if d.ID <= 0 || seen[d.ID] != "" && seen[d.ID] != kind {
			return nil, errors.New("tdl 对话数字标识无效或存在类型冲突")
		}
		seen[d.ID] = kind
		arg := d.Username
		if arg == "" {
			arg = strconv.FormatInt(d.ID, 10)
		}
		dialogs = append(dialogs, engine.Dialog{PeerKey: engine.FormatPeerKey(kind, d.ID), PeerType: kind, RawPeerID: d.ID, TDLChatArg: arg, Title: d.Name, Username: d.Username, UpdatedAt: time.Now().Unix()})
	}
	return dialogs, nil
}

type rawExport struct {
	ID       int64
	Messages []json.RawMessage
}

func (a *Adapter) export(ctx context.Context, ns, proxy string, args []string) (out rawExport, err error) {
	if _, err = a.home(ns); err != nil {
		return out, err
	}
	f, err := os.CreateTemp(filepath.Join(a.cfg.PkgVar, "tmp"), "export-*.json")
	if err != nil {
		return out, err
	}
	defer os.Remove(f.Name())
	if err = f.Close(); err != nil {
		return out, err
	}
	if _, err = a.run(ctx, ns, proxy, nil, append(args, "-o", f.Name())...); err != nil {
		return out, err
	}
	stat, err := os.Lstat(f.Name())
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > 128<<20 {
		return out, errors.New("tdl 导出文件异常或过大")
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		return out, err
	}
	if json.Unmarshal(b, &out) != nil || out.ID <= 0 || out.Messages == nil {
		return rawExport{}, errors.New("tdl 导出内容不完整")
	}
	return out, nil
}

func (a *Adapter) ExportMessages(ctx context.Context, ns string, r engine.ExportRequest) (engine.ExportResult, error) {
	return a.exportMessages(ctx, ns, r, false)
}

func (a *Adapter) exportMessages(ctx context.Context, ns string, r engine.ExportRequest, numeric bool) (engine.ExportResult, error) {
	rawProxy, release, err := a.acquireProxy(ctx)
	if err != nil {
		return engine.ExportResult{}, err
	}
	defer release()
	return a.exportMessagesWithProxy(ctx, ns, rawProxy, r, numeric)
}

func (a *Adapter) exportMessagesWithProxy(ctx context.Context, ns, rawProxy string, r engine.ExportRequest, numeric bool) (engine.ExportResult, error) {
	var result engine.ExportResult
	if r.ReplyPostID > 0 {
		// 评论导出的对话映射与分页尚未按固定版 tdl 验证，先明确拒绝。
		return result, errors.New("评论区导出能力未验证，暂不可用")
	}
	resolveByArg := r.PeerKey == "" && r.ChatArg != "" && r.Last == 0 && r.FromID > 0 && r.ToID >= r.FromID && r.ToID-r.FromID < 2000 && r.ToID < math.MaxInt32
	var kind string
	var expected int64
	var err error
	if resolveByArg {
		kind = "channel"
	} else {
		kind, expected, err = engine.ParsePeerKey(r.PeerKey)
		if err != nil {
			return result, err
		}
	}
	args := []string{"chat", "export", "--all", "--with-content", "--raw"}
	if resolveByArg {
		args = append(args, "-c", r.ChatArg)
	} else if numeric || kind != "saved" {
		arg := r.ChatArg
		if numeric || arg == "" {
			arg = strconv.FormatInt(expected, 10)
		}
		args = append(args, "-c", arg)
	}
	switch {
	case r.Last > 0 && r.Last <= 2000 && r.FromID == 0 && r.ToID == 0:
		args = append(args, "-T", "last", "-i", strconv.Itoa(r.Last))
	case r.Last == 0 && r.FromID > 0 && r.ToID >= r.FromID && r.ToID-r.FromID < 2000 && r.ToID < math.MaxInt32:
		args = append(args, "-T", "id", "-i", fmt.Sprintf("%d,%d", r.FromID, r.ToID))
	default:
		return result, errors.New("tdl 导出区间无效或超过 2000 条")
	}
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	raw, err := a.export(ctx, ns, rawProxy, args)
	if err != nil {
		return result, err
	}
	if resolveByArg {
		expected = raw.ID
	}
	if raw.ID != expected || len(raw.Messages) > 2000 || r.Last > 0 && len(raw.Messages) > r.Last {
		return result, errors.New("tdl 导出对话或条数不匹配")
	}
	result.DialogID = raw.ID
	seen := make(map[int64]bool)
	for _, data := range raw.Messages {
		var meta struct {
			ID  int64
			Raw struct {
				PeerID struct{ UserID, ChatID, ChannelID int64 }
			}
		}
		m, e := ruleengine.ParseRawMessage(data)
		if e != nil || json.Unmarshal(data, &meta) != nil || m.MsgID != meta.ID || seen[m.MsgID] || r.Last == 0 && (m.MsgID < r.FromID || m.MsgID > r.ToID) {
			return engine.ExportResult{}, errors.New("tdl 消息标识无效或越界")
		}
		p := meta.Raw.PeerID
		actual := map[string]int64{"user": p.UserID, "saved": p.UserID, "chat": p.ChatID, "channel": p.ChannelID}
		if actual[kind] != expected {
			return engine.ExportResult{}, errors.New("tdl 原始消息的对话类型或 ID 与请求不符")
		}
		seen[m.MsgID] = true
		if r.TopicID > 0 && m.TopicID != r.TopicID && m.ReplyToTopID != r.TopicID {
			continue
		}
		result.Messages = append(result.Messages, engine.Message{RawMessage: m, JSON: string(data)})
	}
	sort.Slice(result.Messages, func(i, j int) bool { return result.Messages[i].MsgID < result.Messages[j].MsgID })
	return result, nil
}
