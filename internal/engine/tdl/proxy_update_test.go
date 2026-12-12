package tdl

import (
	"context"
	"net"
	"sync"
	"testing"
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
