package bwlimit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func serveTCP(t *testing.T, handler func(net.Conn)) (string, *atomic.Int64) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	var mu sync.Mutex
	conns := make(map[net.Conn]struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			mu.Lock()
			conns[conn] = struct{}{}
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				handler(conn)
				mu.Lock()
				delete(conns, conn)
				mu.Unlock()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for conn := range conns {
			_ = conn.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return ln.Addr().String(), &accepted
}

func openSOCKS(proxyURL, target string) (net.Conn, error) {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, err
	}
	conn, err := net.DialTimeout("tcp", u.Host, time.Second)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = conn.Close()
		}
	}()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = conn.Write([]byte{5, 1, 2})
	var response [2]byte
	if err == nil {
		_, err = io.ReadFull(conn, response[:])
	}
	if err != nil || response != [2]byte{5, 2} {
		return nil, fmt.Errorf("认证协商失败: %v %v", response, err)
	}
	username := u.User.Username()
	password, _ := u.User.Password()
	auth := append([]byte{1, byte(len(username))}, username...)
	auth = append(auth, byte(len(password)))
	auth = append(auth, password...)
	if _, err := conn.Write(auth); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(conn, response[:]); err != nil || response != [2]byte{1, 0} {
		return nil, fmt.Errorf("认证失败: %v %v", response, err)
	}
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, err
	}
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	request = append(request, byte(port>>8), byte(port))
	if _, err = conn.Write(request); err != nil {
		return nil, err
	}
	var header [4]byte
	if _, err = io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	if header[0] != 5 || header[1] != 0 || header[2] != 0 {
		return nil, fmt.Errorf("连接失败: %v", header)
	}
	var length int
	switch header[3] {
	case 1:
		length = 4
	case 4:
		length = 16
	case 3:
		var n [1]byte
		if _, err = io.ReadFull(conn, n[:]); err != nil {
			return nil, err
		}
		length = int(n[0])
	default:
		return nil, fmt.Errorf("无效地址类型: %d", header[3])
	}
	if _, err = io.ReadFull(conn, make([]byte, length+2)); err != nil {
		return nil, err
	}
	ok = true
	return conn, nil
}

func startTestForwarder(t *testing.T, coord *Coordinator, upstream string, onWait func(time.Duration)) *Forwarder {
	t.Helper()
	f, err := StartForwarder(coord, "A", upstream, onWait)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestForwarderDirectAuthenticationAndHalfClose(t *testing.T) {
	target, accepted := serveTCP(t, func(conn net.Conn) {
		data, _ := io.ReadAll(conn)
		_, _ = conn.Write(data)
	})
	f := startTestForwarder(t, NewCoordinator(nil), "", nil)
	u, err := url.Parse(f.ProxyURL())
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "socks5" || u.Hostname() != "127.0.0.1" || u.Port() == "0" {
		t.Fatalf("不安全的监听地址: %s", u.Redacted())
	}
	password, _ := u.User.Password()
	for _, credential := range []string{u.User.Username(), password} {
		if raw, err := hex.DecodeString(credential); err != nil || len(raw) != 16 {
			t.Fatal("凭据不是 16 字节随机十六进制")
		}
	}
	other := startTestForwarder(t, NewCoordinator(nil), "", nil)
	otherURL, _ := url.Parse(other.ProxyURL())
	if otherURL.User.String() == u.User.String() {
		t.Fatal("不同实例重复使用凭据")
	}
	for _, credentials := range []*url.Userinfo{url.UserPassword("wrong", password), url.UserPassword(u.User.Username(), "wrong")} {
		bad := *u
		bad.User = credentials
		if conn, err := openSOCKS(bad.String(), target); err == nil {
			_ = conn.Close()
			t.Fatal("错误凭据通过认证")
		}
	}
	anonymous, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	_ = anonymous.SetDeadline(time.Now().Add(time.Second))
	_, _ = anonymous.Write([]byte{5, 1, 0})
	var rejected [2]byte
	_, err = io.ReadFull(anonymous, rejected[:])
	_ = anonymous.Close()
	if err != nil || rejected != [2]byte{5, 255} {
		t.Fatalf("匿名认证没有被拒绝: %v %v", rejected, err)
	}
	if accepted.Load() != 0 {
		t.Fatal("未认证连接访问了目标")
	}
	conn, err := openSOCKS(f.ProxyURL(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if f.ActiveConns() < 1 {
		t.Fatal("活动连接计数缺失")
	}
	_, _ = conn.Write([]byte("half-close payload"))
	_ = conn.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "half-close payload" {
		t.Fatalf("半关闭后的下行数据丢失: %q %v", got, err)
	}
}

func TestSOCKSChainingAndFailClosed(t *testing.T) {
	target, accepted := serveTCP(t, func(conn net.Conn) { _, _ = io.Copy(conn, conn) })
	upstream := startTestForwarder(t, NewCoordinator(nil), "", nil)
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			u, _ := url.Parse(upstream.ProxyURL())
			u.Scheme = scheme
			f := startTestForwarder(t, NewCoordinator(nil), u.String(), nil)
			conn, err := openSOCKS(f.ProxyURL(), target)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, _ = conn.Write([]byte("through upstream"))
			got := make([]byte, len("through upstream"))
			if _, err = io.ReadFull(conn, got); err != nil || string(got) != "through upstream" {
				t.Fatalf("代理链传输失败: %q %v", got, err)
			}
			if upstream.ActiveConns() < 1 {
				t.Fatal("没有经过上游代理")
			}
		})
	}
	upstreamURL := upstream.ProxyURL()
	if err := upstream.Close(); err != nil {
		t.Fatal(err)
	}
	before := accepted.Load()
	f := startTestForwarder(t, NewCoordinator(nil), upstreamURL, nil)
	if conn, err := openSOCKS(f.ProxyURL(), target); err == nil {
		_ = conn.Close()
		t.Fatal("已关闭代理仍然连接成功")
	}
	if accepted.Load() != before {
		t.Fatal("上游关闭后绕过代理直连目标")
	}
}

func TestHTTPConnectBasicAuthAndBufferedData(t *testing.T) {
	for _, status := range []int{200, 407, 502} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			target, accepted := serveTCP(t, func(conn net.Conn) {})
			seen := make(chan *http.Request, 1)
			proxy, _ := serveTCP(t, func(conn net.Conn) {
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				seen <- req
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d test\r\n\r\nfirst-tunnel-bytes", status)
			})
			f := startTestForwarder(t, NewCoordinator(nil), "http://name:secret@"+proxy, nil)
			conn, err := openSOCKS(f.ProxyURL(), target)
			if status == 200 {
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				got, err := io.ReadAll(conn)
				if err != nil || string(got) != "first-tunnel-bytes" {
					t.Fatalf("CONNECT 缓冲区丢失数据: %q %v", got, err)
				}
			} else if err == nil {
				_ = conn.Close()
				t.Fatal("HTTP 拒绝后未关闭代理链")
			}
			select {
			case req := <-seen:
				wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("name:secret"))
				if req.Method != "CONNECT" || req.Host != target || req.Header.Get("Proxy-Authorization") != wantAuth {
					t.Fatalf("CONNECT 请求错误: %s %s", req.Method, req.Host)
				}
			case <-time.After(time.Second):
				t.Fatal("未经过 HTTP 代理")
			}
			if accepted.Load() != 0 {
				t.Fatal("绕过 HTTP 代理直连目标")
			}
		})
	}
}

func TestUnsupportedUpstreamRejected(t *testing.T) {
	for _, upstream := range []string{"https://127.0.0.1:1", "ftp://127.0.0.1:1", "127.0.0.1:1080", "socks5://", "http://127.0.0.1:bad", "socks5://u:p@127.0.0.1:0"} {
		if f, err := StartForwarder(NewCoordinator(nil), "A", upstream, nil); err == nil {
			_ = f.Close()
			t.Fatalf("无效上游未立即拒绝: %q", upstream)
		} else if strings.Contains(err.Error(), "u:p@") {
			t.Fatal("错误泄露代理密码")
		}
	}
	if f, err := StartForwarder(nil, "A", "", nil); err == nil {
		_ = f.Close()
		t.Fatal("缺少协调器时不应静默绕过限速")
	}
}

func TestCloseCancelsThrottleAndReleasesPort(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 128*1024)
	target, _ := serveTCP(t, func(conn net.Conn) { _, _ = conn.Write(payload) })
	coord := NewCoordinator(NewBucket(1))
	throttled := make(chan time.Duration, 4)
	f := startTestForwarder(t, coord, "", func(waited time.Duration) {
		select {
		case throttled <- waited:
		default:
		}
	})
	conn, err := openSOCKS(f.ProxyURL(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.ReadFull(conn, make([]byte, 32768)); err != nil {
		t.Fatal(err)
	}
	select {
	case waited := <-throttled:
		if waited <= 0 {
			t.Fatal("未记录主动限速时间")
		}
	case <-time.After(time.Second):
		t.Fatal("长时间限速未及时通知看门狗")
	}
	u, _ := url.Parse(f.ProxyURL())
	done := make(chan error, 1)
	go func() { done <- f.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close 未取消阻塞的令牌等待")
	}
	if f.ActiveConns() != 0 {
		t.Fatal("关闭后仍有活动连接")
	}
	ln, err := net.Listen("tcp4", u.Host)
	if err != nil {
		t.Fatalf("监听端口未释放: %v", err)
	}
	_ = ln.Close()
	if err := f.Close(); err != nil {
		t.Fatalf("重复关闭失败: %v", err)
	}
}

func TestDynamicRateDuringForwarding(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	payload := bytes.Repeat([]byte("x"), 16*1024)
	target, _ := serveTCP(t, func(conn net.Conn) {
		_, _ = conn.Write(payload)
		<-release
		_, _ = conn.Write(bytes.Repeat(payload, 3))
	})
	coord := NewCoordinator(NewBucket(1024 * 1024))
	f := startTestForwarder(t, coord, "", nil)
	conn, err := openSOCKS(f.ProxyURL(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.ReadFull(conn, make([]byte, len(payload))); err != nil {
		t.Fatal(err)
	}
	coord.GlobalBucket.SetRate(1)
	releaseOnce.Do(func() { close(release) })
	if _, err := io.ReadFull(conn, make([]byte, 32768)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(70 * time.Millisecond))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("动态缩容未限制后续流量: n=%d err=%v", n, err)
	} else if networkErr, ok := err.(net.Error); !ok || !networkErr.Timeout() {
		t.Fatalf("应阻塞而非中断连接: %v", err)
	}
	coord.GlobalBucket.SetRate(0)
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	got, err := io.ReadAll(conn)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("更新不限速后无法续传: len=%d err=%v", len(got), err)
	}
}

func TestSOCKSUpstreamWireProtocol(t *testing.T) {
	for _, authenticated := range []bool{false, true} {
		t.Run(strconv.FormatBool(authenticated), func(t *testing.T) {
			seen := make(chan error, 1)
			proxy, _ := serveTCP(t, func(conn net.Conn) {
				var greeting [3]byte
				if _, err := io.ReadFull(conn, greeting[:]); err != nil {
					seen <- err
					return
				}
				method := byte(0)
				if authenticated {
					method = 2
				}
				if greeting != [3]byte{5, 1, method} {
					seen <- fmt.Errorf("协商错误: %v", greeting)
					return
				}
				_, _ = conn.Write([]byte{5, method})
				if authenticated {
					want := []byte{1, 4, 'u', 's', 'e', 'r', 4, 'p', 'a', 's', 's'}
					got := make([]byte, len(want))
					if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
						seen <- errors.New("上游 RFC1929 认证错误")
						return
					}
					_, _ = conn.Write([]byte{1, 0})
				}
				domain := "unresolvable.invalid"
				want := append([]byte{5, 1, 0, 3, byte(len(domain))}, domain...)
				want = append(want, 1, 187)
				got := make([]byte, len(want))
				if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
					seen <- errors.New("未将域名原样交给上游解析")
					return
				}
				reply := []byte{5, 0, 0, 3, 4, 'b', 'i', 'n', 'd', 0, 0}
				if authenticated {
					reply = append([]byte{5, 0, 0, 4}, make([]byte, 18)...)
				}
				_, _ = conn.Write(append(reply, []byte("proxy payload")...))
				seen <- nil
			})
			proxyURL := "socks5h://" + proxy
			if authenticated {
				proxyURL = "socks5://user:pass@" + proxy
			}
			f := startTestForwarder(t, NewCoordinator(nil), proxyURL, nil)
			conn, err := openSOCKS(f.ProxyURL(), "unresolvable.invalid:443")
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			got, err := io.ReadAll(conn)
			if err != nil || string(got) != "proxy payload" {
				t.Fatalf("代理响应错误: %q %v", got, err)
			}
			if err := <-seen; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSOCKSUpstreamRefusesAndDropsFailClosed(t *testing.T) {
	for _, mode := range []string{"drop", "method", "auth", "connect"} {
		t.Run(mode, func(t *testing.T) {
			target, accepted := serveTCP(t, func(net.Conn) {})
			proxy, _ := serveTCP(t, func(conn net.Conn) {
				if mode == "drop" {
					return
				}
				if _, err := io.ReadFull(conn, make([]byte, 3)); err != nil {
					return
				}
				if mode == "method" {
					_, _ = conn.Write([]byte{5, 255})
					return
				}
				if mode == "auth" {
					_, _ = conn.Write([]byte{5, 2})
					if _, err := io.ReadFull(conn, make([]byte, 7)); err != nil {
						return
					}
					_, _ = conn.Write([]byte{1, 1})
					return
				}
				_, _ = conn.Write([]byte{5, 0})
				if _, err := io.ReadFull(conn, make([]byte, 10)); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
			})
			proxyURL := "socks5://" + proxy
			if mode == "auth" {
				proxyURL = "socks5://ab:cd@" + proxy
			}
			f := startTestForwarder(t, NewCoordinator(nil), proxyURL, nil)
			if conn, err := openSOCKS(f.ProxyURL(), target); err == nil {
				_ = conn.Close()
				t.Fatal("上游错误后未关闭连接")
			}
			if accepted.Load() != 0 {
				t.Fatal("上游错误后直连了目标")
			}
		})
	}
}

func TestCloseCancelsIncompleteHandshakes(t *testing.T) {
	for _, scheme := range []string{"client", "socks5", "http"} {
		t.Run(scheme, func(t *testing.T) {
			seen := make(chan struct{}, 1)
			upstreamURL := ""
			if scheme != "client" {
				proxy, _ := serveTCP(t, func(conn net.Conn) {
					if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
						return
					}
					seen <- struct{}{}
					_, _ = io.Copy(io.Discard, conn)
				})
				upstreamURL = scheme + "://" + proxy
			}
			f := startTestForwarder(t, NewCoordinator(nil), upstreamURL, nil)
			result := make(chan error, 1)
			if scheme == "client" {
				u, _ := url.Parse(f.ProxyURL())
				conn, err := net.Dial("tcp", u.Host)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				_, _ = conn.Write([]byte{5, 1, 2})
				if _, err := io.ReadFull(conn, make([]byte, 2)); err != nil {
					t.Fatal(err)
				}
			} else {
				go func() {
					conn, err := openSOCKS(f.ProxyURL(), "unresolvable.invalid:443")
					if conn != nil {
						_ = conn.Close()
					}
					result <- err
				}()
				select {
				case <-seen:
				case <-time.After(time.Second):
					t.Fatal("上游握手没有开始")
				}
			}
			closed := make(chan error, 1)
			go func() { closed <- f.Close() }()
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("关闭未中断握手")
			}
			if scheme != "client" {
				if err := <-result; err == nil {
					t.Fatal("已关闭握手返回成功")
				}
			}
			if f.ActiveConns() != 0 {
				t.Fatal("关闭后仍有握手连接")
			}
		})
	}
}

func TestWaitDurationMatchesThrottleCallbacks(t *testing.T) {
	coord := NewCoordinator(NewBucket(1))
	if _, err := coord.Wait(context.Background(), "A", 32768); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Millisecond)
	defer cancel()
	var callbacks time.Duration
	start := time.Now()
	waited, err := coord.wait(ctx, "A", 1, func(d time.Duration) { callbacks += d })
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || waited != callbacks || waited < 40*time.Millisecond || waited > elapsed {
		t.Fatalf("等待计时不准确: waited=%v callbacks=%v elapsed=%v err=%v", waited, callbacks, elapsed, err)
	}
}

func TestAccountQueueDoesNotStarveLargeChunks(t *testing.T) {
	coord := NewCoordinator(nil)
	coord.AccountBucket("A").SetRate(32768)
	if _, err := coord.Wait(context.Background(), "A", 32768); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := coord.wait(ctx, "A", 16384, func(time.Duration) {
			select {
			case waiting <- struct{}{}:
			default:
			}
		})
		done <- err
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-waiting:
	case <-time.After(time.Second):
		t.Fatal("大请求未进入等待队列")
	}
	smallCtx, smallCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer smallCancel()
	if _, err := coord.Wait(smallCtx, "A", 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("小请求插队会导致大请求饥饿: %v", err)
	}
}

func TestCoordinatorGlobalAndAccountCaps(t *testing.T) {
	const globalRate = 192 * 1024
	const accountRate = 64 * 1024
	coord := NewCoordinator(NewBucket(globalRate))
	coord.AccountBucket("A").SetRate(accountRate)
	coord.AccountBucket("B").SetRate(160 * 1024)
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	var counts [2]atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for i, account := range []string{"A", "B"} {
		wg.Add(1)
		go func(i int, account string) {
			defer wg.Done()
			for {
				if _, err := coord.Wait(ctx, account, 4096); err != nil {
					return
				}
				counts[i].Add(4096)
			}
		}(i, account)
	}
	wg.Wait()
	elapsed := time.Since(start).Seconds()
	a, b := counts[0].Load(), counts[1].Load()
	if a+b > int64(globalRate*(elapsed+1))+4096 {
		t.Fatalf("全局超额: A=%d B=%d elapsed=%f", a, b, elapsed)
	}
	if a > int64(accountRate*(elapsed+1))+4096 || b > int64(160*1024*(elapsed+1))+4096 {
		t.Fatalf("账号超额: A=%d B=%d", a, b)
	}
	if a < accountRate/2 || b < accountRate/2 {
		t.Fatalf("账号饥饿: A=%d B=%d", a, b)
	}
}

func TestShrinkClampsBurstImmediately(t *testing.T) {
	for _, accountOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "global", true: "account"}[accountOnly], func(t *testing.T) {
			coord := NewCoordinator(NewBucket(0))
			bucket := coord.GlobalBucket
			if accountOnly {
				bucket = coord.AccountBucket("A")
			}
			bucket.SetRate(1024 * 1024)
			if _, err := coord.Wait(context.Background(), "A", 16*1024); err != nil {
				t.Fatal(err)
			}
			bucket.SetRate(1)
			if _, err := coord.Wait(context.Background(), "A", 32768); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
			defer cancel()
			waited, err := coord.Wait(ctx, "A", 1)
			if !errors.Is(err, context.DeadlineExceeded) || waited < 40*time.Millisecond {
				t.Fatalf("缩容未裁掉令牌: waited=%v err=%v", waited, err)
			}
		})
	}
}

func TestWaitCancellationAndUnlimited(t *testing.T) {
	coord := NewCoordinator(NewBucket(0))
	if waited, err := coord.Wait(context.Background(), "A", 1024*1024); err != nil || waited != 0 {
		t.Fatalf("不限速不应睡眠: %v %v", waited, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := coord.Wait(ctx, "A", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的请求获得令牌: %v", err)
	}
	if _, err := coord.Wait(context.Background(), "A", -1); err == nil {
		t.Fatal("负数字节数应被拒绝")
	}
}

func TestRateChangeWakesBlockedWait(t *testing.T) {
	coord := NewCoordinator(NewBucket(1))
	if _, err := coord.Wait(context.Background(), "A", 32768); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := coord.Wait(ctx, "A", 16384)
		done <- err
	}()
	time.AfterFunc(30*time.Millisecond, func() { coord.GlobalBucket.SetRate(0) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("改为不限速后未唤醒")
	}
}

func TestBlockedAccountDoesNotReserveGlobalTokens(t *testing.T) {
	coord := NewCoordinator(NewBucket(32768))
	coord.AccountBucket("A").SetRate(1)
	if _, err := coord.Wait(context.Background(), "A", 32768); err != nil {
		t.Fatal(err)
	}
	coord.GlobalBucket.SetRate(0)
	coord.GlobalBucket.SetRate(32768)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		_, err := coord.Wait(ctx, "A", 16384)
		done <- err
	}()
	<-started
	bctx, bcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer bcancel()
	if waited, err := coord.Wait(bctx, "B", 32768); err != nil || waited != 0 {
		t.Fatalf("阻塞的账号占用了全局预算: %v %v", waited, err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
