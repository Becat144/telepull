//go:build unix

package proxy

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
)

// sendGracefulTerm 向独立进程组发送 SIGTERM，优先让子进程优雅退出。
func sendGracefulTerm(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := unix.Kill(-cmd.Process.Pid, unix.SIGTERM)
	if err == unix.ESRCH {
		return os.ErrProcessDone
	}
	return err
}

func isGracefulTermUnsupported(err error) bool {
	return errors.Is(err, errors.ErrUnsupported)
}
