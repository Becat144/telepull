package scanner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func check(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

func setup(t *testing.T) (*Scanner, *mock.Engine, string) {
	path := filepath.Join(t.TempDir(), "db")
	db, e := store.Open(path)
	check(t, e)
	m := mock.New()
	s, e := engine.NewSessions(context.Background(), m, false)
	check(t, e)
	check(t, db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSource(&store.Source{AccountID: 42, PeerKey: "channel:1", Enabled: true})
	}))
	return New(db, s), m, path
}

func TestF06MixedGroupRestart(t *testing.T) {
	ctx := context.Background()
	s, m, path := setup(t)
	for i := range m.Messages["channel:1"] {
		m.Messages["channel:1"][i].MsgID += 1998
	}
	r := Request{SourceID: 1, Mode: "all"}
	p, e := s.PreviewScan(ctx, r)
	check(t, e)
	if p.Scanned != 4 || p.Matched != 3 || p.Bytes != 18<<20 || p.Skipped[ruleengine.SkipNotVideo] != 1 {
		t.Fatal(p)
	}
	rows, e := s.DB.Tasks("pending", 10)
	check(t, e)
	if len(rows) != 0 {
		t.Fatal(rows)
	}
	id, e := s.StartScan(ctx, r)
	check(t, e)
	check(t, s.Step(ctx, id))
	g, e := s.DB.Groups(1)
	check(t, e)
	if len(g) != 1 {
		t.Fatal(g)
	}
	check(t, s.PauseScan(ctx, id))
	check(t, s.DB.Close())
	db, e := store.Open(path)
	check(t, e)
	defer db.Close()
	s = New(db, s.Sessions)
	check(t, s.ResumeScan(ctx, id))
	check(t, s.Step(ctx, id))
	rows, e = db.Tasks("pending", 10)
	check(t, e)
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	for i, v := range rows {
		if v.PartIndex != int64(i+1) || v.PartTotal != 3 || v.Caption != "海边日记 #旅行" {
			t.Fatal(v)
		}
	}
	g, e = db.Groups(1)
	check(t, e)
	if len(g) != 0 {
		t.Fatal(g)
	}
}

func TestF07Pressure50000(t *testing.T) {
	ctx := context.Background()
	s, m, _ := setup(t)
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
	id, e := s.StartScan(ctx, Request{SourceID: 1, Mode: "all"})
	check(t, e)
	check(t, s.Step(ctx, id))
	check(t, s.Step(ctx, id))
	j, e := s.DB.ScanJob(id)
	check(t, e)
	if j.Status != "backpressure" || j.CursorMsgID != 2000 {
		t.Fatal(j)
	}
	rows, e := s.DB.Tasks("pending", 100)
	check(t, e)
	check(t, s.DB.Write(ctx, func(tx *store.Tx) error {
		for _, v := range rows {
			if e := tx.Cancel(v.Fence()); e != nil {
				return e
			}
		}
		return nil
	}))
	for range 24 {
		check(t, s.Step(ctx, id))
	}
	j, e = s.DB.ScanJob(id)
	check(t, e)
	if j.Status != "completed" || j.ScannedCount != 50000 || j.MatchedCount != 200 || SkipReasons(j)[ruleengine.SkipNotVideo] != 49800 {
		t.Fatal(j)
	}
}

func TestModes(t *testing.T) {
	s, m, _ := setup(t)
	defer s.DB.Close()
	for i := range m.Messages["channel:1"] {
		m.Messages["channel:1"][i].MsgID += int64(i * 2010)
	}
	for _, r := range []Request{{Mode: "msg_id_range", FromID: 2012, ToID: 4023}, {Mode: "date_range", FromDate: 1767225602, ToDate: 1767225603}, {Mode: "recent_n", Recent: 2}} {
		r.SourceID = 1
		p, e := s.PreviewScan(context.Background(), r)
		check(t, e)
		if p.Scanned != 2 || p.Matched != 2 {
			t.Fatal(r, p)
		}
	}
}
