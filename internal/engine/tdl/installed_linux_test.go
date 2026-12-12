//go:build linux

package tdl

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"golang.org/x/sys/unix"
)

// 可选的真实 tdl 进程测试。代理只接收本机握手，不进行转发，也不需要 Telegram 凭据。
func TestF15InstalledBoltLock(t *testing.T) {
	bin := os.Getenv("TG_TEST_TDL_BIN")
	if bin == "" {
		return
	}
	if root := os.Getenv("TG_TEST_BOLT_HOME"); root != "" {
		a, e := New(config.Config{PkgVar: root, TDLBin: bin}, os.Getenv("TG_TEST_LOOPBACK_PROXY"))
		if e != nil {
			t.Fatal(e)
		}
		login, e := a.StartLoginCode(context.Background(), "control", nil)
		if e != nil {
			t.Fatal(e)
		}
		t.Fatal(login.Wait())
	}
	root := t.TempDir()
	for round := range 2 {
		ln, e := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if e != nil {
			t.Fatal(e)
		}
		defer ln.Close()

		p := exec.Command(os.Args[0], "-test.run=^TestF15InstalledBoltLock$")
		p.Env = append(os.Environ(), "TG_TEST_BOLT_HOME="+root, "TG_TEST_LOOPBACK_PROXY=socks5://"+ln.Addr().String())
		p.Stdout = os.Stdout
		p.Stderr = os.Stderr
		if e = p.Start(); e != nil {
			t.Fatal(e)
		}
		defer p.Process.Kill()
		ln.SetDeadline(time.Now().Add(8 * time.Second))
		c, e := ln.AcceptTCP()
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		var hello [1]byte
		if _, e = c.Read(hello[:]); e != nil || hello[0] != 5 {
			t.Fatal("未接收到 SOCKS5 握手", e)
		}
		f, e := os.OpenFile(filepath.Join(root, "tdl_home", "control", "data", "control"), os.O_RDWR, 0)
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != unix.EWOULDBLOCK {
			t.Fatalf("第 %d 次启动未观察到真实 BoltDB 锁", round+1)
		}
		if e = p.Process.Kill(); e != nil {
			t.Fatal(e)
		}
		if p.Wait() == nil {
			t.Fatal("控制进程未被强杀")
		}
		end := time.Now().Add(3 * time.Second)
		for unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
			if time.Now().After(end) {
				t.Fatal("真实 tdl 持锁未释放")
			}
			time.Sleep(10 * time.Millisecond)
		}
		f.Close()
		c.Close()
		ln.Close()
	}
}
