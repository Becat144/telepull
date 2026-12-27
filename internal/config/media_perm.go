package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

const (
	defaultSharedDirPerm  os.FileMode = 0755
	defaultSharedFilePerm os.FileMode = 0644
)

func containsPath(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

// selectDefaultTarget 优先选用用户在系统「文件夹权限」中显式授权且可写的目录，
// 其次回退到应用默认共享目录，避免首次使用或重新授权后仍停留在不可写目录。
func selectDefaultTarget(accessible, allowed []string) string {
	pick := func(candidates []string) string {
		if len(candidates) == 0 {
			return ""
		}
		for _, p := range candidates {
			if ProbeWritable(p, allowed) == nil {
				return p
			}
		}
		return candidates[0]
	}
	if chosen := pick(accessible); chosen != "" {
		return chosen
	}
	return pick(allowed)
}

// ParseUmask 解析显式 UMASK 环境变量（合法八进制如 002/0002/022/0022/077/0077，且不剥夺属主读写执行位）。
func ParseUmask(raw string) (os.FileMode, bool) {
	s := strings.TrimSpace(raw)
	if len(s) == 0 || len(s) > 4 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '7' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 8, 16)
	if err != nil || v > 0777 || v&0700 != 0 {
		return 0, false
	}
	return os.FileMode(v), true
}

func sharedModesFromRef(refPath string) (dirMode, fileMode os.FileMode) {
	if mask, ok := ParseUmask(os.Getenv("UMASK")); ok {
		dirMode = 0777 &^ mask
		fileMode = 0666 &^ mask
		if refPath != "" {
			if info, err := os.Stat(refPath); err == nil && info.Mode()&os.ModeSetgid != 0 {
				dirMode |= os.ModeSetgid
			}
		}
		return dirMode, fileMode
	}
	dirMode = defaultSharedDirPerm
	fileMode = defaultSharedFilePerm
	if refPath == "" {
		return dirMode, fileMode
	}
	info, err := os.Stat(refPath)
	if err != nil {
		return dirMode, fileMode
	}
	// 保底 0755/0644 让飞牛影视、SMB 与普通用户可读取；
	// 若授权根目录本身开放了组写或其他写位（如 0775 / 0777），则自动继承对应写位。
	extraWrite := info.Mode().Perm() & 0022
	dirMode |= extraWrite
	fileMode |= extraWrite
	if info.Mode()&os.ModeSetgid != 0 {
		dirMode |= os.ModeSetgid
	}
	return dirMode, fileMode
}

func isIgnorableChmodErr(err error) bool {
	return errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.ENOSYS) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.EOPNOTSUPP)
}

func applyChmodBestEffort(path string, want os.FileMode) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	mask := os.ModePerm | os.ModeSetgid
	if info.Mode()&mask == want {
		return nil
	}
	if err := os.Chmod(path, want); err != nil && !isIgnorableChmodErr(err) {
		return err
	}
	return nil
}

// EnsureSharedDir 在已授权共享目录内创建子目录，并绕过进程 umask 077 将子目录权限规范为
// 跟随授权根目录的共享默认权限（保底 0755，不修改授权根目录本身的权限）。
func EnsureSharedDir(dir, root string) error {
	cleanDir := filepath.Clean(dir)
	existingAncestor := ""
	if root == "" {
		cur := cleanDir
		for {
			if info, err := os.Stat(cur); err == nil && info.IsDir() {
				existingAncestor = cur
				break
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	if err := os.MkdirAll(cleanDir, defaultSharedDirPerm); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	stopRoot := root
	if stopRoot == "" {
		stopRoot = existingAncestor
	}
	cleanRoot := ""
	if stopRoot != "" {
		cleanRoot = filepath.Clean(stopRoot)
		if realRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
			cleanRoot = realRoot
		}
	}
	realDir := cleanDir
	if resolved, err := filepath.EvalSymlinks(cleanDir); err == nil {
		realDir = resolved
	}
	ref := cleanRoot
	if ref == "" {
		ref = filepath.Dir(realDir)
	}
	dirMode, _ := sharedModesFromRef(ref)

	// 从目标子目录向上逐级规范权限，直到授权根目录或既有祖先目录为止（不改动其本身）。
	cur := realDir
	for {
		if cleanRoot != "" && cur == cleanRoot {
			break
		}
		if err := applyChmodBestEffort(cur, dirMode); err != nil {
			return err
		}
		if cleanRoot == "" {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		rel, err := filepath.Rel(cleanRoot, parent)
		if err != nil || !filepath.IsLocal(rel) {
			break
		}
		cur = parent
	}
	return nil
}

// EnsureSharedFile 将已发布到授权共享目录的媒体文件（视频、NFO、封面等）权限规范为
// 跟随所在目录的共享默认权限（保底 0644，且永不添加执行位）。
func EnsureSharedFile(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	cleanPath := filepath.Clean(path)
	info, err := os.Lstat(cleanPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	_, fileMode := sharedModesFromRef(filepath.Dir(cleanPath))
	return applyChmodBestEffort(cleanPath, fileMode)
}
