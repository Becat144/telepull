package tdl

import (
	"archive/zip"
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

func TestDesktopLimits(t *testing.T) {
	a, cfg := newFake(t, "")
	for _, name := range []string{"../bad", "/evil", "C:/bad", "tdata\\..\\evil", "link", "many", "ordinary"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(cfg.AllowedRoots[0], "upload.zip")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			z := zip.NewWriter(f)
			n := 1
			if name == "many" {
				n = 501
			}
			for i := 0; i < n; i++ {
				h := &zip.FileHeader{Name: name}
				if name == "many" {
					h.Name = fmt.Sprintf("tdata/file%d", i)
				}
				if name == "link" {
					h.SetMode(os.ModeSymlink | 0777)
				}
				if name == "ordinary" {
					h.Name = "tdata/key_datas"
				}
				w, err := z.CreateHeader(h)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = io.WriteString(w, "plain"); err != nil {
					t.Fatal(err)
				}
			}
			if err = z.Close(); err != nil {
				t.Fatal(err)
			}
			f.Close()
			dest := t.TempDir()
			_, err = a.stageDesktop(context.Background(), path, dest)
			if (err == nil) != (name == "ordinary") {
				t.Fatalf("导入校验异常 %v", err)
			}
		})
	}
	if _, err := a.ImportDesktopUnencrypted(context.Background(), "control", engine.DesktopImport{Path: cfg.AllowedRoots[0], Encrypted: true}, nil); err == nil {
		t.Fatal("接受加密导入")
	}
	outside := t.TempDir()
	if _, err := a.stageDesktop(context.Background(), outside, t.TempDir()); err == nil {
		t.Fatal("接受未授权目录")
	}
	if err := os.Symlink(outside, filepath.Join(cfg.AllowedRoots[0], "link")); err == nil {
		if _, err := a.stageDesktop(context.Background(), cfg.AllowedRoots[0], t.TempDir()); err == nil {
			t.Fatal("接受符号链接")
		}
	}
	path := filepath.Join(cfg.AllowedRoots[0], "too-big.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate((50 << 20) + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := a.stageDesktop(context.Background(), path, t.TempDir()); err == nil {
		t.Fatal("接受超大压缩包")
	}
}

func TestHTTPProxy(t *testing.T) {
	a, _ := newFake(t, "")
	for _, status := range []int{200, 401, 403, 407, 502} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" || r.Header.Get("Proxy-Authorization") != "Basic dTpw" || !strings.HasSuffix(r.Host, ":443") {
				t.Error("CONNECT 参数错误")
			}
			// Windows 上本地回环可快于时钟粒度，模拟一段可测量的往返时间。
			time.Sleep(20 * time.Millisecond)
			w.WriteHeader(status)
		}))
		defer ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		got, err := a.TestProxy(ctx, strings.Replace(ts.URL, "://", "://u:p@", 1), "control")
		cancel()
		if status == 200 && (err != nil || !got.ProxyOK || !got.DCOK || !got.RPCOK || got.RTT <= 0) || status != 200 && (err == nil || got.DCOK || got.RPCOK) || status/100 == 4 && got.ProxyOK || status == 502 && !got.ProxyOK {
			t.Fatal(status, got, err)
		}
	}
	for _, raw := range []string{"http://bad", "file:///tmp", "socks5://:0", "http://x:70000", "http://x:8080/foo", "http://u:private-value@:"} {
		if _, err := parseProxy(raw); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal("未拒绝或泄露无效代理")
		}
	}
}

func TestSOCKSProxy(t *testing.T) {
	a, _ := newFake(t, "unauthorized")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, e := ln.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(4 * time.Second))
		r := bufio.NewReader(c)
		b := make([]byte, 4)
		if _, e = io.ReadFull(r, b); e != nil || b[0] != 5 {
			return
		}
		c.Write([]byte{5, 2})
		b = make([]byte, 5)
		if _, e = io.ReadFull(r, b); e != nil || string(b) != "\x01\x01u\x01p" {
			return
		}
		c.Write([]byte{1, 0})
		if _, e = io.ReadFull(r, make([]byte, 10)); e != nil {
			return
		}
		c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := a.TestProxy(ctx, "socks5://u:p@"+ln.Addr().String(), "control")
	if err != nil || !got.ProxyOK || !got.DCOK || got.RPCOK {
		t.Fatal(got, err)
	}
}
