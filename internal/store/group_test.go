package store

import (
	"errors"
	"testing"
)

func TestDownloadGroup(t *testing.T) {
	a, b := openTest(t), openTest(t)
	check(t, a.InitDownloadGroup())
	a.AddDownloadPeer(b)
	if a.GroupDedup() {
		t.Fatal("默认应独立下载")
	}
	check(t, a.SetGroupDedup(ctx, true))
	x, y := source(t, a, "a"), source(t, b, "b")
	ch := make(chan error, 2)
	submit := func(s *Store, v Task) { _, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: v}); ch <- err }
	go submit(a, x)
	go submit(b, y)
	one, two := <-ch, <-ch
	if one != nil {
		one, two = two, one
	}
	check(t, one)
	if !errors.Is(two, ErrDuplicate) {
		t.Fatalf("未拦截重复任务 %v", two)
	}
	check(t, a.SetGroupDedup(ctx, false))
	submit(a, x)
	submit(b, y)
	one, two = <-ch, <-ch
	if one != nil && two != nil {
		t.Fatal(one, two)
	}
}
