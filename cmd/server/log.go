package main

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/redact"
)

func newLogger(w io.Writer) *slog.Logger {
	return slog.New(redact.NewHandler(slog.NewJSONHandler(w, nil)))
}

type rotatingLog struct {
	mu          sync.Mutex
	path        string
	f           *os.File
	size, limit int64
}

func openLog(path string, limit int64) (*rotatingLog, error) {
	w := &rotatingLog{path: path, limit: limit}
	return w, w.open()
}

func (w *rotatingLog) open() error {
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
		f.Close()
		return err
	}
	w.size, w.f = info.Size(), f
	return nil
}

// 以整条日志为单位轮转，避免把同一条 JSON 拆分到多个文件。
func (w *rotatingLog) Write(p []byte) (int, error) {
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
		err := w.f.Close()
		w.f = nil
		if err != nil {
			return 0, err
		}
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

func (w *rotatingLog) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	return w.f.Close()
}
