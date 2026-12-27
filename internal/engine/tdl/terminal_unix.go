//go:build linux || darwin

package tdl

import (
	"context"
	"io"
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

const defaultEnter = "\r"

func allocated(info os.FileInfo) int64 { return info.Sys().(*syscall.Stat_t).Blocks * 512 }

func runInteractive(_ context.Context, cmd *exec.Cmd, s *loginSession, out io.Writer) error {
	// 直接配置从端，保留 childproc 的 Setpgid（及 Linux Pdeathsig），不使用会设置 Setsid 的 pty.Start。
	master, slave, err := pty.Open()
	if err != nil {
		return err
	}
	defer master.Close()
	defer slave.Close()
	if err = pty.Setsize(master, &pty.Winsize{Rows: 48, Cols: 160}); err != nil {
		return err
	}
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	s.mu.Lock()
	s.enter = defaultEnter
	s.stdin = master
	s.mu.Unlock()
	if err = cmd.Start(); err != nil {
		return err
	}
	slave.Close()
	_, _ = io.Copy(out, master)
	return cmd.Wait()
}
