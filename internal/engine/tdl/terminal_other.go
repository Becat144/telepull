//go:build !linux && !darwin && !windows

package tdl

import (
	"context"
	"io"
	"os"
	"os/exec"
)

const defaultEnter = "\n"

func allocated(info os.FileInfo) int64 { return info.Size() }

func runInteractive(_ context.Context, cmd *exec.Cmd, s *loginSession, _ io.Writer) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	s.mu.Lock()
	s.enter = defaultEnter
	s.stdin = in
	s.mu.Unlock()
	return cmd.Run()
}
