//go:build windows

package proxy

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func sendGracefulTerm(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	return cmd.Process.Signal(os.Interrupt)
}

func isGracefulTermUnsupported(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EWINDOWS)
}
