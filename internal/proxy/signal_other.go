//go:build !unix && !windows

package proxy

import (
	"errors"
	"os"
	"os/exec"
)

// sendGracefulTerm 在非 Unix 平台尝试发送中断信号（失败后由调用方超时 cancel 强制结束）。
func sendGracefulTerm(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	return cmd.Process.Signal(os.Interrupt)
}

func isGracefulTermUnsupported(err error) bool {
	return errors.Is(err, errors.ErrUnsupported)
}
