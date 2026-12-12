//go:build !linux

package downloader

func noReplace(from, to string) error { return linkMove(from, to) }

// Windows 不支持对目录句柄执行 os.File.Sync。
func syncDir(string) error { return nil }
