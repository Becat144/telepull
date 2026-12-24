package tdl

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
)

func TestDirectConnection(t *testing.T) {
	a, _ := newFake(t, "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got, err := a.testDirect(context.Background(), "control", ln.Addr().String())
	if err != nil || !got.DCOK || !got.RPCOK || got.ProxyOK {
		t.Fatal(got, err)
	}
}

func TestConcurrentProxyUpdate(t *testing.T) {
	var a Adapter
	if err := a.SetProxy(sampleProxy); err != nil {
		t.Fatal(err)
	}
	if a.SetProxy("http://invalid") == nil || a.Proxy() != sampleProxy {
		t.Fatal("非法配置替换了旧代理")
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, p := range []string{"", sampleProxy} {
				if err := a.SetProxy(p); err != nil {
					t.Error(err)
				}
				if v := a.Proxy(); v != "" && v != sampleProxy {
					t.Error("代理读取异常")
				}
			}
		}()
	}
	wg.Wait()
}

type testProxyProvider struct {
	fn func(context.Context) (*proxy.Lease, error)
}

func (p testProxyProvider) Acquire(ctx context.Context) (*proxy.Lease, error) {
	return p.fn(ctx)
}

func TestProxyProviderFailClosedAndLeaseRelease(t *testing.T) {
	a, _ := newFake(t, "proxy")
	var acquireCalls atomic.Int32

	// 不可用时所有网络调用直接失败，Version 不调用 Acquire
	a.SetProxyProvider(testProxyProvider{fn: func(context.Context) (*proxy.Lease, error) {
		acquireCalls.Add(1)
		return nil, proxy.ErrProxyUnavailable
	}})
	if _, err := a.Version(context.Background()); err != nil {
		t.Fatalf("Version should not require proxy: %v", err)
	}
	if acquireCalls.Load() != 0 {
		t.Fatalf("Version called Acquire %d times", acquireCalls.Load())
	}
	if _, err := a.ProbeAuth(context.Background(), "control"); !errors.Is(err, proxy.ErrProxyUnavailable) {
		t.Fatalf("ProbeAuth expected ErrProxyUnavailable, got %v", err)
	}
	if _, err := a.ListDialogs(context.Background(), "control"); !errors.Is(err, proxy.ErrProxyUnavailable) {
		t.Fatalf("ListDialogs expected ErrProxyUnavailable, got %v", err)
	}
	if _, err := a.ExportMessages(context.Background(), "control", engine.ExportRequest{PeerKey: "channel:1", Last: 1}); !errors.Is(err, proxy.ErrProxyUnavailable) {
		t.Fatalf("ExportMessages expected ErrProxyUnavailable, got %v", err)
	}
	if _, err := a.StartLoginQR(context.Background(), "control", nil); !errors.Is(err, proxy.ErrProxyUnavailable) {
		t.Fatalf("StartLoginQR expected ErrProxyUnavailable, got %v", err)
	}

	// 可用时透传 Lease.URL 给 tdl 并确保释放
	var released atomic.Int32
	a.SetProxyProvider(testProxyProvider{fn: func(context.Context) (*proxy.Lease, error) {
		return &proxy.Lease{
			URL:     sampleProxy,
			Mode:    proxy.ModeBuiltin,
			Release: func() { released.Add(1) },
		}, nil
	}})
	if _, err := a.ListDialogs(context.Background(), "control"); err != nil {
		t.Fatalf("ListDialogs with leased proxy failed: %v", err)
	}
	if released.Load() != 1 {
		t.Fatalf("expected lease released once, got %d", released.Load())
	}
}
