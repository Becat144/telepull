//go:build linux

package downloader

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func moveExclusive(from, to string) (string, error) {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP) {
		return "link+unlink", linkMove(from, to)
	}
	return "RENAME_NOREPLACE", err
}

func space(p string) (Volume, error) {
	var v unix.Statfs_t
	if e := unix.Statfs(p, &v); e != nil {
		return Volume{}, e
	}
	return Volume{uint64(uint32(v.Fsid.Val[0]))<<32 | uint64(uint32(v.Fsid.Val[1])), uint64(v.Bavail) * uint64(v.Bsize)}, nil
}

func syncDir(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	return errors.Join(f.Sync(), f.Close())
}
