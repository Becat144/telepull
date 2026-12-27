//go:build linux

// volume 在容器降权前准备挂载目录。所有权限变更都通过已经验证的文件描述符执行。
package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const dirFlags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_RDONLY

func ensureDir(parent int, name string, mode uint32) (int, error) {
	fd, err := unix.Openat(parent, name, dirFlags, 0)
	if !errors.Is(err, unix.ENOENT) {
		return fd, err
	}
	if err = unix.Mkdirat(parent, name, mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, err
	}
	return unix.Openat(parent, name, dirFlags, 0)
}

// 挂载 ID 可以区分同一设备上的绑定挂载。旧内核从已打开的描述符读取；两者均失败时返回错误由上层结合 mountinfo 决定。
func mountID(fd int) (uint64, error) {
	var st unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &st); err == nil && st.Mask&unix.STATX_MNT_ID != 0 {
		return st.Mnt_id, nil
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "mnt_id:"); ok {
			return strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		}
	}
	return 0, errors.New("无法确认状态目录挂载边界")
}

func readMountInfo() ([]mountEntry, error) {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountInfo(raw)
}

// openatNoXDev 优先使用 openat2(RESOLVE_NO_XDEV) 由内核拒绝跨越任何挂载点（含同设备 bind mount）；
// 内核或 seccomp 不支持 openat2 时返回 enosys 标记，由调用方回退到 mountID + Dev + mountinfo 判定。
func openatNoXDev(parent int, name string, flags uint64, mode uint32) (fd int, enosys bool, err error) {
	how := &unix.OpenHow{Flags: flags, Mode: uint64(mode), Resolve: unix.RESOLVE_NO_XDEV}
	fd, err = unix.Openat2(parent, name, how)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EPERM) {
		return -1, true, nil
	}
	return fd, false, err
}

func sameDeviceRoot(st *unix.Stat_t, rootDev uint64) bool {
	return uint64(st.Dev) == rootDev
}

// migrateDir 只遍历应用私有目录。固定每个对象的描述符，不跟随符号链接、不跨文件系统也不跨任何同设备嵌套挂载点，
// 不修改多重硬链接的属主，避免影响状态卷以外的文件。
func migrateDir(parent int, name, parentRel string, boundary *mountBoundary, uid, gid, depth int) error {
	if depth > 64 {
		return errors.New("状态目录嵌套过深")
	}
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
		return nil
	}
	relName := path.Join(parentRel, name)
	flags := uint64(unix.O_PATH | unix.O_CLOEXEC | unix.O_NOFOLLOW)
	fd, fallback, err := openatNoXDev(parent, name, flags, 0)
	if fallback {
		fd, err = unix.Openat(parent, name, unix.O_PATH|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	}
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ELOOP) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	// 只有确认不跨设备、不跨任何嵌套挂载点（含同设备 bind mount）后才允许任何权限或属主修改。
	id, idErr := mountID(fd)
	if idErr != nil {
		id = 0
	}
	relClean := path.Clean(relName)
	if relClean == "" || relClean == ".." || strings.HasPrefix(relClean, "../") || strings.HasPrefix(relClean, "/") {
		return nil
	}
	absInRoot := path.Join(boundary.rootPath, relClean)
	if !boundary.contains(absInRoot, id, uint64(st.Dev)) {
		return nil
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil
	}

	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		// 递归读取已验证句柄；即使遍历过程中目录被移动到嵌套挂载点内，openat2 内核也会拦截跨挂载点。
		readFD, err := openDirAt(fd)
		if err != nil {
			if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOENT) {
				return nil
			}
			return err
		}
		dir := os.NewFile(uintptr(readFD), relClean)
		entries, err := dir.Readdirnames(-1)
		dir.Close()
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := migrateDir(fd, entry, relClean, boundary, uid, gid, depth+1); err != nil {
				return err
			}
		}
	case unix.S_IFREG:
		if st.Nlink != 1 {
			return nil
		}
	default:
		// 特殊文件（设备、管道、socket 等）一律不改属主。
		return nil
	}

	if int(st.Uid) == uid && int(st.Gid) == gid {
		return nil
	}
	return unix.Fchownat(fd, "", uid, gid, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW)
}

// openDirAt 在已确认边界的目录 fd 上打开可读取目录句柄，优先带 RESOLVE_NO_XDEV。
func openDirAt(fd int) (int, error) {
	out, fallback, err := openatNoXDev(fd, ".", uint64(dirFlags), 0)
	if err == nil && !fallback {
		return out, nil
	}
	if err != nil && !fallback {
		return -1, err
	}
	return unix.Openat(fd, ".", dirFlags, 0)
}

func prepare(path string, state bool, uid, gid int) error {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return errors.New("挂载路径无效")
	}
	fd, err := unix.Open("/", dirFlags, 0)
	if err != nil {
		return err
	}
	for _, part := range strings.Split(path[1:], "/") {
		next, err := ensureDir(fd, part, 0755)
		unix.Close(fd)
		if err != nil {
			if !state && errors.Is(err, unix.EROFS) {
				// 只读媒体挂载路径不存在时允许继续降级为只读浏览，由 entrypoint 给出可写警告。
				return nil
			}
			return err
		}
		fd = next
	}
	defer unix.Close(fd)
	if !state {
		if err := unix.Fchown(fd, uid, gid); err != nil {
			// 只读挂载仍可用于浏览。目录链校验失败在此之前已直接返回。
			fmt.Fprintln(os.Stderr, "警告: 无法调整媒体目录属主", path, err)
		}
		return nil
	}

	rootMountID, err := mountID(fd)
	if err != nil {
		// 若 mount ID 不可用但 mountinfo 可读，则借助 mountinfo+Dev 继续安全迁移；两者皆不可用时在 boundary 中 fail-closed。
		fmt.Fprintln(os.Stderr, "警告: 无法直接读取根状态目录挂载 ID:", err)
	}
	var rootStat unix.Stat_t
	if err := unix.Fstat(fd, &rootStat); err != nil {
		return err
	}
	entries, infoErr := readMountInfo()
	if infoErr != nil {
		fmt.Fprintln(os.Stderr, "警告: 读取 /proc/self/mountinfo 失败:", infoErr)
	}
	boundary := newMountBoundary(path, rootMountID, uint64(rootStat.Dev), entries, infoErr)
	rootDev := uint64(rootStat.Dev)

	// 根状态目录自身的权限调整：只读文件系统（EROFS）不直接崩溃退出，保留后续非 root 可写检查报告。
	if err := unix.Fchmod(fd, 0700); err != nil {
		if !errors.Is(err, unix.EROFS) {
			return err
		}
		fmt.Fprintln(os.Stderr, "警告: 状态目录为只读文件系统，无法调整根目录权限", path)
	}

	for _, sub := range []string{"db", "tdl_home", "tmp", "logs"} {
		child, err := ensureDir(fd, sub, 0700)
		if err != nil {
			if errors.Is(err, unix.EROFS) {
				fmt.Fprintln(os.Stderr, "警告: 只读状态目录下无法创建子目录", sub)
				continue
			}
			return err
		}
		// 必须在完成挂载边界与设备号检查之后才允许改权限和属主！
		var childStat unix.Stat_t
		if err := unix.Fstat(child, &childStat); err != nil {
			unix.Close(child)
			return err
		}
		id, _ := mountID(child)
		subAbs := pathpkgJoin(path, sub)
		safeChild := boundary.contains(subAbs, id, uint64(childStat.Dev)) && sameDeviceRoot(&childStat, rootDev)
		if !safeChild {
			unix.Close(child)
			// 嵌套挂载点或跨设备子目录跳过，不递归改写挂载点内部。
			continue
		}
		err = errors.Join(unix.Fchmod(child, 0700), unix.Fchown(child, uid, gid))
		unix.Close(child)
		if err != nil {
			if errors.Is(err, unix.EROFS) {
				continue
			}
			return err
		}
	}

	for _, name := range []string{"db", "tdl_home", "tmp", "logs", "accounts", "cache"} {
		if err := migrateDir(fd, name, "", boundary, uid, gid, 0); err != nil {
			return fmt.Errorf("迁移 %s 属主失败: %w", name, err)
		}
	}

	for _, name := range []string{"secret.key", "init.json", "setup.token"} {
		file, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return err
		}
		defer unix.Close(file)
		var st unix.Stat_t
		if err := unix.Fstat(file, &st); err != nil {
			return err
		}
		// 单文件 bind mount 与根挂载同 Dev，必须同时核对 mount ID 与 mountinfo。
		id, _ := mountID(file)
		if !boundary.contains(pathpkgJoin(path, name), id, uint64(st.Dev)) || !sameDeviceRoot(&st, rootDev) {
			continue
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			return fmt.Errorf("敏感文件类型无效: %s", name)
		}
		if err := unix.Fchmod(file, 0600); err != nil {
			if errors.Is(err, unix.EROFS) {
				continue
			}
			return err
		}
		if err := unix.Fchown(file, uid, gid); err != nil {
			if errors.Is(err, unix.EROFS) {
				continue
			}
			return err
		}
	}
	if err := unix.Fchown(fd, uid, gid); err != nil && !errors.Is(err, unix.EROFS) {
		return err
	}
	return nil
}

func pathpkgJoin(root, name string) string {
	return path.Join(root, name)
}

func main() {
	if len(os.Args) != 5 || (os.Args[1] != "state" && os.Args[1] != "media") {
		os.Exit(2)
	}
	uid, e1 := strconv.ParseUint(os.Args[3], 10, 32)
	gid, e2 := strconv.ParseUint(os.Args[4], 10, 32)
	if e1 != nil || e2 != nil || uid >= 4294967295 || gid >= 4294967295 {
		os.Exit(2)
	}
	if err := prepare(os.Args[2], os.Args[1] == "state", int(uid), int(gid)); err != nil {
		fmt.Fprintln(os.Stderr, "准备挂载目录失败", os.Args[2], err)
		os.Exit(1)
	}
}
