//go:build linux

package sysmetrics

import "os"

func platformReadProcess(pid int) (processCounters, error) {
	return readProcProcess("/proc", pid, int64(os.Getpagesize()), os.ReadFile)
}

func platformScope() string {
	return detectMemoryScope(os.ReadFile)
}
