//go:build windows

package store

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// FileIdentity 提取跨平台文件身份 (device, inode, mtimeNs) 与硬链接数。
// Windows 使用卷序列号与文件索引模拟 (device, inode)。
type FileIdentity struct {
	Device  int64
	Inode   int64
	MtimeNS int64
	Nlink   uint64
}

// IdentifyFile 打开文件读取身份；共享读写删除，避免与播放或写入冲突。
func IdentifyFile(path string) (FileIdentity, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return FileIdentity{}, err
	}
	h, err := windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return FileIdentity{}, err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return FileIdentity{}, err
	}
	return FileIdentity{
		Device:  int64(info.VolumeSerialNumber),
		Inode:   int64(info.FileIndexHigh)<<32 | int64(info.FileIndexLow),
		MtimeNS: filetimeToUnixNano(info.LastWriteTime),
		Nlink:   uint64(info.NumberOfLinks),
	}, nil
}

// IdentityFromInfo 在 Windows 上无法从 FileInfo 直接取索引，退回重新打开。
func IdentityFromInfo(info os.FileInfo) (FileIdentity, error) {
	if info == nil {
		return FileIdentity{}, errors.New("文件信息为空")
	}
	return FileIdentity{MtimeNS: info.ModTime().UnixNano()}, errors.New("Windows 需要按路径读取文件身份")
}

func filetimeToUnixNano(ft windows.Filetime) int64 {
	// FILETIME 为 1601 起的 100ns 计数，先减纪元差再换算纳秒避免溢出。
	const epochOffset100ns = int64(116444736000000000)
	v := int64(ft.HighDateTime)<<32 | int64(ft.LowDateTime)
	return (v - epochOffset100ns) * 100
}
