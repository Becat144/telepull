//go:build darwin

package server

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func capacity(path string) (string, uint64, uint64, error) {
	var st unix.Statfs_t
	e := unix.Statfs(path, &st)
	return fmt.Sprint(st.Fsid.Val), st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), e
}
