//go:build !windows

package config

import (
	"io/fs"
	"os"
	"syscall"
)

func ownedBySelf(info fs.FileInfo) bool {
	if info == nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return false
	}
	return st.Uid == uint32(os.Geteuid())
}
