package poller

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestConcurrentInitialPoll(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	src := store.Source{AccountID: 42, PeerKey: "channel:1", Enabled: true}
	if err = db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&src) }); err != nil {
		t.Fatal(err)
	}
	m := mock.New()
	s, err := engine.NewSessions(ctx, m, false)
	if err != nil {
		t.Fatal(err)
	}
	// 在手动请求读取快照后模拟后台轮询先完成初始化。
	m.ExportHook = func(ctx context.Context, _ string, _ engine.ExportRequest) (engine.ExportResult, error) {
		err := db.Write(ctx, func(tx *store.Tx) error { return tx.PollAt(src.ID, 4, time.Now().Unix()) })
		return engine.ExportResult{Messages: m.Messages[src.PeerKey][3:]}, err
	}
	if err = New(db, s).TriggerNow(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := db.PendingCount(); err != nil || n != 0 {
		t.Fatal("重复轮询错误入队", n, err)
	}
}

func TestF07EmptyFirstVideoLagAndExpiry(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	m := mock.New()
	s, _ := engine.NewSessions(ctx, m, false)
	src := store.Source{AccountID: 42, PeerKey: "channel:1", Enabled: true, PollIntervalSec: 10}
	if e = db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&src) }); e != nil {
		t.Fatal(e)
	}
	v := m.Messages[src.PeerKey][1]
	v.MsgID = 1
	m.Messages[src.PeerKey] = nil
	p := New(db, s)
	now := time.Now().Truncate(time.Second)
	p.Now = func() time.Time { return now }
	poll := func() {
		t.Helper()
		if e := p.TriggerNow(ctx, src.ID); e != nil {
			t.Fatal(e)
		}
	}
	poll()
	a, _ := db.Source(src.ID)
	if !a.WatermarkInitialized || a.LastSeenMsgID != 0 {
		t.Fatal(a)
	}
	m.Messages[src.PeerKey] = []engine.Message{v}
	now = now.Add(35 * time.Second)
	poll()
	if p.ActualPollLagSec(src.ID) != 25 {
		t.Fatal(p.ActualPollLagSec(src.ID))
	}
	g, _ := db.Groups(src.ID)
	if len(g) != 1 {
		t.Fatal(g)
	}
	now = now.Add(16 * time.Second)
	// 手动检查的来源即使没有开启自动轮询，也不能把尾部合集永久留在缓冲区。
	p.Start(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if n, _ := db.PendingCount(); n > 0 {
			break
		}
		time.Sleep(time.Millisecond * 10)
	}
	p.Stop()
	rows, e := db.Tasks("pending", 10)
	if e != nil || len(rows) != 1 || rows[0].MsgID != 1 {
		t.Fatal(rows, e)
	}
	v.MsgID = 4005
	v.GroupedID = 0
	v.DocumentID++
	m.Messages[src.PeerKey] = []engine.Message{v}
	poll()
	a, _ = db.Source(src.ID)
	if a.LastSeenMsgID != 2001 {
		t.Fatal(a)
	}
	poll()
	poll()
	rows, _ = db.Tasks("pending", 10)
	if len(rows) != 2 {
		t.Fatal(rows)
	}
}

func TestF06PollCatchup(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(filepath.Join(t.TempDir(), "db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	m := mock.New()
	s, e := engine.NewSessions(ctx, m, false)
	if e != nil {
		t.Fatal(e)
	}
	src := store.Source{AccountID: 42, PeerKey: "channel:1", Enabled: true, PollIntervalSec: 180, WatermarkInitialized: true}
	if e = db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&src) }); e != nil {
		t.Fatal(e)
	}
	for i := range m.Messages[src.PeerKey] {
		m.Messages[src.PeerKey][i].MsgID += 1998
	}
	p := New(db, s)
	now := time.Now()
	p.Now = func() time.Time { return now }
	if e = p.TriggerNow(ctx, src.ID); e != nil {
		t.Fatal(e)
	}
	src, e = db.Source(src.ID)
	if e != nil || src.LastPolledAt != nil {
		t.Fatal("积压时未安排立即续拉", src, e)
	}
	now = now.Add(time.Minute)
	if e = p.TriggerNow(ctx, src.ID); e != nil {
		t.Fatal(e)
	}
	now = now.Add(16 * time.Second)
	if e = p.TriggerNow(ctx, src.ID); e != nil {
		t.Fatal(e)
	}
	a, e := db.Tasks("pending", 4)
	if e != nil || len(a) != 3 || a[0].PartTotal != 3 || a[2].Caption != "海边日记 #旅行" {
		t.Fatal(e, a)
	}
}
