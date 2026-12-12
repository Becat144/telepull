package tdl

import (
	"archive/zip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

const (
	maxZip       = 50 << 20
	maxExtracted = 200 << 20
	maxFiles     = 500
)

var errImport = errors.New("Desktop 文件类型、路径或大小不符合安全限制")

func (a *Adapter) ImportDesktopUnencrypted(ctx context.Context, ns string, r engine.DesktopImport, emit func(engine.LoginEvent)) (engine.LoginSession, error) {
	if r.Encrypted {
		return nil, errors.New("不支持设置了本地密码的 Desktop 导入")
	}
	if _, err := a.home(ns); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(filepath.Join(a.cfg.PkgVar, "tmp"), "desktop-*")
	if err != nil {
		return nil, err
	}
	// 唯一可递归删除的目录由本次 MkdirTemp 返回，用户路径仅用于读取。
	cleanup := func() { _ = os.RemoveAll(stage) }
	data, err := a.stageDesktop(ctx, r.Path, stage)
	if err != nil {
		cleanup()
		return nil, err
	}
	return a.login(ctx, ns, emit, cleanup, "login", "-T", "desktop", "-d", data)
}

type importBudget struct {
	files int
	left  int64
}

func (b *importBudget) copyFile(dest string, src io.Reader, size uint64) error {
	b.files++
	if b.files > maxFiles || size > uint64(b.left) {
		return errImport
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(src, b.left+1))
	if err := errors.Join(copyErr, f.Close()); err != nil {
		return err
	}
	if n > b.left || n != int64(size) {
		return errImport
	}
	b.left -= n
	return nil
}

func (b *importBudget) unzip(ctx context.Context, f *os.File, size int64, dir string) error {
	if size > maxZip {
		return errImport
	}
	z, err := zip.NewReader(f, size)
	if err != nil || len(z.File) > maxFiles*2 {
		return errImport
	}
	for _, entry := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") || !filepath.IsLocal(filepath.FromSlash(name)) || entry.Flags&1 != 0 {
			return errImport
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return errImport
		}
		if entry.Mode().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > uint64(b.left) {
			return errImport
		}
		r, err := entry.Open()
		if err != nil {
			return err
		}
		err = b.copyFile(filepath.Join(dir, filepath.FromSlash(name)), r, entry.UncompressedSize64)
		if err = errors.Join(err, r.Close()); err != nil {
			return err
		}
	}
	return nil
}

func openRegular(src string, expected fs.FileInfo) (*os.File, error) {
	if !expected.Mode().IsRegular() {
		return nil, errImport
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(expected, actual) {
		f.Close()
		return nil, errImport
	}
	return f, nil
}

func (a *Adapter) stageDesktop(ctx context.Context, src, stage string) (string, error) {
	info, err := os.Lstat(src)
	if err != nil || !info.Mode().IsRegular() && !info.IsDir() {
		return "", errImport
	}
	roots := a.cfg.AllowedRoots
	if info.Mode().IsRegular() {
		roots = append(append([]string(nil), roots...), filepath.Join(a.cfg.PkgVar, "tmp"))
	}
	real, err := config.ValidateAllowedPath(src, roots)
	if err != nil || real != filepath.Clean(src) {
		return "", errImport
	}
	if rel, e := filepath.Rel(real, stage); e == nil && filepath.IsLocal(rel) {
		return "", errImport
	}
	dir := filepath.Join(stage, "tdata")
	budget := importBudget{left: maxExtracted}
	if info.IsDir() {
		count := 0
		err = filepath.WalkDir(real, func(path string, entry fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			count++
			if count > maxFiles*2+1 || entry.Type()&os.ModeSymlink != 0 {
				return errImport
			}
			if entry.IsDir() {
				return nil
			}
			fi, e := entry.Info()
			if e != nil {
				return e
			}
			rel, e := filepath.Rel(real, path)
			if e != nil || !filepath.IsLocal(rel) {
				return errImport
			}
			checked, e := config.ValidateAllowedPath(path, []string{real})
			if e != nil || checked != path {
				return errImport
			}
			f, e := openRegular(path, fi)
			if e != nil {
				return e
			}
			defer f.Close()
			return budget.copyFile(filepath.Join(dir, rel), f, uint64(fi.Size()))
		})
	} else {
		var f *os.File
		f, err = openRegular(real, info)
		if err != nil {
			return "", err
		}
		defer f.Close()
		err = budget.unzip(ctx, f, info.Size(), dir)
	}
	if err != nil {
		return "", err
	}
	// 兼容直接选择 tdata、其父目录或包含 tdata 的压缩包。拒绝多份候选数据。
	var data string
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() && (d.Name() == "key_datas" || d.Name() == "key_data0" || d.Name() == "key_data1") {
			root := filepath.Dir(path)
			if filepath.Base(root) != "tdata" || data != "" && data != root {
				return errImport
			}
			data = root
		}
		return nil
	})
	if err != nil || data == "" {
		return "", errImport
	}
	return data, nil
}
