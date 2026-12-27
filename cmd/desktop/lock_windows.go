//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// tryLockFile 以 Windows 独占文件锁确保同一数据目录只运行一个桌面后端实例。
// 锁随进程句柄关闭自动释放，不主动删除锁文件以免两个进程锁住不同的文件。
func tryLockFile(f *os.File) error {
	return windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{},
	)
}
