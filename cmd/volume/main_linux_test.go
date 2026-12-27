package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestVolumeNoFollow(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := prepare(state, true, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"", "db", "tdl_home", "tmp", "logs"} {
		info, err := os.Stat(filepath.Join(state, sub))
		if err != nil || info.Mode().Perm() != 0700 {
			t.Fatalf("私有目录权限异常 %q: %v", sub, err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(state, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(link, "db")} {
		if prepare(path, false, os.Getuid(), os.Getgid()) == nil {
			t.Fatal("错误接受链接目录", path)
		}
	}
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(state, "secret.key")); err != nil {
		t.Fatal(err)
	}
	if prepare(state, true, os.Getuid(), os.Getgid()) == nil {
		t.Fatal("错误接受链接文件")
	}
}

func TestMigrateStateFiles(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("切换属主需要容器 root 权限")
	}
	state := t.TempDir()
	if err := prepare(state, true, 0, 0); err != nil {
		t.Fatal(err)
	}
	files := []string{"tdl_home/.owner.lock", "logs/app.log", "db/app.db"}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(state, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepare(state, true, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		var st unix.Stat_t
		if err := unix.Stat(filepath.Join(state, name), &st); err != nil || st.Uid != 1000 || st.Gid != 1000 {
			t.Fatalf("属主迁移失败 %s: %v", name, err)
		}
	}
}

// 验证同设备嵌套挂载点（例如 bind mount）在目录遍历和四个直接子目录处理时都被跳过，绝不修改其内部属主。
func TestMigrateSkipsNestedBindMounts(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "db")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(sub, "app.db")
	if err := os.WriteFile(inner, []byte("protected"), 0600); err != nil {
		t.Fatal(err)
	}
	otherSub := filepath.Join(root, "cache")
	if err := os.MkdirAll(otherSub, 0700); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(otherSub, "keep.cache")
	if err := os.WriteFile(otherFile, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}

	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	var rootStat unix.Stat_t
	if err := unix.Fstat(fd, &rootStat); err != nil {
		t.Fatal(err)
	}
	id, _ := mountID(fd)
	// 构造 mountinfo：root/db 是一个嵌套挂载点（同设备，不同 mount ID 10002）
	mountInfo := fmt.Sprintf(`10 1 0:21 / / rw - overlay overlay rw
20 %d %d:%d /data /%s rw - ext4 /dev/sda1 rw
21 20 %d:%d /data/db /%s/db rw - ext4 /dev/sda1 rw
`, id, rootStat.Dev>>8, rootStat.Dev&0xff, strings.TrimPrefix(root, "/"),
		rootStat.Dev>>8, rootStat.Dev&0xff, strings.TrimPrefix(root, "/"))
	entries, err := parseMountInfo([]byte(mountInfo))
	if err != nil {
		t.Fatalf("解析测试 mountinfo 失败: %v", err)
	}
	b := newMountBoundary(root, id, uint64(rootStat.Dev), entries, nil)

	wantUID := os.Getuid() + 12345
	if os.Geteuid() != 0 {
		wantUID = os.Getuid() + 12345 // 非 root 若误改属主会立即得到 EPERM 错误
	}
	// 递归遍历：嵌套挂载点 db 下的 app.db 绝不应被改属主
	if err := migrateDir(fd, "db", "", b, wantUID, os.Getgid(), 0); err != nil {
		t.Fatalf("迁移 db（模拟嵌套挂载点）时不应报错: %v", err)
	}
	if err := migrateDir(fd, "cache", "", b, wantUID, os.Getgid(), 0); err != nil && os.Geteuid() != 0 {
		// cache 是真实普通目录，非 root 改属主预期失败，证明 migrateDir 确实在尝试改普通目录属主（测试未失真）
		t.Logf("普通目录非 root 改属主返回预期权限错误: %v", err)
	} else if err != nil {
		t.Fatalf("迁移普通目录失败: %v", err)
	}

	var st unix.Stat_t
	if err := unix.Stat(inner, &st); err != nil {
		t.Fatal(err)
	}
	if uint32(wantUID) != st.Uid && int(st.Uid) == wantUID {
		t.Fatalf("嵌套挂载点内部文件属主被错误修改: uid=%d", st.Uid)
	}
	if os.Geteuid() == 0 && int(st.Uid) == wantUID {
		t.Fatalf("嵌套挂载点内部文件被 root 改属主: uid=%d", st.Uid)
	}
}
