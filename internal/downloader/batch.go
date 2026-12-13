// Package downloader 执行有界微批次、可信完成校验和断电安全发布。
package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Downloader struct {
	DB                         *store.Store
	Sessions                   *engine.Sessions
	Roots                      []string
	Assets                     *media.Generator
	Categories                 ruleengine.CategoryConfig
	Limit, Threads, MaxRetries int
	Reserve                    uint64
	CheckInterval              time.Duration
	Hooks                      Hooks
	OnError                    func(error)
	tmp                        string
	rate                       float64
	run                        sync.Mutex
	mu                         sync.Mutex
	active                     int64
	abort                      context.CancelFunc
}

func New(db *store.Store, s *engine.Sessions, pkgVar string, roots []string) *Downloader {
	return &Downloader{DB: db, Sessions: s, Roots: roots, Assets: media.New(db, ""), tmp: filepath.Join(pkgVar, "tmp"), Limit: 2, Threads: 4, MaxRetries: 3, Reserve: 2 << 30, CheckInterval: 15 * time.Second, rate: 2 << 20}
}

func tempPath(dir string, a store.Task) string {
	_, id, _ := engine.ParsePeerKey(a.PeerKey)
	return filepath.Join(dir, fmt.Sprintf("%d_%d", id, a.MsgID))
}

func (d *Downloader) batchDir(id int64) string {
	return filepath.Join(d.tmp, fmt.Sprintf("batch_%d", id))
}

type entry struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
	File string `json:"file"`
}

type manifest struct {
	ID       int64   `json:"id"`
	Messages []entry `json:"messages"`
}

func manifests(items []engine.DownloadItem) []manifest {
	var out []manifest
	index := map[string]int{}
	for _, v := range items {
		a := v.Task
		i, ok := index[a.PeerKey]
		if !ok {
			_, raw, _ := engine.ParsePeerKey(a.PeerKey)
			i = len(out)
			index[a.PeerKey] = i
			out = append(out, manifest{ID: raw})
		}
		name := a.FileName
		if name == "" {
			name = "video.mp4"
		}
		out[i].Messages = append(out[i].Messages, entry{a.MsgID, "message", name})
	}
	return out
}

func (d *Downloader) selectItems(ctx context.Context) ([]engine.DownloadItem, error) {
	if d.Limit < 1 || d.Threads < 1 || d.CheckInterval <= 0 {
		return nil, errors.New("下载参数无效")
	}
	if e := os.MkdirAll(d.tmp, 0700); e != nil {
		return nil, e
	}
	source, e := d.volume(d.tmp)
	if e != nil {
		return nil, e
	}
	limit := max(d.Limit*2, 4)
	tasks, e := d.DB.Tasks("pending", limit*4)
	if e != nil {
		return nil, e
	}
	required := map[uint64]uint64{}
	seen := map[int64]string{}
	var items []engine.DownloadItem
	for _, a := range tasks {
		_, raw, e := engine.ParsePeerKey(a.PeerKey)
		if e != nil {
			return nil, e
		}
		if seen[raw] != "" && seen[raw] != a.PeerKey {
			continue
		}
		if n := len(items); n > 0 && (n == limit || items[0].Task.AccountID != a.AccountID || (float64(required[source.ID])+float64(a.FileSize))/d.rate > 600) {
			break
		}
		s, e := d.DB.Source(a.SourceID)
		if e != nil {
			return nil, e
		}
		v, e := d.target(ctx, s)
		reason := ""
		n := uint64(a.FileSize)
		switch {
		case d.Sessions.UserID() != a.AccountID:
			reason = "account_mismatch"
		case e != nil:
			reason = "storage_unavailable"
		case len(items) == 0 && (!d.enough(source, n) || !d.enough(v, n)):
			reason = "disk_low"
		}
		if reason != "" {
			if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.Pause(a.Fence(), reason) }); e != nil {
				return nil, e
			}
			continue
		}
		if !d.enough(source, required[source.ID]+n) || !d.enough(v, required[v.ID]+n) {
			break
		}
		required[source.ID] += n
		if v.ID != source.ID {
			required[v.ID] += n
		}
		seen[raw] = a.PeerKey
		items = append(items, engine.DownloadItem{Task: a})
	}
	return items, nil
}

func (d *Downloader) claim(ctx context.Context) (engine.DownloadBatchRequest, error) {
	r := engine.DownloadBatchRequest{Limit: d.Limit, Threads: d.Threads}
	items, e := d.selectItems(ctx)
	if e != nil || len(items) == 0 {
		return r, e
	}
	b := store.Batch{Namespace: d.Sessions.DownloadNamespace(), Status: "running"}
	docs := manifests(items)
	e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SaveBatch(&b); e != nil {
			return e
		}
		b.BatchDir = d.batchDir(b.ID)
		r.Dir = b.BatchDir
		var ids []int64
		for i, v := range items {
			if _, e := tx.StartTask(v.Task.ID, b.ID); e != nil {
				return e
			}
			a, e := tx.Task(v.Task.ID)
			if e != nil {
				return e
			}
			items[i] = engine.DownloadItem{Task: a, Path: tempPath(r.Dir, a)}
			ids = append(ids, a.ID)
		}
		for i := range docs {
			r.ManifestFiles = append(r.ManifestFiles, filepath.Join(r.Dir, fmt.Sprintf("chat_%d.json", i)))
		}
		files, _ := json.Marshal(r.ManifestFiles)
		order, _ := json.Marshal(ids)
		b.ManifestFilesJSON = string(files)
		b.TaskIDsJSON = string(order)
		return tx.SaveBatch(&b)
	})
	if e != nil {
		return r, e
	}
	r.Items = items
	if e = os.Mkdir(r.Dir, 0700); e == nil {
		for i, doc := range docs {
			data, err := json.Marshal(doc)
			if err != nil {
				e = err
				break
			}
			if e = os.WriteFile(r.ManifestFiles[i], data, 0600); e != nil {
				break
			}
		}
	}
	if e != nil {
		return r, errors.Join(e, d.interruptClaim(context.WithoutCancel(ctx), r, e))
	}
	return r, nil
}

func (d *Downloader) interruptClaim(ctx context.Context, r engine.DownloadBatchRequest, cause error) error {
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		b, e := tx.Batch(r.Items[0].Task.Fence().BatchID)
		if e != nil {
			return e
		}
		b.Status = "abandoned"
		for _, v := range r.Items {
			if errors.Is(cause, syscall.ENOSPC) {
				e = tx.Pause(v.Task.Fence(), "disk_low")
			} else {
				e = tx.Requeue(v.Task.Fence())
			}
			if e != nil && !errors.Is(e, store.ErrStale) {
				return e
			}
		}
		return tx.SaveBatch(&b)
	})
}
