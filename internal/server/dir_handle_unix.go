//go:build !windows

package server

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func isMissingOpenErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT)
}

// mkdirRelative 在已打开的父目录句柄下打开或创建子目录（绝不跟随符号链接）。
func mkdirRelative(parent *os.File, name string, perm os.FileMode) (*os.File, error) {
	if err := unix.Mkdirat(int(parent.Fd()), name, uint32(perm.Perm())); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	}
	return openRelative(parent, name, false)
}

func openHandleIdentity(f *os.File) (string, error) {
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	return directoryIdentity("", info)
}
