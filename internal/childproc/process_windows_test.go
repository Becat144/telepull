//go:build windows

package childproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestMain(m *testing.M) {
	switch os.Getenv("TG_TEST_TREE_ROLE") {
	case "grandchild":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "orphan_grand":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "orphan_child":
		pidFile := os.Getenv("TG_TEST_TREE_PID_FILE")
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		grand := exec.Command(exe)
		grand.Env = append(os.Environ(), "TG_TEST_TREE_ROLE=orphan_grand")
		if err := grand.Start(); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(pidFile, []byte(fmt.Sprintf("%d,%d", os.Getpid(), grand.Process.Pid)), 0600); err != nil {
			os.Exit(4)
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	case "orphan_parent":
		pidFile := os.Getenv("TG_TEST_TREE_PID_FILE")
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		child := exec.Command(exe)
		child.Env = append(os.Environ(), "TG_TEST_TREE_ROLE=orphan_child", "TG_TEST_TREE_PID_FILE="+pidFile)
		if err := child.Start(); err != nil {
			os.Exit(3)
		}
		for i := 0; i < 200; i++ {
			if _, err := os.Stat(pidFile); err == nil {
				os.Exit(0)
			}
			time.Sleep(25 * time.Millisecond)
		}
		os.Exit(4)
	case "child":
		pidFile := os.Getenv("TG_TEST_TREE_PID_FILE")
		exe, err := os.Executable()
		if err != nil {
			_ = os.WriteFile(pidFile+".err", []byte("exe:"+err.Error()), 0600)
			os.Exit(2)
		}
		grand := exec.CommandContext(context.Background(), exe)
		var cleanEnv []string
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(kv), "TG_TEST_TREE_ROLE=") {
				cleanEnv = append(cleanEnv, kv)
			}
		}
		grand.Env = append(cleanEnv, "TG_TEST_TREE_ROLE=grandchild")
		Configure(grand)
		if err := grand.Start(); err != nil {
			_ = os.WriteFile(pidFile+".err", []byte("start:"+err.Error()), 0600)
			os.Exit(3)
		}
		content := fmt.Sprintf("%d,%d", os.Getpid(), grand.Process.Pid)
		if err := os.WriteFile(pidFile, []byte(content), 0600); err != nil {
			_ = os.WriteFile(pidFile+".err", []byte("write:"+err.Error()), 0600)
			os.Exit(4)
		}
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestWindowsProcessTreeKillAndNoWindowFlags(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "pids.txt")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, exe)
	cmd.Env = append(os.Environ(),
		"TG_TEST_TREE_ROLE=child",
		"TG_TEST_TREE_PID_FILE="+pidFile,
	)
	Configure(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("未正确配置 HideWindow 与 CREATE_NO_WINDOW: %+v", cmd.SysProcAttr)
	}
	wait, err := Start(cmd)
	if err != nil {
		t.Fatalf("启动父测试子进程失败: %v", err)
	}

	var childPID, grandPID uint32
	deadline := time.Now().Add(5 * time.Second)
	for {
		if raw, err := os.ReadFile(pidFile); err == nil {
			parts := strings.Split(strings.TrimSpace(string(raw)), ",")
			if len(parts) == 2 {
				c, err1 := strconv.ParseUint(parts[0], 10, 32)
				g, err2 := strconv.ParseUint(parts[1], 10, 32)
				if err1 == nil && err2 == nil && c > 0 && g > 0 {
					childPID, grandPID = uint32(c), uint32(g)
					break
				}
			}
		}
		if time.Now().After(deadline) {
			cancel()
			_ = wait()
			t.Fatal("等待子孙进程写入 PID 超时")
		}
		time.Sleep(20 * time.Millisecond)
	}

	childHandle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, childPID)
	if err != nil {
		t.Fatalf("无法打开子进程句柄 (pid=%d): %v", childPID, err)
	}
	defer windows.CloseHandle(childHandle)

	grandHandle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, grandPID)
	if err != nil {
		t.Fatalf("无法打开孙进程句柄 (pid=%d): %v", grandPID, err)
	}
	defer windows.CloseHandle(grandHandle)

	cancel()
	_ = wait()

	for _, item := range []struct {
		name string
		pid  uint32
		h    windows.Handle
	}{
		{"child", childPID, childHandle},
		{"grandchild", grandPID, grandHandle},
	} {
		ev, err := windows.WaitForSingleObject(item.h, 3000)
		if err != nil || ev != windows.WAIT_OBJECT_0 {
			t.Fatalf("%s 进程 (pid=%d) 未被进程树终止回收: event=%v err=%v", item.name, item.pid, ev, err)
		}
	}
}

func TestWindowsProcessTreeKillFallbackWhenRootExited(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "orphan_pids.txt")
	parent := exec.Command(exe)
	parent.Env = append(os.Environ(),
		"TG_TEST_TREE_ROLE=orphan_parent",
		"TG_TEST_TREE_PID_FILE="+pidFile,
	)
	if err := parent.Run(); err != nil {
		t.Fatalf("启动退出型父进程失败: %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("子进程未写入 PID 文件: %v", err)
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), ",")
	if len(parts) != 2 {
		t.Fatalf("PID 文件格式异常: %q", raw)
	}
	childPID64, err1 := strconv.ParseUint(parts[0], 10, 32)
	grandPID64, err2 := strconv.ParseUint(parts[1], 10, 32)
	if err1 != nil || err2 != nil {
		t.Fatalf("PID 解析失败: %v %v", err1, err2)
	}
	childPID, grandPID := uint32(childPID64), uint32(grandPID64)

	open := func(pid uint32) windows.Handle {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			t.Fatalf("无法打开残留进程句柄 (pid=%d): %v", pid, err)
		}
		return h
	}
	childHandle := open(childPID)
	defer windows.CloseHandle(childHandle)
	grandHandle := open(grandPID)
	defer windows.CloseHandle(grandHandle)

	rootPID := uint32(parent.Process.Pid)
	if err := KillProcessTree(rootPID); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("根进程已退出时兜底清理返回异常错误: %v", err)
	}
	for _, item := range []struct {
		name string
		pid  uint32
		h    windows.Handle
	}{
		{"child", childPID, childHandle},
		{"grandchild", grandPID, grandHandle},
	} {
		ev, err := windows.WaitForSingleObject(item.h, 3000)
		if err != nil || ev != windows.WAIT_OBJECT_0 {
			t.Fatalf("根进程已退出后 %s (pid=%d) 未被兜底清理: event=%v err=%v", item.name, item.pid, ev, err)
		}
	}
}
