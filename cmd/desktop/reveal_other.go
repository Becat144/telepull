//go:build !windows && !darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

// revealInFileManager 在 Linux 等桌面环境中通过 xdg-open 打开目标目录；
// 若系统未安装 xdg-open 则返回 ErrUnsupported。
func revealInFileManager(targetPath string) error {
	clean := filepath.Clean(targetPath)
	info, err := os.Stat(clean)
	if err != nil {
		return err
	}
	bin, err := exec.LookPath("xdg-open")
	if err != nil {
		return ErrUnsupported
	}
	target := clean
	if !info.IsDir() {
		target = filepath.Dir(clean)
	}
	cmd := exec.Command(bin, target)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
