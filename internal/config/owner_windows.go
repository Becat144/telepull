//go:build windows

package config

import "io/fs"

func ownedBySelf(info fs.FileInfo) bool {
	return info != nil
}
