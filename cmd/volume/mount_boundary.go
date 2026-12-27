package main

import (
	"errors"
	"fmt"
	pathpkg "path"
	"strconv"
	"strings"
)

// mountEntry 对应 /proc/self/mountinfo 的单条记录。
type mountEntry struct {
	ID         uint64
	ParentID   uint64
	Major      uint64
	Minor      uint64
	Root       string
	MountPoint string
}

// parseMountInfo 解析 mountinfo，任何非空畸形行都返回错误，避免漏判挂载点。
func parseMountInfo(data []byte) ([]mountEntry, error) {
	var out []mountEntry
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, " - ")
		if len(parts) != 2 {
			return nil, fmt.Errorf("mountinfo 行缺少 - 分隔符: %q", line)
		}
		left := strings.Fields(parts[0])
		right := strings.Fields(parts[1])
		if len(left) < 6 || len(right) < 3 {
			return nil, fmt.Errorf("mountinfo 字段不完整: %q", line)
		}
		id, err1 := strconv.ParseUint(left[0], 10, 64)
		parentID, err2 := strconv.ParseUint(left[1], 10, 64)
		majorStr, minorStr, ok := strings.Cut(left[2], ":")
		major, err3 := strconv.ParseUint(majorStr, 10, 64)
		minor, err4 := strconv.ParseUint(minorStr, 10, 64)
		root, err5 := unescapeMountField(left[3])
		mp, err6 := unescapeMountField(left[4])
		if !ok || err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			return nil, fmt.Errorf("mountinfo 字段解析失败: %q", line)
		}
		if !pathpkg.IsAbs(root) || !pathpkg.IsAbs(mp) {
			return nil, fmt.Errorf("mountinfo 路径必须为绝对路径: %q", line)
		}
		out = append(out, mountEntry{
			ID: id, ParentID: parentID, Major: major, Minor: minor,
			Root: pathpkg.Clean(root), MountPoint: pathpkg.Clean(mp),
		})
	}
	return out, nil
}

func unescapeMountField(s string) (string, error) {
	if !strings.Contains(s, `\`) {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+3 >= len(s) {
			return "", errors.New("挂载路径转义序列不完整")
		}
		v, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			return "", err
		}
		b.WriteByte(byte(v))
		i += 3
	}
	return b.String(), nil
}

// mountBoundary 限定状态目录迁移范围：只处理根挂载点内、同一设备且不位于任何嵌套挂载点的路径。
// 支持 mount ID（statx / fdinfo）与 mountinfo + st.Dev 双重校验。
type mountBoundary struct {
	rootPath    string
	rootMountID uint64
	rootDev     uint64
	nestedMnts  []string
	infoOK      bool
}

func newMountBoundary(rootPath string, rootMountID, rootDev uint64, entries []mountEntry, infoErr error) *mountBoundary {
	root := pathpkg.Clean(strings.TrimSpace(rootPath))
	b := &mountBoundary{
		rootPath:    root,
		rootMountID: rootMountID,
		rootDev:     rootDev,
		infoOK:      infoErr == nil,
	}
	if b.infoOK {
		seen := map[string]bool{}
		for _, e := range entries {
			mp := e.MountPoint
			if mp == root || seen[mp] {
				continue
			}
			if pathWithin(mp, root) {
				seen[mp] = true
				b.nestedMnts = append(b.nestedMnts, mp)
			}
		}
	}
	return b
}

func pathWithin(target, root string) bool {
	if target == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return strings.HasPrefix(target, prefix)
}

func (b *mountBoundary) contains(absPath string, mntID, dev uint64) bool {
	if b == nil {
		return false
	}
	clean := pathpkg.Clean(absPath)
	if !pathWithin(clean, b.rootPath) || dev != b.rootDev {
		return false
	}
	if b.infoOK {
		// mountinfo 可用：任何位于嵌套挂载点（含同设备 bind mount）内的路径一律拒绝。
		for _, mp := range b.nestedMnts {
			if pathWithin(clean, mp) {
				return false
			}
		}
		// 若同时拿到了 mount ID，也要求与根挂载 ID 一致。
		return b.rootMountID == 0 || mntID == 0 || mntID == b.rootMountID
	}
	// mountinfo 不可用时退回 mount ID + 设备号严格比对；两者均缺失则保守拒绝。
	return b.rootMountID != 0 && mntID != 0 && mntID == b.rootMountID
}

// containsRel 判断相对 rootPath 的子路径（先规范化 .. 再检查，绝不逃逸）。
func (b *mountBoundary) containsRel(rel string, mntID, dev uint64) bool {
	if b == nil || strings.HasPrefix(rel, "/") {
		return false
	}
	return b.contains(pathpkg.Join(b.rootPath, rel), mntID, dev)
}
