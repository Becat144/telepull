package server

import "testing"

func TestStorageItems(t *testing.T) {
	const mounts = `1 0 0:1 / /vol2 rw - btrfs disk rw
2 0 0:2 / /vol02/1000-1-test rw - fuse.rclone drive rw
3 0 0:3 / /vol02/1001-1-test rw - fuse.rclone drive rw`
	volumes := []volumeInfo{
		{Path: "/vol2/@appshare/tg-fnos-dl", Total: 100, Free: 64},
		{Path: "/vol2/1000/云盘/谷歌网盘", Total: 100, Free: 64},
	}
	for _, free := range []uint64{1 << 50, 80} {
		items := storageItems(volumes, mounts, 5, func(path string) (string, uint64, uint64, error) {
			if path != "/vol02/1000-1-test" {
				t.Fatalf("意外查询了 %s", path)
			}
			return "", free, 1 << 50, nil
		})
		if len(items) != 2 || !items[0].Cloud || items[1].Cloud || items[1].Path != "/vol2" || items[1].Free != 64 {
			t.Fatalf("网盘识别或本地卷合并失败 %+v", items)
		}
		if free == 1<<50 && (items[0].State != "unknown" || items[0].Total != 0) {
			t.Fatal("不能展示占位容量")
		}
		if free == 80 && (items[0].Free != free || items[0].State != "") {
			t.Fatal("真实容量未保留")
		}
	}
}
