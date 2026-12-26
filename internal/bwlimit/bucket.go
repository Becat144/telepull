package bwlimit

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

const chunkSize = 16 * 1024
const maxSleep = 100 * time.Millisecond

type Bucket struct {
	mu      sync.Mutex
	rate    int64
	tokens  float64
	updated time.Time
	changed chan struct{}
}

func NewBucket(bps int64) *Bucket {
	b := &Bucket{}
	b.SetRate(bps)
	return b
}

func burst(rate int64) float64 {
	return float64(max(rate, 32768))
}

func (b *Bucket) refill(now time.Time) {
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	if b.rate > 0 && !b.updated.IsZero() {
		b.tokens = math.Min(burst(b.rate), b.tokens+now.Sub(b.updated).Seconds()*float64(b.rate))
	}
	b.updated = now
}

func (b *Bucket) SetRate(bps int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(time.Now())
	bps = max(bps, 0)
	if b.rate == 0 && bps > 0 {
		b.tokens = burst(bps)
	} else {
		b.tokens = math.Min(b.tokens, burst(bps))
	}
	b.rate = bps
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *Bucket) Rate() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rate
}

func (b *Bucket) delay(n int) time.Duration {
	if b.rate == 0 || b.tokens >= float64(n) {
		return 0
	}
	return time.Duration(math.Ceil((float64(n) - b.tokens) / float64(b.rate) * float64(time.Second)))
}

type tokenRequest struct {
	ctx            context.Context
	account        *Bucket
	n              int
	done           chan struct{}
	finished       bool
	err            error
	delay          time.Duration
	globalChanged  <-chan struct{}
	accountChanged <-chan struct{}
}

type Coordinator struct {
	// 构造后不要替换指针；动态调整使用 GlobalBucket.SetRate。
	GlobalBucket *Bucket
	mu           sync.Mutex
	accounts     map[string]*Bucket
	queue        []*tokenRequest
}

func NewCoordinator(global *Bucket) *Coordinator {
	if global == nil {
		global = NewBucket(0)
	}
	return &Coordinator{GlobalBucket: global, accounts: make(map[string]*Bucket)}
}

// AccountBucket 返回稳定的账号桶；调用方将账号与时段的非零最小上限写入此桶。
func (c *Coordinator) AccountBucket(accountID string) *Bucket {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.GlobalBucket == nil {
		c.GlobalBucket = NewBucket(0)
	}
	if c.accounts == nil {
		c.accounts = make(map[string]*Bucket)
	}
	if c.accounts[accountID] == nil {
		c.accounts[accountID] = NewBucket(0)
	}
	return c.accounts[accountID]
}

func (c *Coordinator) dispatch() {
	pending := c.queue[:0]
	globalBlocked := false
	accountBlocked := make(map[*Bucket]bool)
	for _, r := range c.queue {
		if err := r.ctx.Err(); err != nil {
			r.err, r.finished = err, true
			close(r.done)
			continue
		}
		g, a := c.GlobalBucket, r.account
		g.mu.Lock()
		a.mu.Lock()
		now := time.Now()
		g.refill(now)
		a.refill(now)
		gd, ad := g.delay(r.n), a.delay(r.n)
		r.delay = min(max(gd, ad), maxSleep)
		r.globalChanged, r.accountChanged = g.changed, a.changed
		if !globalBlocked && !accountBlocked[a] && gd == 0 && ad == 0 {
			if g.rate > 0 {
				g.tokens -= float64(r.n)
			}
			if a.rate > 0 {
				a.tokens -= float64(r.n)
			}
			r.finished = true
			close(r.done)
		} else {
			// 账号不足时允许其他账号前进，但不允许小请求抢走排头所需的全局预算。
			if !accountBlocked[a] && ad == 0 && gd > 0 {
				globalBlocked = true
			}
			accountBlocked[a] = true
			if r.delay == 0 {
				r.delay = maxSleep
			}
			pending = append(pending, r)
		}
		a.mu.Unlock()
		g.mu.Unlock()
	}
	clear(c.queue[len(pending):])
	c.queue = pending
}

// Wait 返回实际限速等待时间，不包含调用方的网络读写或处理时间。
func (c *Coordinator) Wait(ctx context.Context, accountID string, n int) (time.Duration, error) {
	return c.wait(ctx, accountID, n, nil)
}

func (c *Coordinator) wait(ctx context.Context, accountID string, n int, onWait func(time.Duration)) (time.Duration, error) {
	if n < 0 {
		return 0, errors.New("bwlimit: byte count must not be negative")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	account := c.AccountBucket(accountID)
	var waited time.Duration
	for n > 0 {
		size := min(n, chunkSize)
		r := &tokenRequest{ctx: ctx, account: account, n: size, done: make(chan struct{})}
		c.mu.Lock()
		c.queue = append(c.queue, r)
		for {
			c.dispatch()
			if r.finished {
				c.mu.Unlock()
				if r.err != nil {
					return waited, r.err
				}
				break
			}
			delay, gc, ac := r.delay, r.globalChanged, r.accountChanged
			c.mu.Unlock()
			start := time.Now()
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
			case <-r.done:
			case <-gc:
			case <-ac:
			case <-timer.C:
			}
			timer.Stop()
			slept := time.Since(start)
			waited += slept
			if onWait != nil {
				onWait(slept)
			}
			c.mu.Lock()
		}
		n -= size
	}
	return waited, nil
}
