package scanner

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/downloader"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// 以受控的引擎完成事件模拟慢速大文件；扫描与实时轮询共用同一个会话。
func TestF07ConcurrentWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, m, path := setup(t)
	defer s.DB.Close()
	msgs := make([]engine.Message, 50000)
	for i := range msgs {
		msgs[i].MsgID = int64(i + 1)
		if i < 200 {
			msgs[i].Video = true
			msgs[i].Size = 6 << 20
			msgs[i].DurationSec = 20
		}
	}
	m.Messages["channel:1"] = msgs
	root := filepath.Dir(path)
	a := store.Source{PeerKey: "chat:2", AccountID: 42, Title: "慢速下载", Enabled: true, TargetDir: root, MediaMode: "flat", PollIntervalSec: 60}
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&a) }))
	id, e := s.StartScan(ctx, Request{SourceID: 1, Mode: "all"})
	check(t, e)
	p := poller.New(s.DB, s.Sessions)
	var now atomic.Int64
	now.Store(1000)
	p.Now = func() time.Time { return time.Unix(now.Load(), 0) }
	check(t, p.TriggerNow(ctx, a.ID))
	taskID, e := s.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{Task: store.Task{AccountID: 42, SourceID: a.ID, PeerKey: a.PeerKey, MsgID: 1, FileSize: 4 << 30}})
	check(t, e)
	d := downloader.New(s.DB, s.Sessions, root, []string{root})
	d.Hooks.Space = func(string) (downloader.Volume, error) { return downloader.Volume{ID: 1, Free: 1 << 40}, nil }
	entered := make(chan struct{})
	release := make(chan struct{})
	m.DownloadHook = func(ctx context.Context, _ string, _ engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return engine.DownloadBatchResult{}, ctx.Err()
		case <-release:
			return engine.DownloadBatchResult{}, errors.New("模拟掉线")
		}
	}
	dlDone := make(chan error, 1)
	go func() { dlDone <- d.RunOnce(ctx) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	scan, poll := make(chan error, 1), make(chan error, 1)
	go func() { scan <- s.Step(ctx, id) }()
	go func() { poll <- p.TriggerNow(ctx, a.ID) }()
	select {
	case <-poll:
		t.Fatal("提前抢占大文件")
	case <-scan:
		t.Fatal("提前抢占大文件")
	case <-time.After(20 * time.Millisecond):
	}
	now.Store(1680)
	close(release)
	if e = <-dlDone; e == nil {
		t.Fatal("预期下载中断")
	}
	check(t, <-poll)
	check(t, <-scan)
	if p.ActualPollLagSec(a.ID) != 620 {
		t.Fatal(p.ActualPollLagSec(a.ID))
	}
	check(t, d.CancelTask(ctx, taskID))
	check(t, s.Step(ctx, id))
	j, e := s.DB.ScanJob(id)
	check(t, e)
	if j.Status != "backpressure" || j.CursorMsgID != 2000 {
		t.Fatal(j)
	}
}
