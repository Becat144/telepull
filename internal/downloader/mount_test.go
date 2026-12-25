package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestMountProtection(t *testing.T) {
	local := "1 0 1:1 / / rw - ext4 /dev/sda rw\n"
	remote := "2 1 0:1 / /vol02/1000-1-abc rw - fuse.rclone drive: rw\n"
	root := "/vol02/1000-1-abc/video"
	if _, err := mountIdentity(root, []byte(local)); err == nil {
		t.Fatal("首次使用时挂载缺失")
	}
	identity, err := mountIdentity(root, []byte(local+remote))
	if err != nil || identity == "" {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir := t.TempDir()
	d := Downloader{DB: db, Roots: []string{dir}}
	current := identity
	d.Hooks.Mount = func(string) (string, error) { return current, nil }
	for _, m := range []string{identity, "", "other", identity} {
		current = m
		_, err = d.targetDir(context.Background(), dir)
		if (err == nil) != (m == identity) {
			t.Fatalf("挂载状态 %q: %v", m, err)
		}
	}
}

func TestStatRenameMoveNoReplace(t *testing.T) {
	dir := t.TempDir()
	src1 := filepath.Join(dir, "stage1.tmp")
	src2 := filepath.Join(dir, "stage2.tmp")
	dst := filepath.Join(dir, "final.mp4")
	if err := os.WriteFile(src1, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := statRenameMove(src1, dst); err != nil {
		t.Fatalf("首次发布失败: %v", err)
	}
	if err := statRenameMove(src2, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("同名冲突应返回 os.ErrExist，实际: %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "first" {
		t.Fatalf("同名冲突不应覆盖原文件: %q %v", string(b), err)
	}
}

func TestMountedCloudDownloadTransfer(t *testing.T) {
	f := setup(t, 1)
	local := "1 0 1:1 / / rw - ext4 /dev/sda rw\n"
	remote := "2 1 0:1 / /vol02/1000-1-abc rw - fuse.rclone drive: rw\n"
	identity, err := mountIdentity("/vol02/1000-1-abc/video", []byte(local+remote))
	if err != nil || identity == "" {
		t.Fatalf("解析挂载身份失败: %v", err)
	}

	currentMount := identity
	f.Hooks.Mount = func(string) (string, error) {
		if currentMount == "" {
			return "", errors.New("挂载盘未就绪，已阻止写入本地目录")
		}
		return currentMount, nil
	}
	// 模拟无配额信息的 rclone/WebDAV 挂载盘（Free=0 但 UnknownQuota=true），不应误报 disk_low
	f.Hooks.Space = func(p string) (Volume, error) {
		if p == f.tmp {
			return Volume{ID: 1, Free: 1 << 40}, nil
		}
		return Volume{ID: 99, Free: 0, UnknownQuota: true}, nil
	}
	// 模拟本地临时目录 -> 挂载网盘跨设备 EXDEV，并在同挂载盘内使用 stat+rename（不支持硬链接的 FUSE）
	var crossCopyTriggered bool
	f.Hooks.Publish = func(from, to string) error {
		if filepath.Dir(from) != filepath.Dir(to) {
			crossCopyTriggered = true
			return syscall.EXDEV
		}
		return statRenameMove(from, to)
	}

	if err := f.RunOnce(ctx); err != nil {
		t.Fatalf("挂载网盘下载传输失败: %v", err)
	}
	if !crossCopyTriggered {
		t.Fatal("未触发跨设备暂存复制流程")
	}
	a := f.task(1)
	if a.Status != "completed" || a.FinalPath == "" {
		t.Fatalf("任务未完成归档: %+v", a)
	}
	info, err := os.Stat(a.FinalPath)
	if err != nil || info.Size() != a.FileSize {
		t.Fatalf("挂载网盘最终文件校验失败: err=%v info=%v", err, info)
	}
	if _, err := os.Stat(a.StagingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("挂载网盘暂存文件未清理: %v", err)
	}
}

func TestMountedCloudDisconnectAndResume(t *testing.T) {
	f := setup(t, 1)
	local := "1 0 1:1 / / rw - ext4 /dev/sda rw\n"
	remote := "2 1 0:1 / /vol02/1000-1-abc rw - fuse.rclone drive: rw\n"
	identity, err := mountIdentity("/vol02/1000-1-abc/video", []byte(local+remote))
	if err != nil || identity == "" {
		t.Fatal(err)
	}

	online := true
	f.Hooks.Mount = func(string) (string, error) {
		if !online {
			return "", errors.New("挂载盘未就绪")
		}
		return identity, nil
	}
	f.Hooks.Space = func(p string) (Volume, error) {
		if p == f.tmp {
			return Volume{ID: 1, Free: 1 << 40}, nil
		}
		return Volume{ID: 99, Free: 0, UnknownQuota: true}, nil
	}
	// 在发布阶段模拟挂载盘掉线
	dropOnce := true
	f.Hooks.Publish = func(from, to string) error {
		if dropOnce {
			dropOnce = false
			online = false
			return syscall.EXDEV
		}
		if filepath.Dir(from) != filepath.Dir(to) {
			return syscall.EXDEV
		}
		return statRenameMove(from, to)
	}

	if err := f.RunOnce(ctx); !errors.Is(err, errUnavailable) {
		t.Fatalf("挂载盘掉线时应返回 storage_unavailable，实际: %v", err)
	}
	if a := f.task(1); a.Status != "paused" || a.PauseReason != "storage_unavailable" {
		t.Fatalf("挂载盘掉线后任务状态异常: %+v", a)
	}

	// 挂载盘恢复后自动续传完成发布
	online = true
	if err := f.ResumeAvailable(ctx); err != nil {
		t.Fatalf("挂载恢复自动唤醒失败: %v", err)
	}
	if err := f.RecoverOnStartup(ctx); err != nil {
		t.Fatalf("挂载恢复后接续发布失败: %v", err)
	}
	if a := f.task(1); a.Status != "completed" || a.FinalPath == "" {
		t.Fatalf("恢复后未完成传输: %+v", a)
	}
}
