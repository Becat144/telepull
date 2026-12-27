// Package poller 将一次轮询限制为一次水位探测和至多一个有界窗口。
package poller

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Poller struct {
	DB            *store.Store
	Sessions      *engine.Sessions
	Rule          ruleengine.Rule
	GlobalRouting ruleengine.RoutingConfig
	AllowedRoots  []string
	Now           func() time.Time
	OnError       func(int64, error)
	ProxyReady    func() bool
	// OnSavedCommand 在收藏夹指令回执随水位事务提交后触发；Server 负责接线执行。
	OnSavedCommand func(cmd string, msgID int64)
	// 后台任务每次使用授权目录前都要复核当前快照，防止继续使用失效的路径。
	CurrentRoots func() []string
	mu           sync.Mutex
	lag          map[int64]int64
	cancel       context.CancelFunc
	done         chan struct{}
	wake         chan struct{}
}

func (p *Poller) allowedRoots() []string {
	if p.CurrentRoots != nil {
		return p.CurrentRoots()
	}
	return slices.Clone(p.AllowedRoots)
}

func New(db *store.Store, s *engine.Sessions) *Poller {
	return &Poller{DB: db, Sessions: s, Rule: ruleengine.DefaultRule(), GlobalRouting: ruleengine.DefaultRoutingConfig(), Now: time.Now, lag: make(map[int64]int64), wake: make(chan struct{}, 1)}
}

// ActualPollLagSec 在上次实际延迟和本轮已超时秒数中取较大值，下载阻塞时仍能看到延迟增长。
func (p *Poller) ActualPollLagSec(id int64) int64 {
	p.mu.Lock()
	lag := p.lag[id]
	p.mu.Unlock()
	if a, e := p.DB.Source(id); e == nil && a.LastPolledAt != nil {
		return max(lag, p.Now().Unix()-*a.LastPolledAt-a.PollIntervalSec)
	}
	return lag
}

func Latest(ctx context.Context, s *engine.Sessions, k engine.Kind, a store.Source) (int64, error) {
	if s.UserID() != a.AccountID {
		return 0, engine.ErrAccountMismatch
	}
	r, e := s.Export(ctx, k, engine.ExportRequest{PeerKey: a.PeerKey, ChatArg: a.TDLChatArg, Last: 1})
	if e != nil || len(r.Messages) == 0 {
		return 0, e
	}
	if len(r.Messages) != 1 || r.Messages[0].MsgID < 1 {
		return 0, errors.New("水位响应无效")
	}
	return r.Messages[0].MsgID, nil
}

func Window(ctx context.Context, s *engine.Sessions, k engine.Kind, a store.Source, lo, hi int64) ([]engine.Message, error) {
	if s.UserID() != a.AccountID {
		return nil, engine.ErrAccountMismatch
	}
	if lo < 1 || lo > hi || hi-lo >= 2000 {
		return nil, errors.New("导出窗口超出范围")
	}
	r, e := s.Export(ctx, k, engine.ExportRequest{PeerKey: a.PeerKey, ChatArg: a.TDLChatArg, FromID: lo, ToID: hi})
	if e != nil {
		return nil, e
	}
	for _, m := range r.Messages {
		if m.MsgID < lo || m.MsgID > hi {
			return nil, errors.New("导出消息越界")
		}
	}
	return r.Messages, nil
}

func (p *Poller) TriggerNow(ctx context.Context, id int64) error {
	return p.poll(ctx, id, engine.Interactive)
}

func (p *Poller) poll(ctx context.Context, id int64, k engine.Kind) error {
	a, e := p.DB.Source(id)
	if e != nil {
		return e
	}
	latest, e := Latest(ctx, p.Sessions, k, a)
	if e != nil {
		return e
	}
	var msgs []engine.Message
	end := latest
	if a.WatermarkInitialized && latest > a.LastSeenMsgID {
		end = min(latest, a.LastSeenMsgID+2000)
		msgs, e = Window(ctx, p.Sessions, k, a, a.LastSeenMsgID+1, end)
		if e != nil {
			return e
		}
	}
	now := p.Now().Unix()
	var pending []SavedCommand
	e = p.DB.Write(ctx, func(tx *store.Tx) error {
		cur, e := tx.Source(id)
		if e != nil {
			return e
		}
		if cur.PeerKey != a.PeerKey || cur.AccountID != a.AccountID || !cur.Enabled {
			return store.ErrStale
		}
		if cur.WatermarkInitialized != a.WatermarkInitialized || cur.LastSeenMsgID != a.LastSeenMsgID {
			// 并发轮询已提交整个窗口，无须重复处理消息或回退水位。
			if cur.WatermarkInitialized && cur.LastSeenMsgID >= end {
				return nil
			}
			return store.ErrStale
		}
		r, e := p.Rule.WithOverrides([]byte(cur.FilterRulesJSON))
		if e != nil {
			return e
		}
		m := Merge{Source: cur, Rule: r, GlobalRouting: p.GlobalRouting, AllowedRoots: p.allowedRoots(), RealtimePoll: k == engine.Poll}
		if e = m.Apply(tx, msgs, false, now); e != nil {
			return e
		}
		pending = m.DrainCommands()
		if end < latest {
			return tx.CatchUp(id, end)
		}
		return tx.PollAt(id, end, now)
	})
	if e == nil && len(pending) > 0 {
		if hook := p.savedCommandHook(); hook != nil {
			go func() {
				for _, c := range pending {
					hook(c.Cmd, c.MsgID)
				}
			}()
		}
	}
	if e == nil && end < latest {
		p.ReloadSources()
	}
	if e == nil && a.LastPolledAt != nil {
		p.mu.Lock()
		p.lag[id] = max(0, now-*a.LastPolledAt-a.PollIntervalSec)
		p.mu.Unlock()
	}
	return e
}

// savedCommandHook 优先使用显式回调，其次取 Server 按 Store 登记的执行器。
func (p *Poller) savedCommandHook() func(string, int64) {
	if p.OnSavedCommand != nil {
		return p.OnSavedCommand
	}
	return store.SavedCommandHook(p.DB)
}

func (p *Poller) ReloadSources() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Poller) Stop() {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	p.mu.Lock()
	if p.done == done {
		p.cancel, p.done = nil, nil
	}
	p.mu.Unlock()
}

func (p *Poller) Start(parent context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel = cancel
	done := make(chan struct{})
	p.done = done
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			if p.ProxyReady != nil && !p.ProxyReady() {
				select {
				case <-ctx.Done():
					return
				case <-p.wake:
				case <-tick.C:
				}
				continue
			}
			sources, e := p.DB.Sources()
			if e != nil && p.OnError != nil {
				p.OnError(0, e)
			}
			for _, a := range sources {
				if !a.Enabled || ctx.Err() != nil {
					continue
				}
				// 手动轮询也需要完成本轮剩余窗口，避免中途刷新被切开的合集。
				catchingUp := a.WatermarkInitialized && a.LastPolledAt == nil
				if catchingUp || a.AutoWatch && (a.LastPolledAt == nil || p.Now().Unix()-*a.LastPolledAt >= a.PollIntervalSec) {
					e = p.poll(ctx, a.ID, engine.Poll)
				} else if a.LastPolledAt != nil {
					e = p.flushExpired(ctx, a)
				} else {
					continue
				}
				if e != nil && p.OnError != nil {
					p.OnError(a.ID, e)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-tick.C:
			}
		}
	}()
}

func (p *Poller) flushExpired(ctx context.Context, a store.Source) error {
	m := Merge{Source: a, GlobalRouting: p.GlobalRouting, AllowedRoots: p.allowedRoots()}
	now := p.Now().Unix()
	groups, e := p.DB.Groups(a.ID)
	if e != nil {
		return e
	}
	for _, g := range groups {
		if g.Origin == m.Origin() && now-g.LastSeenAt >= 15 {
			m.Rule, e = p.Rule.WithOverrides([]byte(a.FilterRulesJSON))
			if e != nil {
				return e
			}
			return p.DB.Write(ctx, func(tx *store.Tx) error { return m.Apply(tx, nil, false, now) })
		}
	}
	return nil
}
