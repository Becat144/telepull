//go:build !windows

package config

import "os"

// isReparsePoint 非 Windows 平台依赖 os.ModeSymlink 与 os.ModeIrregular 校验。
func isReparsePoint(_ string, _ os.FileInfo) (bool, error) {
	return false, nil
}
