//go:build !linux

package downloader

func moveExclusive(from, to string) (string, error) { return "link+unlink", linkMove(from, to) }

// Windows 不支持对目录句柄执行 os.File.Sync。
func syncDir(string) error { return nil }
