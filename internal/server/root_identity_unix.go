//go:build !windows

package server

import (
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"os"
	"syscall"
)

func directoryIdentity(_ string, info os.FileInfo) (string, error) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("无法读取目录身份")
	}
	return fmt.Sprintf("%x:%x", st.Dev, st.Ino), nil
}

func openGrant(g rootGrant) (*os.File, error) {
	fd, err := unix.Open(g.Path, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), g.Path)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	id, err := directoryIdentity(g.Path, info)
	if err != nil || id != g.Identity {
		f.Close()
		return nil, fmt.Errorf("授权目录身份已变化")
	}
	return f, nil
}

func openRelative(parent *os.File, name string, probe bool) (*os.File, error) {
	flags := unix.O_DIRECTORY | unix.O_RDONLY
	if probe {
		flags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL
	}
	fd, err := unix.Openat(int(parent.Fd()), name, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func probeHandle(parent *os.File, name string) error {
	f, err := openRelative(parent, name, true)
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), unix.Unlinkat(int(parent.Fd()), name, 0))
}
