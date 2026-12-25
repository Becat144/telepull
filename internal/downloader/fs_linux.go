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
		err = linkMove(from, to)
		if isLinkUnsupported(err) {
			return "stat+rename", statRenameMove(from, to)
		}
		return "link+unlink", err
	}
	return "RENAME_NOREPLACE", err
}

func space(p string) (Volume, error) {
	var v unix.Statfs_t
	if e := unix.Statfs(p, &v); e != nil {
		return Volume{}, e
	}
	total := uint64(v.Blocks) * uint64(v.Bsize)
	free := uint64(v.Bavail) * uint64(v.Bsize)
	unknown := total == 0 || free > total || (total == 1<<50 && free == total)
	return Volume{
		ID:           uint64(uint32(v.Fsid.Val[0]))<<32 | uint64(uint32(v.Fsid.Val[1])),
		Free:         free,
		UnknownQuota: unknown,
	}, nil
}

func syncDir(path string) error {
	f, e := os.Open(path)
	if e != nil {
		return e
	}
	syncErr := f.Sync()
	if isSyncUnsupported(syncErr) {
		syncErr = nil
	}
	return errors.Join(syncErr, f.Close())
}
