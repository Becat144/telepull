package main

import (
	"testing"
)

const sampleMountInfo = `23 1 0:21 / / rw,relatime shared:1 - overlay overlay rw,lowerdir=/var/lib/docker/overlay2/l/A,upperdir=/var/lib/docker/overlay2/l/B
24 23 8:1 /data/vol /data rw,relatime - ext4 /dev/sda1 rw
25 24 8:1 /data/vol/db /data/db rw,relatime - ext4 /dev/sda1 rw
26 24 8:1 /data/vol/bind /data/logs rw,relatime - ext4 /dev/sda1 rw
27 23 0:22 / /data/media\040dir rw,relatime - tmpfs tmpfs rw
28 24 8:1 /source/with\134back /data/tdl_home rw,relatime - ext4 /dev/sda1 rw
`

func TestParseMountInfo(t *testing.T) {
	entries, err := parseMountInfo([]byte(sampleMountInfo + "\n"))
	if err != nil {
		t.Fatalf("解析 mountinfo 失败: %v", err)
	}
	if len(entries) != 6 {
		t.Fatalf("期望解析出 6 条挂载记录，实际 %d", len(entries))
	}
	if entries[2].ID != 25 || entries[2].ParentID != 24 || entries[2].Major != 8 || entries[2].Minor != 1 {
		t.Fatalf("第二条子挂载标识解析错误: %+v", entries[2])
	}
	if entries[2].Root != "/data/vol/db" || entries[2].MountPoint != "/data/db" {
		t.Fatalf("挂载源根与挂载点解析错误: %+v", entries[2])
	}
	if entries[4].MountPoint != "/data/media dir" {
		t.Fatalf("空格转义未解码: %q", entries[4].MountPoint)
	}
	if entries[5].Root != `/source/with\back` {
		t.Fatalf("反斜杠转义未解码: %q", entries[5].Root)
	}

	// 畸形行必须报错（保守拒绝，绝不静默忽略未识别的挂载边界）
	for _, bad := range []string{
		"",
		"not-a-number 1 0:21 / / rw",
		"24 23 8:1 /data /data rw",                  // 缺少 - 分隔及后续字段
		"24 23 8:x /data /data rw - ext4 dev rw",    // major:minor 非法
		"24 23 8:1 /data rw - ext4 /dev/sda1 rw",    // 字段不足
		"24 23 8:1 /data /data rw - ext4 /dev/sda1", // 尾部字段不足
	} {
		if bad == "" {
			continue // 空内容单独按空集合处理
		}
		if _, err := parseMountInfo([]byte(bad)); err == nil {
			t.Fatalf("非法 mountinfo 行未被拒绝: %q", bad)
		}
	}
	if empty, err := parseMountInfo(nil); err != nil || len(empty) != 0 {
		t.Fatalf("空 mountinfo 应返回空集合且不报错: %v %v", empty, err)
	}
}

func TestMountBoundaryBlocksSameDeviceBindMount(t *testing.T) {
	entries, err := parseMountInfo([]byte(sampleMountInfo))
	if err != nil {
		t.Fatal(err)
	}
	rootPath := "/data"
	rootMountID := uint64(24)
	rootDev := uint64(0x801) // 8:1

	// mount ID 可用场景：同设备 bind mount 的 mount ID 不同，必须被拒绝
	b := newMountBoundary(rootPath, rootMountID, rootDev, entries, nil)
	if !b.contains("/data", 24, rootDev) {
		t.Fatal("状态根目录本身应位于边界内")
	}
	if !b.contains("/data/cache/sub", 24, rootDev) {
		t.Fatal("同一挂载点内的普通子目录应位于边界内")
	}
	if b.contains("/data/db", 25, rootDev) || b.contains("/data/db/file.db", 25, rootDev) {
		t.Fatal("嵌套独立挂载点 /data/db 不应位于边界内")
	}
	if b.contains("/data/logs/app.log", 26, rootDev) {
		t.Fatal("同设备 bind mount /data/logs 必须被拒绝")
	}
	if b.contains("/data/tdl_home/key", 28, rootDev) {
		t.Fatal("同设备 bind mount /data/tdl_home 必须被拒绝")
	}
	if b.contains("/data/../outside", 24, rootDev) || b.contains("/other", 24, rootDev) {
		t.Fatal("状态目录之外的路径不应位于边界内")
	}
	// 即使 mount ID 异常相同，只要 mountinfo 标记为嵌套挂载点或 Dev 不同也必须拒绝
	if b.contains("/data/logs", 24, rootDev) {
		t.Fatal("mountinfo 已标记为挂载点的路径即使 mount ID 相同也不应通过")
	}
	if b.contains("/data/cache", 24, 0x999) {
		t.Fatal("设备号不同必须拒绝")
	}

	// mount ID 不可用（statx/fdinfo 受限）场景：依赖 mountinfo + Dev 兜底识别同设备 bind mount
	bFallback := newMountBoundary(rootPath, 0, rootDev, entries, nil)
	if !bFallback.contains("/data/cache/a", 0, rootDev) {
		t.Fatal("mount ID 不可用时，同一挂载点内路径应可通过 mountinfo+Dev 验证")
	}
	if bFallback.contains("/data/logs/app.log", 0, rootDev) || bFallback.contains("/data/db/a.db", 0, rootDev) {
		t.Fatal("mount ID 不可用时，仍必须拒绝同设备 bind mount")
	}

	// mountinfo 也不可用时：mount ID 匹配且设备号一致可保守允许；两者均不可用则必须拒绝（fail-closed）
	bNoInfo := newMountBoundary(rootPath, rootMountID, rootDev, nil, errTestMountInfo{})
	if !bNoInfo.contains("/data/cache", 24, rootDev) || bNoInfo.contains("/data/cache", 25, rootDev) {
		t.Fatal("mountinfo 不可用但 mount ID 可用时应依靠 mount ID+Dev 判定")
	}
	bBlind := newMountBoundary(rootPath, 0, rootDev, nil, errTestMountInfo{})
	if bBlind.contains("/data/cache", 0, rootDev) {
		t.Fatal("mount ID 与 mountinfo 均不可用时必须拒绝迁移（fail-closed）")
	}
}

type errTestMountInfo struct{}

func (errTestMountInfo) Error() string { return "mountinfo unavailable" }

func TestMountBoundaryRelativeResolution(t *testing.T) {
	entries, err := parseMountInfo([]byte(sampleMountInfo))
	if err != nil {
		t.Fatal(err)
	}
	b := newMountBoundary("/data", 24, 0x801, entries, nil)
	// 递归遍历相对路径拼接后判断：子目录的 mount ID 与 mountinfo 双重检查
	if !b.containsRel("logs_old/file", 24, 0x801) {
		t.Fatal("普通子文件相对路径应通过")
	}
	if b.containsRel("logs/../db/x", 26, 0x801) {
		t.Fatal("通过 .. 跳出相对目录段后若命中挂载点仍应拒绝")
	}
}
