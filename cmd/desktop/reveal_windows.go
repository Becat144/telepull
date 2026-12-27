//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// revealInFileManager 在 Windows 资源管理器中定位文件；目标为目录时直接打开该目录。
func revealInFileManager(targetPath string) error {
	clean := filepath.Clean(targetPath)
	info, err := os.Stat(clean)
	if err != nil {
		return err
	}
	args := []string{clean}
	if !info.IsDir() {
		// 等价于 explorer.exe /select,<cleanPath>，拆分参数可兼容含空格的路径。
		args = []string{"/select,", clean}
	}
	cmd := exec.Command("explorer.exe", args...)
	// 隐藏控制台窗口，避免调用资源管理器时闪现黑色控制台。
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	// 资源管理器可能立即以非零退出码结束，异步回收进程句柄即可。
	go func() { _ = cmd.Wait() }()
	return nil
}
