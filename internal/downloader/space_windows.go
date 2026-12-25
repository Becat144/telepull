package downloader

import (
	"hash/fnv"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func space(p string) (Volume, error) {
	name, e := windows.UTF16PtrFromString(p)
	if e != nil {
		return Volume{}, e
	}
	var n uint64
	if e = windows.GetDiskFreeSpaceEx(name, &n, nil, nil); e != nil {
		return Volume{}, e
	}
	h := fnv.New64a()
	h.Write([]byte(strings.ToUpper(filepath.VolumeName(p))))
	return Volume{ID: h.Sum64(), Free: n}, nil
}
