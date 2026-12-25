//go:build !linux

package proxy

func readProcessRSSBytes(int) int64 {
	return 0
}
