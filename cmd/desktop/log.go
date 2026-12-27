package main

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"
)

// desktopRotatingLog 以整条日志为单位轮转，避免把一条 JSON 日志拆分到两个文件中。
type desktopRotatingLog struct {
	mu          sync.Mutex
	path        string
	f           *os.File
	size, limit int64
}

func openDesktopLog(path string, limit int64) (*desktopRotatingLog, error) {
	w := &desktopRotatingLog{path: path, limit: limit}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *desktopRotatingLog) open() error {
	if info, err := os.Lstat(w.path); err == nil && !info.Mode().IsRegular() {
		return errors.New("日志路径必须为常规文件")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.size, w.f = info.Size(), f
	return nil
}

func (w *desktopRotatingLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if int64(len(p)) > w.limit {
		return 0, errors.New("单条日志超出文件容量")
	}
	if w.f == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size+int64(len(p)) > w.limit {
		if err := w.f.Close(); err != nil {
			_ = w.f.Close()
		}
		w.f = nil
		for i := 5; i >= 1; i-- {
			old := w.path
			if i > 1 {
				old += "." + strconv.Itoa(i-1)
			}
			if err := os.Rename(old, w.path+"."+strconv.Itoa(i)); err != nil && !os.IsNotExist(err) {
				return 0, err
			}
		}
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *desktopRotatingLog) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

// 编译期断言，确保轮转日志实现 io.Writer 供 slog 使用。
var _ io.Writer = (*desktopRotatingLog)(nil)
var _ = slog.LevelInfo
