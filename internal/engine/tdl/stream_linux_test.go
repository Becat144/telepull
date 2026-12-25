package tdl

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestStreamCleanupRespectsLock(t *testing.T) {
	root := t.TempDir()
	dir, err := streamDir(root, "disk")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir.Name(), "1_42.tmp")
	if err = os.WriteFile(path, []byte("缓存"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanStreamCaches(root)
	if _, err = os.Stat(path); err != nil {
		t.Fatal("误删使用中的缓存")
	}
	dir.Close()
	cleanStreamCaches(root)
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("未清理残留缓存")
	}
}

// 故意禁用提前暂停，让失速的生产者直接触碰内核写入边界。
func TestCacheWriteLimit(t *testing.T) {
	target := filepath.Join(t.TempDir(), "limited")
	w := writeWindow{size: 16 << 20}
	cmd := exec.Command("/bin/sh", "-c", `exec dd if=/dev/zero of="$1" bs=1048576 count=32`, "test", target)
	if err := w.run(cmd); err == nil {
		t.Fatal("不应允许写入超过上限")
	}
	info, e := os.Stat(target)
	if e != nil || info.Size() != w.size {
		t.Fatalf("内核未严格限制写入 %v %v", info, e)
	}
}

// 模拟固定版本 tdl 的单线程顺序写入和完成改名；慢消费者必须在改名前收到第一块。
func TestStreamLinux(t *testing.T) {
	for _, mode := range []string{"disk", "memory"} {
		t.Run(mode, func(t *testing.T) { testStreamMode(t, mode) })
	}
}
func testStreamMode(t *testing.T, mode string) {
	root := t.TempDir()
	bin := filepath.Join(root, "tdl")
	script := `#!/bin/sh
set -eu
while [ "$1" != "-d" ]; do shift; done
cd "$2"
dd if=/dev/zero of=1_2.tmp bs=1048576 count=5 2>/dev/null
while [ ! -f started ]; do sleep 0.05; done
rm started
i=0
while [ "$i" -lt 20 ]; do
dd if=/dev/zero bs=1048576 count=1 2>/dev/null >>1_2.tmp
sleep 0.01
i=$((i+1))
done
printf x >>1_2.tmp
mv 1_2.tmp 1_2
`
	if e := os.WriteFile(bin, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	a := &Adapter{cfg: config.Config{PkgVar: root, TDLBin: bin}, checked: true}
	slot, e := streamDir(root, mode)
	if e != nil {
		t.Fatal(e)
	}
	dir := slot.Name()
	slot.Close()
	defer os.Remove(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	size := int64(25<<20) + 1
	item := engine.DownloadItem{Task: store.Task{ID: 1, FileSize: size}, Path: filepath.Join(root, "1_2")}
	var n int64
	r := engine.DownloadBatchRequest{Cache: engine.StreamCache{Mode: mode, SizeMB: 16}, Items: []engine.DownloadItem{item}, Stream: func(_ context.Context, b []byte) error {
		if n == 0 {
			if e := os.WriteFile(filepath.Join(dir, "started"), nil, 0600); e != nil {
				return e
			}
			time.Sleep(350 * time.Millisecond)
			info, err := os.Stat(filepath.Join(dir, "1_2.tmp"))
			if err != nil || info.Size() > 16<<20 {
				t.Fatal("慢上传时下载未受限", err)
			}
		}
		n += int64(len(b))
		if n == size && (len(b) != 1 || b[0] != 'x') {
			t.Error("尾块错误")
		}
		return nil
	}}
	if e = a.stream(ctx, "download", "", r, []string{"dl", "-d", root}, nil); e != nil {
		t.Fatal(e)
	}
	if n != size {
		t.Fatal(n)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("直传临时文件未清理")
	}
}
