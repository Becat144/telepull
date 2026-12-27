//go:build !linux && !windows && !darwin

package server

import "errors"

func capacity(string) (string, uint64, uint64, error) {
	return "", 0, 0, errors.New("当前系统不支持卷容量探测")
}
