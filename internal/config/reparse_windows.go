//go:build windows

package config

import (
	"os"
	"syscall"
	"unsafe"
)

// isReparsePoint 使用 Win32 文件属性识别符号链接、Junction 等 NTFS 重解析点。
func isReparsePoint(path string, _ os.FileInfo) (bool, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true, err
	}
	var data syscall.Win32FileAttributeData
	if err := syscall.GetFileAttributesEx(p, syscall.GetFileExInfoStandard, (*byte)(unsafe.Pointer(&data))); err != nil {
		return true, err
	}
	return data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0, nil
}
