//go:build !linux && !darwin && !windows

package childproc

import (
	"os/exec"
	"time"
)

// Configure 其他平台保留 CommandContext 自带的单进程强制终止。
func Configure(cmd *exec.Cmd) { cmd.WaitDelay = 2 * time.Second }
