//go:build !linux && !windows

package downloader

import "errors"

func space(string) (Volume, error) {
	return Volume{}, errors.New("当前平台不支持卷空间查询")
}
