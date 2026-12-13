package tdl

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func startLocalSOCKS5(t *testing.T, wantUser, wantPass string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleLocalSOCKS5(c, wantUser, wantPass)
		}
	}()
	return ln.Addr().String()
}

func handleLocalSOCKS5(c net.Conn, wantUser, wantPass string) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(c)
	head := make([]byte, 2)
	if _, err := io.ReadFull(r, head); err != nil || head[0] != 5 {
		return
	}
	methods := make([]byte, head[1])
	if _, err := io.ReadFull(r, methods); err != nil {
		return
	}
	if wantUser != "" {
		_, _ = c.Write([]byte{5, 2})
		authHead := make([]byte, 2)
		if _, err := io.ReadFull(r, authHead); err != nil {
			return
		}
		u := make([]byte, authHead[1])
		_, _ = io.ReadFull(r, u)
		pLen, err := r.ReadByte()
		if err != nil {
			return
		}
		p := make([]byte, pLen)
		_, _ = io.ReadFull(r, p)
		if string(u) != wantUser || string(p) != wantPass {
			_, _ = c.Write([]byte{1, 1})
			return
		}
		_, _ = c.Write([]byte{1, 0})
	} else {
		_, _ = c.Write([]byte{5, 0})
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(r, req); err != nil || req[0] != 5 || req[1] != 1 {
		return
	}
	var host string
	switch req[3] {
	case 1:
		ip := make([]byte, 4)
		_, _ = io.ReadFull(r, ip)
		host = net.IP(ip).String()
	case 3:
		l, _ := r.ReadByte()
		b := make([]byte, l)
		_, _ = io.ReadFull(r, b)
		host = string(b)
	case 4:
		ip := make([]byte, 16)
		_, _ = io.ReadFull(r, ip)
		host = net.IP(ip).String()
	default:
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(r, pb); err != nil {
		return
	}
	port := int(pb[0])<<8 | int(pb[1])
	up, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 3*time.Second)
	if err != nil {
		_, _ = c.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer up.Close()
	_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	_ = c.SetDeadline(time.Time{})
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, r); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
	<-done
}

func TestQuickAndSpeedTestOverSOCKS5(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 256<<10)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer ts.Close()

	oldProbe, oldSpeed, oldInsecure := telegramProbeURL, speedTestURLs, probeTLSInsecure
	telegramProbeURL = ts.URL + "/"
	speedTestURLs = []string{ts.URL + "/speed"}
	probeTLSInsecure = true
	t.Cleanup(func() {
		telegramProbeURL, speedTestURLs, probeTLSInsecure = oldProbe, oldSpeed, oldInsecure
	})

	addr := startLocalSOCKS5(t, "alice", "secret")
	bad := QuickTest(context.Background(), "socks5://alice:wrong@"+addr)
	if bad.ProxyOK || bad.DCOK || bad.Error == "" {
		t.Fatalf("错误凭据应失败: %+v", bad)
	}

	ok := QuickTest(context.Background(), "socks5://alice:secret@"+addr)
	if !ok.ProxyOK || !ok.DCOK || ok.RTTMS < 1 || ok.Error != "" {
		t.Fatalf("QuickTest 失败: %+v", ok)
	}

	sp := SpeedTest(context.Background(), "socks5://alice:secret@"+addr)
	if !sp.ProxyOK || !sp.DCOK || sp.Bytes != int64(len(payload)) || sp.SpeedBPS <= 0 || sp.RTTMS < 1 || sp.Error != "" {
		t.Fatalf("SpeedTest 失败: %+v", sp)
	}
}
