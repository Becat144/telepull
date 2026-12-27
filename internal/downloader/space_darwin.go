//go:build darwin

package downloader

import "golang.org/x/sys/unix"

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
