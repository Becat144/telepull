package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"golang.org/x/sys/unix"
)

func probeProcessGroup(ctx context.Context) (string, error) {
	for _, sig := range []unix.Signal{unix.SIGINT, unix.SIGTERM, unix.SIGKILL} {
		if err := signalGroup(ctx, sig); err != nil {
			return "", fmt.Errorf("信号 %d 进程组回收失败 %w", sig, err)
		}
	}
	return "SIGINT、SIGTERM、SIGKILL 下隔离进程组的组长和子进程均已退出", nil
}

// 让后代继承写端。只等组长退出会漏掉孤儿进程，读端收到 EOF 才能证明两者均已释放写端。
func signalGroup(ctx context.Context, sig unix.Signal) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	// 使用前台子进程，避免 shell 对异步任务默认忽略 SIGINT。
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `/bin/sh -c 'printf x; sleep 10'; exit $?`)
	cmd.Stdout = w
	childproc.Configure(cmd)
	err = cmd.Start()
	w.Close()
	if err != nil {
		return err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	deadline, _ := ctx.Deadline()
	if err = r.SetReadDeadline(deadline); err != nil {
		return err
	}
	var b [1]byte
	if _, err = io.ReadFull(r, b[:]); err != nil {
		return err
	}
	if sig == unix.SIGKILL {
		cancel()
	} else if err = unix.Kill(-cmd.Process.Pid, sig); err != nil {
		return err
	}
	if _, err = r.Read(b[:]); !errors.Is(err, io.EOF) || time.Now().After(deadline) {
		return errors.New("组内子进程未及时释放管道")
	}
	return nil
}
