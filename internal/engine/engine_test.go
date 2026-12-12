package engine

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestPeer(t *testing.T) {
	for _, k := range []string{"saved", "user", "chat", "channel"} {
		p := FormatPeerKey(k, 42)
		typ, id, e := ParsePeerKey(p)
		if e != nil || typ != k || id != 42 {
			t.Fatal(p, e)
		}
	}
	for _, p := range []string{"channel:0", "chat:-1", "saved:01", "user:+1", "x:7"} {
		if _, _, e := ParsePeerKey(p); e == nil {
			t.Fatal(p)
		}
	}
}

func TestF07Fairness(t *testing.T) {
	var s Scheduler
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	release := make(chan struct{})
	go s.Do(ctx, Download, func(context.Context) error { close(started); <-release; return nil })
	<-started
	out := make(chan Kind, 9)
	for i, k := range []Kind{Scan, Scan, Download, Download, Interactive, Interactive, Interactive, Poll, Poll} {
		go s.Do(ctx, k, func(context.Context) error { out <- k; return nil })
		for {
			s.mu.Lock()
			n := len(s.queue)
			s.mu.Unlock()
			if n == i+1 {
				break
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			runtime.Gosched()
		}
	}
	close(release)
	var got []Kind
	for range 9 {
		select {
		case k := <-out:
			got = append(got, k)
		case <-ctx.Done():
			t.Fatal(got)
		}
	}
	if !slices.Equal(got, []Kind{Interactive, Interactive, Poll, Interactive, Scan, Poll, Download, Scan, Download}) {
		t.Fatal(got)
	}
}

func TestFloodReleasesSlot(t *testing.T) {
	var s Scheduler
	var flood *FloodWaitError
	err := s.Do(context.Background(), Scan, func(context.Context) error { return &FloodWaitError{Wait: time.Minute} })
	if !errors.As(err, &flood) || s.BackoffUntil().Before(time.Now()) {
		t.Fatal(err)
	}
	if err = s.Do(context.Background(), Poll, func(context.Context) error { t.Fatal("退避期间执行"); return nil }); !errors.As(err, &flood) {
		t.Fatal(err)
	}
}

func TestTierTimeoutsAndLoginSlot(t *testing.T) {
	var s Scheduler
	for k, sec := range map[Kind]int{Login: 180, Interactive: 60, Scan: 120, Poll: 120, Download: 0} {
		if err := s.Do(context.Background(), k, func(c context.Context) error {
			end, ok := c.Deadline()
			if sec == 0 && ok || sec != 0 && (!ok || time.Until(end) > time.Duration(sec)*time.Second || time.Until(end) < time.Duration(sec-1)*time.Second) {
				t.Fatalf("超时设置异常 %v %v", k, end)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ch := make(chan struct{})
	sess, e := s.StartLogin(ctx, func(context.Context) (LoginSession, error) { return loginStub{ch}, nil })
	if e != nil {
		t.Fatal(e)
	}
	short, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	if err := s.Do(short, Scan, func(context.Context) error { t.Fatal("提前释放登录槽位"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	sess.Cancel()
	if err := sess.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := s.Do(ctx, Poll, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

type loginStub struct{ done chan struct{} }

func (s loginStub) Send(string) error { return nil }

func (s loginStub) Cancel() { close(s.done) }

func (s loginStub) Wait() error { <-s.done; return nil }
