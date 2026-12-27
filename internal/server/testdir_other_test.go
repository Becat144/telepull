//go:build !windows

package server

import "os"

func createTestDirLink(link, target string) error {
	return os.Symlink(target, link)
}
