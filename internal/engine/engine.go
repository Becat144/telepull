// Package engine 定义 Telegram 适配器与会话调度契约。
package engine

import (
	"context"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type AccountInfo struct {
	UserID      int64
	Online      bool
	DisplayName string
	Username    string
	IsPremium   *bool
	PrimaryDC   int
}

type LoginEvent struct{ Kind, Data string }

type LoginSession interface {
	Send(string) error
	Cancel()
	Wait() error
}

type DesktopImport struct {
	Path      string
	Encrypted bool
}

type ProxyTestResult struct {
	ProxyOK, DCOK, RPCOK bool
	RTT                  time.Duration
}

type Dialog = store.Dialog
type ExportRequest struct {
	PeerKey, ChatArg string
	Last             int
	FromID, ToID     int64
	// TopicID 与 ReplyPostID 为零时保持既有导出行为。
	TopicID     int64
	ReplyPostID int64
}

type Message struct {
	ruleengine.RawMessage
	JSON string
}

type ExportResult struct {
	DialogID int64
	Messages []Message
}

type DownloadItem struct {
	Task store.Task
	Path string
}

type DownloadBatchRequest struct {
	Dir            string
	ManifestFiles  []string
	Items          []DownloadItem
	Limit, Threads int
	CanContinue    bool
	// 非空时只传递单个任务的顺序数据，回调返回前不能复用缓冲区。
	Stream      func(context.Context, []byte) error
	Cache       StreamCache
	DiskReserve uint64
	// DownloadProxy 仅作用于 tdl dl 子进程，控制会话仍走原有代理租约。
	DownloadProxy string
	// BandwidthWait 非空时逐块申请下载令牌，用于确定性限速测试。
	BandwidthWait func(ctx context.Context, n int) error
}

type TaskProgress struct{ TaskID, Bytes int64 }

type DownloadBatchResult struct {
	CompletedTaskIDs []int64
	TaskErrors       map[int64]error
}

type TelegramEngine interface {
	Mode() string
	Version(context.Context) (string, error)
	ProbeAuth(context.Context, string) (AccountInfo, error)
	StartLoginQR(context.Context, string, func(LoginEvent)) (LoginSession, error)
	StartLoginCode(context.Context, string, func(LoginEvent)) (LoginSession, error)
	ImportDesktopUnencrypted(context.Context, string, DesktopImport, func(LoginEvent)) (LoginSession, error)
	Logout(context.Context, string) error
	TestProxy(ctx context.Context, proxyURL, ns string) (ProxyTestResult, error)
	ListDialogs(context.Context, string) ([]Dialog, error)
	ExportMessages(context.Context, string, ExportRequest) (ExportResult, error)
	DownloadBatch(context.Context, string, DownloadBatchRequest, func(TaskProgress)) (DownloadBatchResult, error)
}
