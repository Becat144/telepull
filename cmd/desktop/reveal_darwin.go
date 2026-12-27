//go:build darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

// revealInFileManager 调用 macOS Finder 定位文件；目标为目录时直接打开该目录。
func revealInFileManager(targetPath string) error {
	clean := filepath.Clean(targetPath)
	info, err := os.Stat(clean)
	if err != nil {
		return err
	}
	args := []string{clean}
	if !info.IsDir() {
		args = []string{"-R", clean}
	}
	return exec.Command("/usr/bin/open", args...).Run()
}
