//go:build windows

package server

import (
	"os"
	"os/exec"
)

func createTestDirLink(link, target string) error {
	if err := os.Symlink(target, link); err == nil {
		return nil
	}
	return exec.Command("cmd", "/c", "mklink", "/J", link, target).Run()
}
