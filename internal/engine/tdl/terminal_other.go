//go:build !linux

package tdl

import (
	"io"
	"os"
	"os/exec"
)

const enter = "\n"

func allocated(info os.FileInfo) int64 { return info.Size() }

func runInteractive(cmd *exec.Cmd, s *loginSession, _ io.Writer) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	s.mu.Lock()
	s.stdin = in
	s.mu.Unlock()
	return cmd.Run()
}
