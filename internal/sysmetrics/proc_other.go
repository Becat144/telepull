//go:build !linux

package sysmetrics

import (
	"os"
	"runtime"
)

func platformReadProcess(pid int) (processCounters, error) {
	p := processCounters{Running: pid > 0, StartTime: uint64(pid)}
	if pid == os.Getpid() {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		// Sys 是 Go 运行时保留内存的近似值，并非操作系统测量的真实 RSS。
		p.RSSBytes = int64(stats.Sys)
	}
	return p, nil
}

func platformScope() string {
	return "process_only"
}
