// Package scanner 以持久化游标为边界，每次 Step 只占用一个导出时间片。
package scanner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Scanner struct {
	DB            *store.Store
	Sessions      *engine.Sessions
	Rule          ruleengine.Rule
	GlobalRouting ruleengine.RoutingConfig
	AllowedRoots  []string
	High, Low     int
	// 后台任务每次使用授权目录前都要复核当前快照，防止继续使用失效的路径。
	CurrentRoots func() []string
}

func New(db *store.Store, s *engine.Sessions) *Scanner {
	return &Scanner{
		DB:            db,
		Sessions:      s,
		Rule:          ruleengine.DefaultRule(),
		GlobalRouting: ruleengine.DefaultRoutingConfig(),
		High:          200,
		Low:           100,
	}
}

func (s *Scanner) allowedRoots() []string {
	if s.CurrentRoots != nil {
		return s.CurrentRoots()
	}
	return slices.Clone(s.AllowedRoots)
}

type Request struct {
	SourceID                               int64
	Mode                                   string
	FromID, ToID, FromDate, ToDate, Recent int64
	PreviewFromID, PreviewUpperBound       int64
}

type snapshot struct {
	Request
	Rule    ruleengine.Rule
	Skipped map[ruleengine.SkipReason]int64
}

// SkipReasons 从和扫描游标同一事务提交的快照读取累计分布，旧作业可能没有统计。
func SkipReasons(j store.ScanJob) map[ruleengine.SkipReason]int64 {
	var p snapshot
	if json.Unmarshal([]byte(j.ParamsJSON), &p) != nil || p.Skipped == nil {
		return map[ruleengine.SkipReason]int64{}
	}
	return p.Skipped
}

type Preview struct {
	poller.Stats
	FromID          int64
	UpperBoundMsgID int64
	Sampled         bool
	Rule            ruleengine.Rule
}

const maxPreviewSpan = 10000

func (s *Scanner) prepare(ctx context.Context, r Request) (snapshot, store.Source, error) {
	a, e := s.DB.Source(r.SourceID)
	if e != nil {
		return snapshot{}, a, e
	}
	if a.Deleted {
		return snapshot{}, a, errors.New("请先重新添加该订阅源")
	}
	rule, e := s.Rule.WithOverrides([]byte(a.FilterRulesJSON))
	if e != nil {
		return snapshot{}, a, e
	}
	if r.PreviewFromID >= 1 && r.PreviewUpperBound >= r.PreviewFromID {
		r.FromID = r.PreviewFromID
		r.ToID = r.PreviewUpperBound
		return snapshot{Request: r, Rule: rule}, a, nil
	}
	latest, e := poller.Latest(ctx, s.Sessions, engine.Scan, a)
	if e != nil {
		return snapshot{}, a, e
	}
	switch r.Mode {
	case "msg_id_range":
		if r.FromID < 1 || r.ToID < r.FromID {
			return snapshot{}, a, errors.New("消息区间无效")
		}
		r.ToID = min(r.ToID, latest)
	case "date_range", "all", "recent_n":
		r.FromID, r.ToID = 1, latest
		if r.Mode == "date_range" && r.ToDate < r.FromDate {
			return snapshot{}, a, errors.New("日期区间无效")
		}
		if r.Mode == "recent_n" {
			if r.Recent <= 0 {
				return snapshot{}, a, errors.New("最近消息数必须为正数")
			}
			// 从固定上界向前按原始消息条数定位，已删除的消息不占名额。
			left := r.Recent
			for hi := latest; hi > 0; hi -= 2000 {
				msgs, e := poller.Window(ctx, s.Sessions, engine.Scan, a, max(1, hi-1999), hi)
				if e != nil {
					return snapshot{}, a, e
				}
				if int64(len(msgs)) >= left {
					slices.SortFunc(msgs, func(a, b engine.Message) int { return cmp.Compare(b.MsgID, a.MsgID) })
					r.FromID = msgs[left-1].MsgID
					break
				}
				left -= int64(len(msgs))
			}
		}
	default:
		return snapshot{}, a, errors.New("扫描模式无效")
	}
	return snapshot{Request: r, Rule: rule}, a, nil
}

func (s *Scanner) StartScan(ctx context.Context, r Request) (int64, error) {
	p, _, e := s.prepare(ctx, r)
	if e != nil {
		return 0, e
	}
	b, e := json.Marshal(p)
	if e != nil {
		return 0, e
	}
	j := store.ScanJob{SourceID: r.SourceID, Mode: r.Mode, ParamsJSON: string(b), UpperBoundMsgID: p.ToID, CursorMsgID: p.FromID - 1, Status: "running"}
	if p.ToID < p.FromID {
		j.Status = "completed"
	}
	e = s.DB.Write(ctx, func(tx *store.Tx) error {
		a, err := tx.Source(r.SourceID)
		if err != nil {
			return err
		}
		if a.Deleted {
			return store.ErrStale
		}
		return tx.SaveScanJob(&j)
	})
	return j.ID, e
}

func (s *Scanner) window(ctx context.Context, a store.Source, p snapshot, after int64) ([]engine.Message, int64, error) {
	hi := min(after+2000, p.ToID)
	msgs, e := poller.Window(ctx, s.Sessions, engine.Scan, a, after+1, hi)
	if e == nil && p.Mode == "date_range" {
		msgs = slices.DeleteFunc(msgs, func(m engine.Message) bool { return m.Date < p.FromDate || m.Date > p.ToDate })
	}
	return msgs, hi, e
}

func (s *Scanner) PreviewScan(ctx context.Context, r Request) (Preview, error) {
	p, a, e := s.prepare(ctx, r)
	if e != nil {
		return Preview{}, e
	}
	startID := p.FromID
	sampled := false
	if p.ToID >= p.FromID && p.ToID-p.FromID+1 > maxPreviewSpan {
		startID = p.ToID - maxPreviewSpan + 1
		sampled = true
	}
	m := poller.Merge{Rule: p.Rule, Source: a, GlobalRouting: s.GlobalRouting, AllowedRoots: s.allowedRoots(), JobID: -1}
	for cursor := startID - 1; cursor < p.ToID; {
		msgs, hi, e := s.window(ctx, a, p, cursor)
		if e != nil {
			return Preview{}, e
		}
		if e = m.Apply(nil, msgs, hi == p.ToID, 0); e != nil {
			return Preview{}, e
		}
		cursor = hi
	}
	return Preview{Stats: m.Stats, FromID: p.FromID, UpperBoundMsgID: p.ToID, Sampled: sampled, Rule: p.Rule}, nil
}

// DetailScan 按冻结上界遍历全部窗口收集明细（#07），不做 10,000 条采样截断，也不写库。
// visit 返回 false 时提前停止；ctx 取消时返回 ctx.Err()。
func (s *Scanner) DetailScan(ctx context.Context, r Request, excluded map[int64]bool, visit func(poller.CollectItem) bool) (Preview, error) {
	p, a, e := s.prepare(ctx, r)
	if e != nil {
		return Preview{}, e
	}
	m := poller.Merge{Rule: p.Rule, Source: a, GlobalRouting: s.GlobalRouting, AllowedRoots: s.allowedRoots(), JobID: -1, Excluded: excluded}
	m.TemplateHits = func(raw ruleengine.RawMessage) int64 {
		day := time.Unix(raw.Date, 0).UTC().Format("2006-01-02")
		n, err := s.DB.AdTemplateHits7d(a.AccountID, a.ID, day, ruleengine.AdTemplateHash(raw.Caption))
		if err != nil {
			return 0
		}
		return n
	}
	stopped := false
	m.Collect = func(item poller.CollectItem) {
		if !stopped && !visit(item) {
			stopped = true
		}
	}
	for cursor := p.FromID - 1; cursor < p.ToID && !stopped; {
		if e := ctx.Err(); e != nil {
			return Preview{}, e
		}
		msgs, hi, e := s.window(ctx, a, p, cursor)
		if e != nil {
			return Preview{}, e
		}
		if e = m.Apply(nil, msgs, hi == p.ToID, 0); e != nil {
			return Preview{}, e
		}
		cursor = hi
	}
	return Preview{Stats: m.Stats, FromID: p.FromID, UpperBoundMsgID: p.ToID, Rule: p.Rule}, nil
}

func (s *Scanner) change(ctx context.Context, id int64, to string) error {
	return s.DB.Write(ctx, func(tx *store.Tx) error {
		j, e := tx.ScanJob(id)
		if e != nil {
			return e
		}
		if j.Status == "completed" || j.Status == "cancelled" || to == "running" && j.Status != "paused" {
			return store.ErrStale
		}
		if to == "cancelled" {
			gs, e := tx.Groups(j.SourceID)
			if e != nil {
				return e
			}
			m := poller.Merge{JobID: id}
			for _, g := range gs {
				if g.Origin == m.Origin() {
					if e = tx.DeleteGroup(g.ID); e != nil {
						return e
					}
				}
			}
		}
		j.Status = to
		if to == "running" {
			j.ErrorMsg = ""
		}
		if to == "running" {
			j.ErrorMsg = ""
		}
		return tx.SaveScanJob(&j)
	})
}

func (s *Scanner) PauseScan(c context.Context, id int64) error { return s.change(c, id, "paused") }

func (s *Scanner) ResumeScan(c context.Context, id int64) error { return s.change(c, id, "running") }

func (s *Scanner) CancelScan(c context.Context, id int64) error { return s.change(c, id, "cancelled") }

func (s *Scanner) Step(ctx context.Context, id int64) error {
	j, e := s.DB.ScanJob(id)
	if e != nil {
		return e
	}
	if j.Status != "running" && j.Status != "backpressure" {
		return nil
	}
	if s.Low < 0 || s.High <= s.Low {
		return errors.New("队列水位无效")
	}
	count, e := s.DB.PendingCount()
	if e != nil {
		return e
	}
	if count >= s.High || j.Status == "backpressure" && count > s.Low {
		if j.Status == "backpressure" {
			return nil
		}
		return s.DB.Write(ctx, func(tx *store.Tx) error {
			cur, e := tx.ScanJob(id)
			if e != nil {
				return e
			}
			if cur.Status != "running" {
				return store.ErrStale
			}
			cur.Status = "backpressure"
			return tx.SaveScanJob(&cur)
		})
	}
	var p snapshot
	if e = json.Unmarshal([]byte(j.ParamsJSON), &p); e != nil {
		return e
	}
	a, e := s.DB.Source(j.SourceID)
	if e != nil {
		return e
	}
	msgs, hi, e := s.window(ctx, a, p, j.CursorMsgID)
	if e != nil {
		return e
	}
	return s.DB.Write(ctx, func(tx *store.Tx) error {
		cur, e := tx.ScanJob(id)
		if e != nil {
			return e
		}
		if cur.Status != j.Status || cur.CursorMsgID != j.CursorMsgID {
			return store.ErrStale
		}
		m := poller.Merge{Source: a, Rule: p.Rule, GlobalRouting: s.GlobalRouting, AllowedRoots: s.allowedRoots(), JobID: id}
		end := hi == j.UpperBoundMsgID
		if e = m.Apply(tx, msgs, end, time.Now().Unix()); e != nil {
			return e
		}
		j.CursorMsgID = hi
		j.Status = "running"
		if end {
			j.Status = "completed"
		}
		j.ScannedCount += m.Stats.Scanned
		j.MatchedCount += m.Stats.Matched
		if p.Skipped == nil {
			p.Skipped = make(map[ruleengine.SkipReason]int64)
		}
		for reason, n := range m.Stats.Skipped {
			j.SkippedCount += n
			p.Skipped[reason] += n
		}
		b, e := json.Marshal(p)
		if e != nil {
			return e
		}
		j.ParamsJSON = string(b)
		return tx.SaveScanJob(&j)
	})
}

// Run 可以在重启后使用已有作业 ID 继续，背压等待期间不占用会话。
func (s *Scanner) Run(ctx context.Context, id int64) error {
	for {
		if e := s.Step(ctx, id); e != nil {
			var flood *engine.FloodWaitError
			if errors.As(e, &flood) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(flood.Wait):
					continue
				}
			}
			return e
		}
		j, e := s.DB.ScanJob(id)
		if e != nil {
			return e
		}
		switch j.Status {
		case "running":
			continue
		case "backpressure":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		default:
			return nil
		}
	}
}
