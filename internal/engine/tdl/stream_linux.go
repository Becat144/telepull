package tdl

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"golang.org/x/sys/unix"
)

// 同时满足 Google Drive 的 256 KiB 和 OneDrive 的 320 KiB 分块对齐。
const streamChunk = 5 << 20

var streamName = regexp.MustCompile(`^[0-9]+_[0-9]+(\.tmp)?$`)

func cachePath(root, mode string) string {
	if mode == "disk" {
		return filepath.Join(root, "tmp", "drive-cache")
	}
	return fmt.Sprintf("/dev/shm/tg-drive-%x", sha256.Sum256([]byte(root)))
}

// 仅检查已经存在的目录。其他实例持有锁或目录不安全时跳过，不影响本地下载。
func cleanStreamCaches(root string) {
	for _, mode := range []string{"disk", "memory"} {
		name := cachePath(root, mode)
		parent, err := os.Lstat(filepath.Dir(name))
		if err != nil || !parent.IsDir() {
			continue
		}
		if fi, err := os.Lstat(name); err == nil && fi.IsDir() {
			if dir, err := lockStreamDir(name); err == nil {
				dir.Close()
			}
		}
	}
}

func streamDir(root, mode string) (*os.File, error) {
	name := cachePath(root, mode)
	if mode == "disk" {
		if err := config.EnsurePrivateDir(filepath.Dir(name)); err != nil {
			return nil, err
		}
	}
	if err := os.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	return lockStreamDir(name)
}

// 只回收本实例独占目录中的已知任务文件。
func lockStreamDir(name string) (*os.File, error) {
	fd, err := unix.Open(name, unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 || unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB) != nil {
		dir.Close()
		return nil, errors.New("直传缓存目录权限不安全或正被占用")
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		dir.Close()
		return nil, err
	}
	for _, entry := range entries {
		if !streamName.MatchString(entry.Name()) || !entry.Type().IsRegular() || unix.Unlinkat(fd, entry.Name(), 0) != nil {
			dir.Close()
			return nil, errors.New("无法清理直传临时文件")
		}
	}
	return dir, nil
}

// 固定版本的 tdl 单线程按偏移递增写入，成功关闭后才去掉 .tmp。
// 两种模式共用同一个窗口，不在不同介质之间自动回退。
func (a *Adapter) stream(ctx context.Context, ns, rawProxy string, r engine.DownloadBatchRequest, args []string, progress func(engine.TaskProgress)) error {
	cache := r.Cache.Defaults()
	if err := cache.Validate(); err != nil {
		return err
	}
	slot, err := streamDir(a.cfg.PkgVar, cache.Mode)
	if err != nil {
		return err
	}
	defer slot.Close()
	window := writeWindow{size: cache.Bytes()}
	checkSpace := func(needed uint64) error {
		var st unix.Statfs_t
		if err := unix.Fstatfs(int(slot.Fd()), &st); err != nil {
			return err
		}
		free := st.Bavail * uint64(st.Bsize)
		if cache.Mode == "memory" {
			if st.Type != unix.TMPFS_MAGIC || free < needed+(8<<20) {
				return errors.New("内存直传需要可用的 /dev/shm 和足够的缓存空间")
			}
		} else {
			if st.Type == unix.TMPFS_MAGIC || st.Type == unix.RAMFS_MAGIC {
				return errors.New("硬盘缓存目录位于内存卷，已停止直传")
			}
			if free < r.DiskReserve || free-r.DiskReserve < needed {
				return unix.ENOSPC
			}
		}
		return nil
	}
	if err = checkSpace(uint64(min(window.size, r.Items[0].Task.FileSize))); err != nil {
		return err
	}
	dir := slot.Name()
	item := r.Items[0]
	path := filepath.Join(dir, filepath.Base(item.Path))
	defer os.Remove(path)
	defer os.Remove(path + ".tmp")
	args[2] = dir
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var runErr error
	failed := map[string]bool{}
	go func() {
		defer close(done)
		_, runErr = a.run(c, ns, rawProxy, &invocation{failed: failed, runCmd: window.run}, args...)
	}()
	defer func() { cancel(); <-done }()
	var released atomic.Int64
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-c.Done():
				return
			case <-tick.C:
				info, e := os.Stat(path + ".tmp")
				if e != nil {
					window.throttle(0)
					continue
				}
				window.throttle(info.Size() - released.Load())
			}
		}
	}()
	defer func() { cancel(); <-watchDone }()
	buf := make([]byte, streamChunk)
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	var observed int64
	for {
		finished := false
		select {
		case <-c.Done():
			return c.Err()
		case <-done:
			if runErr != nil {
				return runErr
			}
			info, e := os.Lstat(path)
			if e != nil || !info.Mode().IsRegular() || info.Size() != item.Task.FileSize || failed[filepath.Base(path)] {
				return errors.New("直传缺少下载完成证据或大小不符")
			}
			finished = true
		case <-tick.C:
		}
		if f == nil {
			name := path + ".tmp"
			if finished {
				name = path
			}
			f, err = os.OpenFile(name, os.O_RDWR, 0)
			if errors.Is(err, os.ErrNotExist) && !finished {
				continue
			}
			if err != nil {
				return err
			}
		}
		info, e := f.Stat()
		if e != nil {
			return e
		}
		if finished {
			final, err := os.Lstat(path)
			if err != nil || !os.SameFile(info, final) {
				return errors.New("直传文件在下载期间被替换")
			}
		}
		if info.Size() > item.Task.FileSize {
			return errors.New("直传源文件超过预期大小")
		}
		if info.Size() > observed && progress != nil {
			observed = info.Size()
			progress(engine.TaskProgress{TaskID: item.Task.ID, Bytes: min(observed, item.Task.FileSize-1)})
		}
		for off := released.Load(); off < info.Size(); off = released.Load() {
			n := min(int64(len(buf)), item.Task.FileSize-off)
			// 保留最后一块，直到进程退出且最终文件已通过大小检查。
			if off+n > info.Size() || (!finished && off+n == item.Task.FileSize) {
				break
			}
			if _, e = f.ReadAt(buf[:n], off); e != nil {
				return e
			}
			if e = r.Stream(c, buf[:n]); e != nil {
				return e
			}
			if off+n == item.Task.FileSize {
				return nil
			}
			if e = unix.Fallocate(int(f.Fd()), unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, off, n); e != nil {
				return errors.New("缓存卷无法释放已上传的分块，已停止直传")
			}
			if e = checkSpace(0); e != nil {
				return e
			}
			if e = window.advance(off + n); e != nil {
				return e
			}
			released.Store(off + n)
		}
	}
}
