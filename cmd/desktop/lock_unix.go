//go:build !windows

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// tryLockFile 以 POSIX flock 确保同一数据目录只运行一个桌面后端实例。
func tryLockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
