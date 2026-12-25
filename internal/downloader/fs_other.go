//go:build !linux

package downloader

func moveExclusive(from, to string) (string, error) {
	err := linkMove(from, to)
	if isLinkUnsupported(err) {
		return "stat+rename", statRenameMove(from, to)
	}
	return "link+unlink", err
}

// Windows 不支持对目录句柄执行 os.File.Sync。
func syncDir(string) error { return nil }
