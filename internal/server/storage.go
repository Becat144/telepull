package server

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type storageItem struct {
	volumeInfo
	Cloud bool   `json:"cloud"`
	State string `json:"state"`
}

type storageCache struct {
	mu    sync.Mutex
	busy  bool
	next  time.Time
	items []storageItem
}

// 网盘的容量查询可能阻塞，后台刷新且最多保留一个查询，不影响下载保护和总览响应。
func (c *storageCache) snapshot(volumes []volumeInfo, minFree uint64) []storageItem {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.busy && time.Now().After(c.next) {
		c.busy = true
		go func() {
			data, _ := os.ReadFile("/proc/self/mountinfo")
			items := storageItems(volumes, string(data), minFree, capacity)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.items = items
			c.next = time.Now().Add(15 * time.Second)
			c.busy = false
		}()
	}
	return c.items
}

var (
	fnCloud      = regexp.MustCompile(`^/vol0[0-9]+/([0-9]+)-[^/]+$`)
	fnUser       = regexp.MustCompile(`^/vol[1-9][0-9]*/([0-9]+)(?:/|$)`)
	fnDisk       = regexp.MustCompile(`^/vol[1-9][0-9]*$`)
	mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
)

func storageItems(volumes []volumeInfo, mounts string, minFree uint64, probe func(string) (string, uint64, uint64, error)) []storageItem {
	users := map[string]bool{}
	for _, v := range volumes {
		if m := fnUser.FindStringSubmatch(v.Path); m != nil {
			users[m[1]] = true
		}
	}
	local := map[string]bool{}
	remote := map[string]bool{}
	cloud := map[string]bool{}
	for _, line := range strings.Split(mounts, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 5 || len(fs) == 0 {
			continue
		}
		path := mountEscapes.Replace(fields[4])
		switch fs[0] {
		case "btrfs":
			local[path] = fnDisk.MatchString(path)
		case "fuse.rclone", "fuse.sshfs", "cifs", "nfs", "nfs4", "davfs", "fuse.davfs":
			remote[path] = true
			// 飞牛的网盘独立挂载，只匹配已授权目录所属用户的挂载点。
			if m := fnCloud.FindStringSubmatch(path); fs[0] == "fuse.rclone" && m != nil && users[m[1]] {
				cloud[path] = true
			}
		}
	}
	var items []storageItem
	seen := map[string]bool{}
	for _, v := range volumes {
		mount := v.Path
		for mount != "" && !remote[mount] && !local[mount] {
			i := strings.LastIndexByte(mount, '/')
			if i < 0 {
				break
			}
			mount = mount[:i]
		}
		if remote[mount] {
			cloud[mount] = true
			continue
		}
		// 同一 Btrfs 卷下的不同子卷可能有不同的文件系统标识。
		if local[mount] && v.Total > 0 {
			v.Path = mount
		}
		if seen[v.Path] {
			continue
		}
		seen[v.Path] = true
		item := storageItem{volumeInfo: v}
		if v.Total == 0 || v.Free > v.Total {
			item.State = "error"
		}
		items = append(items, item)
	}
	for path := range cloud {
		_, free, total, err := probe(path)
		item := storageItem{volumeInfo: volumeInfo{Path: path}, Cloud: true}
		switch {
		case err != nil:
			item.State = "error"
		case total == 0 || free > total || (total == 1<<50 && free == total):
			// rclone 无法获取配额时可能返回空的 1 PiB 卷。
			item.State = "unknown"
		default:
			item.Free, item.Total, item.Warning = free, total, free <= minFree
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Cloud != items[j].Cloud {
			return items[i].Cloud
		}
		return items[i].Path < items[j].Path
	})
	return items
}
