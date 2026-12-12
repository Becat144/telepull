package server

import (
	"golang.org/x/sys/windows"
	"path/filepath"
	"strings"
)

func capacity(path string) (string, uint64, uint64, error) {
	name, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return "", 0, 0, e
	}
	var free, total uint64
	e = windows.GetDiskFreeSpaceEx(name, &free, &total, nil)
	return strings.ToUpper(filepath.VolumeName(path)), free, total, e
}
