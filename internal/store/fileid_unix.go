//go:build !windows

package store

import (
	"errors"
	"os"
	"syscall"
)

// FileIdentity 提取跨平台文件身份 (device, inode, mtimeNs) 与硬链接数。
// 用于资产索引、硬链接去重与物理空间估算；符号链接本身不被跟随。
type FileIdentity struct {
	Device  int64
	Inode   int64
	MtimeNS int64
	Nlink   uint64
}

// IdentifyFile 以 Lstat 读取文件身份，调用方需自行确认是常规文件。
func IdentifyFile(path string) (FileIdentity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return FileIdentity{}, err
	}
	return IdentityFromInfo(info)
}

// IdentityFromInfo 从已获取的 FileInfo 提取身份，供打开后复核复用。
func IdentityFromInfo(info os.FileInfo) (FileIdentity, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return FileIdentity{}, errors.New("当前平台无法读取文件身份")
	}
	return FileIdentity{
		Device:  int64(st.Dev),
		Inode:   int64(st.Ino),
		MtimeNS: info.ModTime().UnixNano(),
		Nlink:   uint64(st.Nlink),
	}, nil
}
