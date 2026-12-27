package downloader

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Volume struct {
	ID, Free     uint64
	UnknownQuota bool
}

const mediaAllowance = 50 << 20

type Hooks struct {
	Mount                     func(string) (string, error)
	Space                     func(string) (Volume, error)
	Sync                      func(string, bool) error
	Publish                   func(string, string) error
	Copy                      func(io.Writer, io.Reader) (int64, error)
	AfterRename, BeforeCommit func(store.Task) error
}

func linkMove(from, to string) error {
	if e := os.Link(from, to); e != nil {
		return e
	}
	return os.Remove(from)
}

func statRenameMove(from, to string) error {
	if _, e := os.Lstat(to); e == nil {
		return os.ErrExist
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	return os.Rename(from, to)
}

func isLinkUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EPERM)
}

func isSyncUnsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EBADF)
}

func noReplace(from, to string) error {
	_, err := moveExclusive(from, to)
	return err
}

// ProbePublish 在指定卷的私有临时目录实测发布和重名冲突，复用下载器本身的系统调用。
func ProbePublish(dir string) (method string, err error) {
	root, err := os.MkdirTemp(dir, ".tg-publish-*")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	src, dst := filepath.Join(root, "stage"), filepath.Join(root, "published")
	for _, data := range []string{"first", "second"} {
		f, e := os.OpenFile(src, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return "", e
		}
		_, e = f.WriteString(data)
		if e = errors.Join(e, f.Sync(), f.Close()); e != nil {
			return "", e
		}
		method, e = moveExclusive(src, dst)
		if data == "first" && e != nil {
			return method, e
		}
		if data == "second" && !errors.Is(e, os.ErrExist) {
			return method, errors.New("发布时未正确拒绝同名文件")
		}
		if e = syncDir(root); e != nil {
			return method, e
		}
	}
	if b, e := os.ReadFile(dst); e != nil || string(b) != "first" {
		return method, errors.New("重名冲突后原文件内容变化")
	}
	return method, nil
}

func (d *Downloader) volume(p string) (Volume, error) {
	if d.Hooks.Space != nil {
		return d.Hooks.Space(p)
	}
	return space(p)
}

func (d *Downloader) sync(p string, dir bool) error {
	if d.Hooks.Sync != nil {
		return d.Hooks.Sync(p, dir)
	}
	if dir {
		return syncDir(p)
	}
	f, e := os.OpenFile(p, os.O_RDWR, 0)
	if e != nil && (errors.Is(e, os.ErrPermission) || isSyncUnsupported(e)) {
		f, e = os.Open(p)
	}
	if e != nil {
		return e
	}
	syncErr := f.Sync()
	if isSyncUnsupported(syncErr) {
		syncErr = nil
	}
	return errors.Join(syncErr, f.Close())
}

func (d *Downloader) rename(from, to string) error {
	if d.Hooks.Publish != nil {
		return d.Hooks.Publish(from, to)
	}
	return noReplace(from, to)
}

// 记录首个成功探测到的卷身份。已卸载后即使裸挂载目录仍存在，也不能写入下层卷。
func (d *Downloader) target(ctx context.Context, s store.Source) (Volume, error) {
	return d.targetDir(ctx, s.TargetDir)
}

func (d *Downloader) taskTarget(ctx context.Context, a store.Task, s store.Source) (Volume, error) {
	return d.targetDir(ctx, a.EffectiveTargetDir(s))
}

func (d *Downloader) targetDir(ctx context.Context, dir string) (Volume, error) {
	roots := d.allowedRoots()
	root, e := config.ValidateAllowedPath(dir, roots)
	if e != nil {
		return Volume{}, e
	}
	probe := d.probeMount
	mount, e := probe(root)
	if e != nil {
		return Volume{}, e
	}
	v, e := d.volume(root)
	if e != nil {
		return v, e
	}
	key := "storage_volume:" + root
	prev, e := d.DB.Setting(key)
	id := strconv.FormatUint(v.ID, 10)
	// 已绑定的远程挂载按稳定来源识别，允许同一挂载重新连接后设备号变化。
	legacy := id
	if mount != "" {
		id = "mount:" + mount
	}
	upgrade := e == nil && mount != "" && prev.Value == legacy
	if e == nil && prev.Value != id && !upgrade {
		return v, errors.New("目标存储卷身份不匹配")
	}
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return v, e
	}
	if err := config.ProbeWritable(root, roots); err != nil {
		return v, err
	}
	if now, err := probe(root); err != nil || now != mount {
		return v, errors.New("挂载状态变化，已停止写入")
	}
	if errors.Is(e, sql.ErrNoRows) || upgrade {
		e = d.DB.Write(ctx, func(tx *store.Tx) error {
			if current, err := tx.Setting(key); err == nil {
				if upgrade && current.Value == legacy {
					return tx.SaveSetting(store.Setting{Key: key, Value: id})
				}
				if current.Value != id {
					return errors.New("存储卷已切换")
				}
				return nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			return tx.SaveSetting(store.Setting{Key: key, Value: id})
		})
	}
	return v, e
}

func (d *Downloader) enough(v Volume, n uint64) bool {
	if v.UnknownQuota {
		return true
	}
	return v.Free >= d.Reserve && v.Free-d.Reserve >= mediaAllowance && v.Free-d.Reserve-mediaAllowance >= n
}

func hashFile(p string, size int64) (string, error) {
	info, e := os.Lstat(p)
	if e != nil {
		return "", e
	}
	if !info.Mode().IsRegular() || info.Size() != size || size <= 0 {
		return "", errInvalid
	}
	f, e := os.Open(p)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	n, e := io.Copy(h, f)
	if e != nil {
		return "", e
	}
	if n != size {
		return "", errInvalid
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

var errInvalid = errors.New("视频文件类型、大小或校验值无效")

func matches(a store.Task, p string) (bool, error) {
	if p == "" || a.DownloadVerifiedAt == nil || a.VerifiedSize != a.FileSize {
		return false, nil
	}
	sha, e := hashFile(p, a.VerifiedSize)
	if errors.Is(e, os.ErrNotExist) || errors.Is(e, errInvalid) {
		return false, nil
	}
	return e == nil && a.VerifiedSHA256 == sha, e
}

func (d *Downloader) copyStage(a store.Task, src string) (err error) {
	v, e := d.volume(filepath.Dir(a.StagingPath))
	if e != nil {
		return e
	}
	if !d.enough(v, uint64(a.VerifiedSize)) {
		return syscall.ENOSPC
	}
	f, e := os.Open(src)
	if e != nil {
		return e
	}
	defer f.Close()
	out, e := os.OpenFile(a.StagingPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	defer func() {
		if err != nil {
			os.Remove(a.StagingPath)
		}
	}()
	copyFn := d.Hooks.Copy
	if copyFn == nil {
		copyFn = io.Copy
	}
	n, e := copyFn(out, f)
	if e == nil && d.Hooks.Sync == nil {
		if syncErr := out.Sync(); !isSyncUnsupported(syncErr) {
			e = syncErr
		}
	}
	if e = errors.Join(e, out.Close()); e != nil {
		return e
	}
	if n != a.VerifiedSize {
		return io.ErrShortWrite
	}
	if d.Hooks.Sync != nil {
		return d.sync(a.StagingPath, false)
	}
	return nil
}
