//go:build !linux

package tdl

import (
	"context"
	"errors"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

func cleanStreamCaches(string) {}

func (a *Adapter) stream(context.Context, string, string, engine.DownloadBatchRequest, []string, func(engine.TaskProgress)) error {
	return errors.New("Google Drive 滚动缓存直传需要 Linux NAS")
}
