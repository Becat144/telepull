package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

type Kind int

const (
	Interactive Kind = iota
	Login
	Poll
	Scan
	Download
)

type FloodWaitError struct{ Wait time.Duration }

func (e *FloodWaitError) Error() string { return fmt.Sprintf("FLOOD_WAIT %s", e.Wait) }

type waiter struct {
	kind  Kind
	ready chan error
}

// Scheduler 的零值可直接使用。每个命名空间只运行一个调用，排队不占用调用本身的超时预算。
type Scheduler struct {
	mu       sync.Mutex
	queue    []*waiter
	busy     bool
	burst    int
	lastPoll bool
	lastBulk Kind
	until    time.Time
}

func (s *Scheduler) BackoffUntil() time.Time { s.mu.Lock(); defer s.mu.Unlock(); return s.until }

func (s *Scheduler) dispatch() {
	if s.busy || len(s.queue) == 0 {
		return
	}
	if wait := time.Until(s.until); wait > 0 {
		for _, w := range s.queue {
			w.ready <- &FloodWaitError{Wait: wait}
		}
		s.queue = nil
		return
	}
	high, poll, bulk := -1, -1, -1
	for i, w := range s.queue {
		switch w.kind {
		case Interactive, Login:
			if high < 0 {
				high = i
			}
		case Poll:
			if poll < 0 {
				poll = i
			}
		default:
			if bulk < 0 || s.queue[bulk].kind == s.lastBulk && w.kind != s.lastBulk {
				bulk = i
			}
		}
	}
	i := high
	switch {
	case high >= 0 && (s.burst < 2 || poll < 0 && bulk < 0):
		s.burst++
	case poll >= 0 && (!s.lastPoll || bulk < 0):
		i = poll
		s.burst = 0
		s.lastPoll = true
	default:
		i = bulk
		s.burst = 0
		s.lastPoll = false
		s.lastBulk = s.queue[i].kind
	}
	w := s.queue[i]
	s.queue = slices.Delete(s.queue, i, i+1)
	s.busy = true
	w.ready <- nil
}

func (s *Scheduler) Do(ctx context.Context, k Kind, fn func(context.Context) error) (err error) {
	if k < Interactive || k > Download {
		return errors.New("调度类型无效")
	}
	w := &waiter{k, make(chan error, 1)}
	s.mu.Lock()
	s.queue = append(s.queue, w)
	s.dispatch()
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		s.mu.Lock()
		if i := slices.Index(s.queue, w); i >= 0 {
			s.queue = slices.Delete(s.queue, i, i+1)
		} else if <-w.ready == nil {
			s.busy = false
			s.dispatch()
		}
		s.mu.Unlock()
		return ctx.Err()
	case err = <-w.ready:
		if err != nil {
			return err
		}
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		var flood *FloodWaitError
		if errors.As(err, &flood) {
			s.until = time.Now().Add(flood.Wait)
		}
		s.busy = false
		s.dispatch()
	}()
	if k != Download {
		d := [...]time.Duration{60, 180, 120, 120}[k] * time.Second
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return fn(ctx)
}

// Sessions 仅在两个独立会话都已上线且属于同一账号时分离下载槽位。
type Sessions struct {
	api               TelegramEngine
	control, download *Scheduler
	downloadNS        string
	userID            int64
	account           AccountInfo
}

func NewSessions(ctx context.Context, api TelegramEngine, dual bool) (*Sessions, error) {
	c := new(Scheduler)
	s := &Sessions{api: api, control: c, download: c, downloadNS: "control"}
	names := []string{"control"}
	if dual {
		names = append(names, "download")
	}
	for _, ns := range names {
		err := c.Do(ctx, Interactive, func(ctx context.Context) error {
			a, e := api.ProbeAuth(ctx, ns)
			if e != nil {
				return e
			}
			if !a.Online || a.UserID <= 0 {
				return ErrOffline
			}
			if s.userID != 0 && a.UserID != s.userID {
				return ErrAccountMismatch
			}
			s.userID = a.UserID
			if ns == "control" {
				s.account = a
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if dual {
		s.download = new(Scheduler)
		s.downloadNS = "download"
	}
	return s, nil
}

func (s *Sessions) DownloadNamespace() string { return s.downloadNS }

func (s *Sessions) UserID() int64 { return s.userID }

func (s *Sessions) Account() AccountInfo { return s.account }

func (s *Sessions) BackoffUntil() time.Time {
	t := s.control.BackoffUntil()
	if d := s.download.BackoffUntil(); d.After(t) {
		return d
	}
	return t
}

func (s *Sessions) Control(ctx context.Context, k Kind, fn func(context.Context, TelegramEngine, string) error) error {
	return s.control.Do(ctx, k, func(ctx context.Context) error { return fn(ctx, s.api, "control") })
}

func (s *Sessions) Export(ctx context.Context, k Kind, r ExportRequest) (v ExportResult, err error) {
	err = s.Control(ctx, k, func(c context.Context, api TelegramEngine, ns string) error {
		var e error
		v, e = api.ExportMessages(c, ns, r)
		return e
	})
	return
}

func (s *Sessions) DownloadBatch(ctx context.Context, r DownloadBatchRequest, progress func(TaskProgress)) (v DownloadBatchResult, err error) {
	for _, item := range r.Items {
		if item.Task.AccountID != s.userID {
			return v, ErrAccountMismatch
		}
	}
	err = s.download.Do(ctx, Download, func(c context.Context) error {
		var e error
		v, e = s.api.DownloadBatch(c, s.downloadNS, r, progress)
		return e
	})
	return
}

// StartLogin 返回交互句柄后仍持有该会话的槽位，直至登录进程结束。
func (s *Scheduler) StartLogin(ctx context.Context, start func(context.Context) (LoginSession, error)) (LoginSession, error) {
	ready := make(chan LoginSession, 1)
	done := make(chan error, 1)
	go func() {
		done <- s.Do(ctx, Login, func(ctx context.Context) error {
			session, e := start(ctx)
			if e != nil {
				return e
			}
			ready <- session
			return session.Wait()
		})
	}()
	select {
	case session := <-ready:
		return session, nil
	case e := <-done:
		select {
		case session := <-ready:
			return session, nil
		default:
			return nil, e
		}
	}
}
