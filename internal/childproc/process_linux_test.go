package childproc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// 通过独占文件锁验证强杀父进程后内核释放子进程资源，避免将僵尸 PID 误判为仍在工作。
func TestF15ParentSIGKILL(t *testing.T) {
	lock := os.Getenv("TG_TEST_LOCK")
	const run = "-test.run=^TestF15ParentSIGKILL$"
	switch os.Getenv("TG_TEST_ROLE") {
	case "child":
		f, err := os.OpenFile(lock, os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if unix.Getpgrp() != os.Getpid() {
			t.Fatal("进程组未隔离")
		}
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lock+".ready", nil, 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		return
	case "parent":
		cmd := exec.CommandContext(context.Background(), os.Args[0], run)
		cmd.Env = append(os.Environ(), "TG_TEST_ROLE=child")
		Configure(cmd)
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	lock = filepath.Join(t.TempDir(), "control")
	f, err := os.Create(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	parent := exec.Command(os.Args[0], run)
	parent.Env = append(os.Environ(), "TG_TEST_ROLE=parent", "TG_TEST_LOCK="+lock)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer parent.Process.Kill()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(lock + ".ready"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等待持锁超时")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != unix.EWOULDBLOCK {
		t.Fatalf("子进程未持锁 %v", err)
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := parent.Wait(); err == nil {
		t.Fatal("父进程意外正常退出")
	}
	deadline = time.Now().Add(3 * time.Second)
	for unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		if time.Now().After(deadline) {
			t.Fatal("强杀父进程后锁仍未释放")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 取消时须连同组内的后代进程一起退出。后代本身不设置 Pdeathsig，以隔离验证负 PGID 信号。
func TestF15CancelProcessGroup(t *testing.T) {
	const run = "-test.run=^TestF15CancelProcessGroup$"
	path := os.Getenv("TG_GROUP_LOCK")
	switch os.Getenv("TG_GROUP_ROLE") {
	case "leader":
		cmd := exec.Command(os.Args[0], run)
		cmd.Env = append(os.Environ(), "TG_GROUP_ROLE=worker")
		if e := cmd.Run(); e != nil {
			t.Fatal(e)
		}
		return
	case "worker":
		f, e := os.OpenFile(path, os.O_RDWR, 0600)
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		if e = unix.Flock(int(f.Fd()), unix.LOCK_EX); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(path+".ready", nil, 0600); e != nil {
			t.Fatal(e)
		}
		time.Sleep(15 * time.Second)
		return
	}
	path = filepath.Join(t.TempDir(), "lock")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], run)
	cmd.Env = append(os.Environ(), "TG_GROUP_LOCK="+path, "TG_GROUP_ROLE=leader")
	Configure(cmd)
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	for {
		if _, e = os.Stat(path + ".ready"); e == nil {
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != unix.EWOULDBLOCK {
		t.Fatal("后代未持锁")
	}
	cancel()
	if cmd.Wait() == nil {
		t.Fatal("未终止组长")
	}
	end := time.Now().Add(3 * time.Second)
	for unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		if time.Now().After(end) {
			t.Fatal("组内后代仍存活")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
