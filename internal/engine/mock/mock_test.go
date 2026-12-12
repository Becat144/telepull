package mock

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestDualDemo(t *testing.T) {
	ctx := context.Background()
	m := New()
	m.Accounts["download"] = 43
	if _, err := engine.NewSessions(ctx, m, true); err == nil {
		t.Fatal("账号不一致")
	}
	m.Accounts["download"] = 42
	s, err := engine.NewSessions(ctx, m, true)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Export(ctx, engine.Scan, engine.ExportRequest{PeerKey: "channel:1", FromID: 1, ToID: 4})
	if err != nil || len(r.Messages) != 4 {
		t.Fatal(r, err)
	}
	p := filepath.Join(t.TempDir(), "1_2")
	var item engine.DownloadItem
	item.Path = p
	item.Task.AccountID = 42
	item.Task.ID = 2
	item.Task.FileSize = 45
	v, err := s.DownloadBatch(ctx, engine.DownloadBatchRequest{Items: []engine.DownloadItem{item}}, nil)
	b, e := os.ReadFile(p)
	if err != nil || e != nil || len(b) != 45 || len(v.CompletedTaskIDs) != 1 {
		t.Fatal(v, e, err)
	}
}

func TestVideoFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.mp4")
	const sample = "MP4 样本"
	if err := os.WriteFile(path, []byte(sample), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := NewWithVideo(path, 12.5)
	if err != nil {
		t.Fatal(err)
	}
	msg := m.Messages["channel:1"][1]
	if msg.Size != int64(len(sample)) || msg.DurationSec != 12.5 || msg.FileName != "movie.mp4" {
		t.Fatal(msg)
	}
	item := engine.DownloadItem{Task: store.Task{ID: 1, FileSize: msg.Size}, Path: filepath.Join(dir, "1_2")}
	r, err := m.DownloadBatch(context.Background(), "control", engine.DownloadBatchRequest{Items: []engine.DownloadItem{item}}, nil)
	if err != nil || len(r.CompletedTaskIDs) != 1 {
		t.Fatal(err, r)
	}
	if b, err := os.ReadFile(item.Path); err != nil || string(b) != sample {
		t.Fatal(err, string(b))
	}
}

func TestAccountBinding(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(filepath.Join(t.TempDir(), "db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	m := New()
	s, e := engine.NewBoundSessions(ctx, m, false, db)
	if e != nil || s.UserID() != 42 {
		t.Fatal(s, e)
	}
	src := store.Source{AccountID: 42, PeerKey: "channel:1", Enabled: true}
	if e = db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&src) }); e != nil {
		t.Fatal(e)
	}
	id, e := db.EnqueueOrRetryTx(ctx, store.EnqueueRequest{Task: store.Task{SourceID: src.ID, AccountID: 42, PeerKey: src.PeerKey, MsgID: 3}})
	if e != nil {
		t.Fatal(e)
	}
	m.Accounts["control"] = 43
	if _, e = engine.NewBoundSessions(ctx, m, false, db); e == nil {
		t.Fatal("允许切换账号")
	}
	a, e := db.Task(id)
	if e != nil || a.PauseReason != "account_mismatch" {
		t.Fatal(a, e)
	}
	src, e = db.Source(src.ID)
	if e != nil || src.Enabled {
		t.Fatal(src, e)
	}
}
