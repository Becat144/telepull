package downloader

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"runtime"
	"strings"
)

var fnMount = regexp.MustCompile(`^/vol0[0-9]+/[0-9]+-[^/]+(/|$)`)

// 只保存挂载点、类型、远端来源和子目录的摘要，避免记录连接信息。
func (d *Downloader) probeMount(root string) (string, error) {
	if d.Hooks.Mount != nil {
		return d.Hooks.Mount(root)
	}
	if runtime.GOOS != "linux" {
		return "", nil
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}
	return mountIdentity(root, data)
}

func isVolatileMountFS(fsType string) bool {
	fs := strings.ToLower(strings.TrimSpace(fsType))
	if fs == "fuse" || strings.HasPrefix(fs, "fuse.") || fs == "fuseblk" {
		return true
	}
	switch fs {
	case "cifs", "smb3", "smbfs", "nfs", "nfs4", "davfs", "9p", "virtiofs", "sshfs":
		return true
	default:
		return false
	}
}

var mountFields = strings.NewReplacer(
	`\040`, " ",
	`\011`, "\t",
	`\012`, "\n",
	`\134`, `\`,
)

func unescapeMountField(s string) string {
	return mountFields.Replace(s)
}

func mountIdentity(root string, data []byte) (string, error) {
	cleanRoot := path.Clean(root)
	var best string
	bestLen := -1

	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		sep := -1
		for i := 5; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+2 >= len(fields) {
			continue
		}
		mp := path.Clean(unescapeMountField(fields[4]))
		if mp != "/" && cleanRoot != mp && !strings.HasPrefix(cleanRoot, mp+"/") {
			continue
		}
		if len(mp) >= bestLen {
			bestLen = len(mp)
			fsType := unescapeMountField(fields[sep+1])
			source := unescapeMountField(fields[sep+2])

			best = ""
			if isVolatileMountFS(fsType) {
				best = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{mp, fsType, source, fields[3]}, "\x00"))))
			}
		}
	}
	if bestLen < 0 || (best == "" && fnMount.MatchString(cleanRoot)) {
		return "", errors.New("挂载盘未就绪，已阻止写入本地目录")
	}
	return best, nil
}
