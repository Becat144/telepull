package engine

import "errors"

// StreamCache 的容量只约束尚未释放的视频数据，不包含进程和网络缓冲区。
type StreamCache struct {
	Mode   string `json:"mode"`
	SizeMB int    `json:"size_mb"`
}

// 旧配置不含缓存选项，统一迁移至硬盘滚动缓存。
func (c StreamCache) Defaults() StreamCache {
	if c.Mode == "" {
		c.Mode = "disk"
	}
	if c.SizeMB == 0 {
		c.SizeMB = 256
		if c.Mode == "memory" {
			c.SizeMB = 16
		}
	}
	return c
}

func (c StreamCache) Validate() error {
	switch c.Mode {
	case "disk":
		if c.SizeMB < 16 || c.SizeMB > 4096 {
			return errors.New("硬盘缓存大小必须在 16 至 4096 MB 之间")
		}
	case "memory":
		if c.SizeMB < 16 || c.SizeMB > 256 {
			return errors.New("内存缓存大小必须在 16 至 256 MB 之间")
		}
	default:
		return errors.New("不支持的直传缓存模式")
	}
	return nil
}

func (c StreamCache) Bytes() int64 { return int64(c.SizeMB) << 20 }
