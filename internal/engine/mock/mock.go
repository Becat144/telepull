// Package mock 提供无需网络和真实会话的演示引擎。钩子应在启动工作协程前设置。
package mock

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
)

type Engine struct {
	mu        sync.RWMutex
	videoPath string
	userID    int64
	Accounts  map[string]int64
	Dialogs   []engine.Dialog
	Messages  map[string][]engine.Message
	// Replies 按频道帖 ID 提供模拟评论消息，键为消息所在对话的 PeerKey。
	Replies        map[string]map[int64][]engine.Message
	BytesPerSecond int64
	ExportHook     func(context.Context, string, engine.ExportRequest) (engine.ExportResult, error)
	DownloadHook   func(context.Context, string, engine.DownloadBatchRequest, func(engine.TaskProgress)) (engine.DownloadBatchResult, error)
}

var _ engine.TelegramEngine = (*Engine)(nil)

func New() *Engine {
	return NewForUser(42)
}

func NewForUser(id int64) *Engine {
	m := &Engine{userID: id, Accounts: map[string]int64{"control": id, "download": id}, Messages: make(map[string][]engine.Message)}
	for _, d := range []engine.Dialog{{PeerType: "channel", RawPeerID: 1, Title: "演示频道"}, {PeerType: "chat", RawPeerID: 2, Title: "演示群组"}, {PeerType: "saved", RawPeerID: id, Title: "收藏夹"}} {
		d.PeerKey = engine.FormatPeerKey(d.PeerType, d.RawPeerID)
		d.TDLChatArg = fmt.Sprint(d.RawPeerID)
		m.Dialogs = append(m.Dialogs, d)
		for i := int64(1); i <= 4; i++ {
			v := ruleengine.RawMessage{MsgID: i, GroupedID: 99, Date: 1767225600 + i}
			if i == 1 {
				v.Caption = "海边日记 #旅行"
			} else {
				v.Video = true
				v.FileName = "demo.mp4"
				v.Size = 6 << 20
				v.DurationSec = 30
				v.DocumentID = 100*d.RawPeerID + i
				v.DCID = 1
			}
			m.Messages[d.PeerKey] = append(m.Messages[d.PeerKey], engine.Message{RawMessage: v})
		}
	}
	return m
}

func (*Engine) Mode() string { return "mock" }

// NewWithVideo 使用指定样本替换演示视频，按块复制以保留进度和取消语义。
func NewWithVideo(path string, duration float64) (*Engine, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || !strings.EqualFold(filepath.Ext(path), ".mp4") {
		return nil, errors.New("MOCK_VIDEO_PATH 必须是非空 MP4 文件")
	}
	if duration <= 0 || math.IsInf(duration, 0) || math.IsNaN(duration) {
		return nil, errors.New("MOCK_VIDEO_DURATION_SEC 必须为正数")
	}
	m := New()
	m.videoPath = path
	for _, messages := range m.Messages {
		for i := range messages {
			if v := &messages[i]; v.Video {
				v.FileName, v.Size, v.DurationSec = info.Name(), info.Size(), duration
				v.MIMEType = "video/mp4"
			}
		}
	}
	return m, nil
}

func (*Engine) Version(context.Context) (string, error) { return "mock", nil }

func (m *Engine) ProbeAuth(ctx context.Context, ns string) (engine.AccountInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id := m.Accounts[ns]
	if id <= 0 {
		return engine.AccountInfo{}, ctx.Err()
	}
	return engine.AccountInfo{UserID: id, Online: true, DisplayName: "飞牛影音玩家", Username: "fnos_media", PrimaryDC: 5}, ctx.Err()
}

func (m *Engine) Logout(ctx context.Context, ns string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.Accounts, ns)
	return ctx.Err()
}

func (m *Engine) TestProxy(ctx context.Context, _, ns string) (engine.ProxyTestResult, error) {
	a, e := m.ProbeAuth(ctx, ns)
	return engine.ProxyTestResult{ProxyOK: true, DCOK: true, RPCOK: a.Online, RTT: time.Millisecond}, e
}

func (m *Engine) ListDialogs(ctx context.Context, ns string) ([]engine.Dialog, error) {
	return slices.Clone(m.Dialogs), ctx.Err()
}

type session struct {
	done   chan struct{}
	cancel context.CancelFunc
	input  chan string
	err    error
}

func (s *session) Wait() error { <-s.done; return s.err }

func (s *session) Send(v string) error {
	select {
	case <-s.done:
		return errors.New("会话已结束")
	case s.input <- v:
		return nil
	}
}

func (s *session) Cancel() { s.cancel() }

func (m *Engine) login(ctx context.Context, ns string, emit func(engine.LoginEvent), steps ...string) (engine.LoginSession, error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &session{done: make(chan struct{}), cancel: cancel, input: make(chan string, 1)}
	go func() {
		defer close(s.done)
		defer cancel()
		for _, k := range steps {
			if emit != nil {
				data := "mock"
				if k == "desktop_account" {
					data = fmt.Sprintf(`["%d"]`, m.userID)
				}
				emit(engine.LoginEvent{Kind: k, Data: data})
			}
			if k == "qr" {
				continue
			}
			select {
			case <-ctx.Done():
				s.err = ctx.Err()
				return
			case <-s.input:
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if s.err = ctx.Err(); s.err == nil {
			m.Accounts[ns] = m.userID
		}
	}()
	return s, nil
}

func (m *Engine) StartLoginQR(c context.Context, n string, f func(engine.LoginEvent)) (engine.LoginSession, error) {
	return m.login(c, n, f, "qr")
}

func (m *Engine) StartLoginCode(c context.Context, n string, f func(engine.LoginEvent)) (engine.LoginSession, error) {
	return m.login(c, n, f, "phone", "code", "password")
}

func (m *Engine) ImportDesktopUnencrypted(c context.Context, n string, r engine.DesktopImport, f func(engine.LoginEvent)) (engine.LoginSession, error) {
	if r.Encrypted {
		return nil, errors.New("不支持加密导入")
	}
	return m.login(c, n, f, "desktop_account")
}

func (m *Engine) ExportMessages(ctx context.Context, ns string, r engine.ExportRequest) (engine.ExportResult, error) {
	if m.ExportHook != nil {
		return m.ExportHook(ctx, ns, r)
	}
	_, id, e := engine.ParsePeerKey(r.PeerKey)
	if e != nil {
		return engine.ExportResult{}, e
	}
	v := engine.ExportResult{DialogID: id}
	source := m.Messages[r.PeerKey]
	if r.ReplyPostID > 0 {
		source = m.Replies[r.PeerKey][r.ReplyPostID]
	}
	for _, a := range source {
		if r.TopicID > 0 && a.TopicID != r.TopicID && a.ReplyToTopID != r.TopicID {
			continue
		}
		if r.Last > 0 || a.MsgID >= r.FromID && a.MsgID <= r.ToID {
			v.Messages = append(v.Messages, a)
		}
	}
	slices.SortFunc(v.Messages, func(a, b engine.Message) int { return cmp.Compare(b.MsgID, a.MsgID) })
	if r.Last > 0 && r.Last < len(v.Messages) {
		v.Messages = v.Messages[:r.Last]
	}
	return v, ctx.Err()
}

func (m *Engine) DownloadBatch(ctx context.Context, ns string, r engine.DownloadBatchRequest, progress func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
	if m.DownloadHook != nil {
		return m.DownloadHook(ctx, ns, r, progress)
	}
	v := engine.DownloadBatchResult{TaskErrors: make(map[int64]error)}
	if r.Stream != nil {
		return v, errors.New("模拟引擎不支持 Google Drive 实际上传")
	}
	for _, a := range r.Items {
		if err := ctx.Err(); err != nil {
			return v, err
		}
		if err := m.writeWithWait(ctx, a, progress, r.BandwidthWait); err != nil {
			v.TaskErrors[a.Task.ID] = err
		} else {
			v.CompletedTaskIDs = append(v.CompletedTaskIDs, a.Task.ID)
		}
	}
	return v, ctx.Err()
}

func (m *Engine) write(ctx context.Context, a engine.DownloadItem, progress func(engine.TaskProgress)) error {
	return m.writeWithWait(ctx, a, progress, nil)
}

func (m *Engine) writeWithWait(ctx context.Context, a engine.DownloadItem, progress func(engine.TaskProgress), wait func(context.Context, int) error) error {
	var src *os.File
	if m.videoPath != "" {
		var err error
		src, err = os.Open(m.videoPath)
		if err != nil {
			return err
		}
		defer src.Close()
		if info, err := src.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() != a.Task.FileSize {
			return errors.New("模拟下载样本发生变化")
		}
	}
	f, err := os.OpenFile(a.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	buf := bytes.Repeat([]byte{byte(a.Task.MsgID)}, 64<<10)
	var lastProgress time.Time
	for n := int64(0); n < a.Task.FileSize; {
		size := min(int64(len(buf)), a.Task.FileSize-n)
		if wait != nil {
			if err := wait(ctx, int(size)); err != nil {
				f.Close()
				return err
			}
		}
		if speed := m.BytesPerSecond; speed > 0 {
			size = min(size, max(1, speed/10))
			select {
			case <-ctx.Done():
				f.Close()
				return ctx.Err()
			case <-time.After(time.Duration(size) * time.Second / time.Duration(speed)):
			}
		}
		if err = ctx.Err(); err != nil {
			f.Close()
			return err
		}
		if src != nil {
			if _, err = io.ReadFull(src, buf[:size]); err != nil {
				f.Close()
				return err
			}
		}
		if _, err = f.Write(buf[:size]); err != nil {
			f.Close()
			return err
		}
		n += size
		// 实机样本复制速度很高，避免每个 64 KiB 分块都触发一次 SQLite 同步写。
		if progress != nil && (src == nil || n == a.Task.FileSize || time.Since(lastProgress) >= 250*time.Millisecond) {
			lastProgress = time.Now()
			progress(engine.TaskProgress{TaskID: a.Task.ID, Bytes: n})
		}
	}
	return f.Close()
}
