package main

import (
	"errors"
	"os"
	"path/filepath"
)

// 进程锁随文件关闭自动释放。保留锁文件，避免删除重建后两个进程锁住不同的文件。
func lockOwner(root string) (*os.File, error) {
	path := filepath.Join(root, "tdl_home", ".owner.lock")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("会话锁文件无效")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = tryLock(f); err != nil {
		f.Close()
		return nil, errors.New("无法独占 Telegram 会话，请先停止服务或其他验收进程")
	}
	return f, nil
}
