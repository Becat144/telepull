package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (d *Downloader) temp(a store.Task) string {
	if a.BatchID == nil {
		return ""
	}
	return tempPath(d.batchDir(*a.BatchID), a)
}

func removeFile(p string) error {
	if p == "" {
		return nil
	}
	e := os.Remove(p)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	return e
}

func (d *Downloader) cleanup(a store.Task) error {
	var err error
	if tmp := d.temp(a); tmp != "" {
		if _, e := os.Lstat(filepath.Dir(tmp)); e == nil {
			if e = guardDir(filepath.Dir(tmp), d.tmp); e != nil {
				return e
			}
			err = errors.Join(removeFile(tmp), removeFile(tmp+".tmp"))
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	if a.StagingPath != "" {
		s, e := d.DB.Source(a.SourceID)
		if e != nil {
			return e
		}
		if e = guardDir(filepath.Dir(a.StagingPath), a.EffectiveTargetDir(s)); e != nil {
			return e
		}
		if !strings.Contains(filepath.Base(a.StagingPath), fmt.Sprintf(".tgdl_%d_", a.ID)) || !strings.HasSuffix(a.StagingPath, ".tmp") {
			return errors.New("拒绝清理未知临时文件")
		}
		err = errors.Join(err, removeFile(a.StagingPath))
	}
	return err
}

// validBatch 逐项重建清单，缺失、顺序损坏或已换批均不得沿用原来的进度。
func (d *Downloader) validBatch(b store.Batch) bool {
	var files []string
	var ids []int64
	if b.BatchDir != d.batchDir(b.ID) || json.Unmarshal([]byte(b.ManifestFilesJSON), &files) != nil || json.Unmarshal([]byte(b.TaskIDsJSON), &ids) != nil || len(ids) == 0 {
		return false
	}
	var items []engine.DownloadItem
	for _, id := range ids {
		a, e := d.DB.Task(id)
		if e != nil || a.Fence().BatchID != b.ID {
			return false
		}
		items = append(items, engine.DownloadItem{Task: a})
	}
	docs := manifests(items)
	if len(files) != len(docs) {
		return false
	}
	for i, f := range files {
		if f != filepath.Join(b.BatchDir, fmt.Sprintf("chat_%d.json", i)) {
			return false
		}
		data, e := os.ReadFile(f)
		var doc manifest
		if e != nil || json.Unmarshal(data, &doc) != nil || !reflect.DeepEqual(doc, docs[i]) {
			return false
		}
	}
	return true
}

func (d *Downloader) cleanBatch(b store.Batch) error {
	if b.BatchDir != d.batchDir(b.ID) {
		return nil
	}
	if _, e := os.Lstat(b.BatchDir); errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e := guardDir(b.BatchDir, d.tmp); e != nil {
		return e
	}
	var files []string
	if json.Unmarshal([]byte(b.ManifestFilesJSON), &files) != nil {
		return nil
	}
	for i, p := range files {
		if p != filepath.Join(b.BatchDir, fmt.Sprintf("chat_%d.json", i)) {
			return nil
		}
	}
	entries, e := os.ReadDir(b.BatchDir)
	if e != nil {
		return e
	}
	for _, v := range entries {
		if v.IsDir() || !slices.Contains(files, filepath.Join(b.BatchDir, v.Name())) {
			return nil
		}
	}
	for _, p := range files {
		if e = removeFile(p); e != nil {
			return e
		}
	}
	return removeFile(b.BatchDir)
}

func (d *Downloader) RecoverOnStartup(ctx context.Context) error {
	d.run.Lock()
	defer d.run.Unlock()
	tasks, e := d.DB.RecoveryTasks()
	if e != nil {
		return e
	}
	cfg, e := d.driveConfig()
	if e != nil {
		return e
	}
	var available []store.Task
	blocked := map[int64]bool{}
	for _, a := range tasks {
		if a.Status == "completed" && drive.IsRemote(a.FinalPath) {
			continue
		}
		var dest string
		if a.DownloadVerifiedAt == nil {
			dest,e=d.destination(cfg,a)
			if e!=nil{return e}
		}
		if dest!="" {
			if a.Status == "downloading" || a.Status == "paused" {
				if e = d.reset(ctx, a); e != nil {
					return e
				}
			}
			continue
		}
		s, e := d.DB.Source(a.SourceID)
		if e != nil {
			return e
		}
		if _, e = d.taskTarget(ctx, a, s); e != nil {
			blocked[a.Fence().BatchID] = true
			if a.Status != "paused" && a.Status != "completed" {
				if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.StorageUnavailable(a.Fence()) }); e != nil {
					return e
				}
			}
			continue
		}
		available = append(available, a)
	}
	running, e := d.DB.Batches("running")
	if e != nil {
		return e
	}
	for _, b := range running {
		b.Status = "interrupted"
		b.InterruptedReason = "startup"
		b.CanContinue = d.validBatch(b)
		if !b.CanContinue {
			b.Status = "abandoned"
		}
		if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveBatch(&b) }); e != nil {
			return e
		}
	}
	var result error
	for _, a := range available {
		if a.Status == "pending" {
			continue
		}
		if e = d.recoverOne(ctx, a); e != nil {
			blocked[a.Fence().BatchID] = true
			result = errors.Join(result, fmt.Errorf("恢复任务 %d: %w", a.ID, e))
		}
	}
	for _, status := range []string{"completed", "interrupted", "abandoned"} {
		batches, e := d.DB.Batches(status)
		if e != nil {
			return errors.Join(result, e)
		}
		for _, b := range batches {
			if !blocked[b.ID] {
				if cleanErr := d.cleanBatch(b); cleanErr != nil {
					result = errors.Join(result, cleanErr)
				} else if b.CanContinue && !d.validBatch(b) {
					// 已转入新任务代次或移除清单后，禁止再让引擎按旧逻辑位置跳过文件。
					b.CanContinue = false
					result = errors.Join(result, d.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveBatch(&b) }))
				}
			}
		}
	}
	return result
}

func (d *Downloader) recoverOne(ctx context.Context, a store.Task) error {
	s, e := d.DB.Source(a.SourceID)
	if e != nil {
		return e
	}
	if _, e = d.taskTarget(ctx, a, s); e != nil {
		return e
	}
	if a.Status == "paused" && a.PauseReason == "storage_unavailable" {
		if a.DownloadVerifiedAt == nil && a.PublishState != "committed" {
			return d.reset(ctx, a)
		}
		if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.RestoreStorage(a.Fence()) }); e != nil {
			return e
		}
		a, e = d.DB.Task(a.ID)
		if e != nil {
			return e
		}
	}
	for _, p := range []string{a.StagingPath, a.FinalPath, a.IntendedFinalPath} {
		if p != "" {
			if e = guardDir(filepath.Dir(p), a.EffectiveTargetDir(s)); e != nil {
				// 修改来源目标后，历史归档可能已离开新目录。保留记录且不清理旧路径。
				if a.Status == "completed" {
					return d.DB.Write(ctx, func(tx *store.Tx) error {
						return tx.Audit(store.AuditLog{Level: "warn", Category: "recovery", TaskID: &a.ID, Message: "历史归档不在当前目标目录或路径不可用，已跳过清理"})
					})
				}
				return e
			}
		}
	}
	if a.Status == "completed" || a.PublishState == "committed" {
		info, e := os.Lstat(a.FinalPath)
		if e != nil || !info.Mode().IsRegular() || info.Size() != a.VerifiedSize {
			return d.DB.Write(ctx, func(tx *store.Tx) error {
				return tx.Audit(store.AuditLog{Level: "warn", Category: "recovery", TaskID: &a.ID, Message: "已归档视频缺失或大小异常，保留索引与残留文件"})
			})
		}
		return d.cleanup(a)
	}
	if a.DownloadVerifiedAt == nil {
		return d.reset(ctx, a)
	}
	if a.PublishState == "published" || a.PublishState == "assets_done" {
		if ok, e := matches(a, a.FinalPath); e != nil {
			return e
		} else if ok {
			return d.complete(ctx, a)
		}
		if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.Republish(a.Fence()) }); e != nil {
			return e
		}
		a.PublishState = "intent_persisted"
	}
	if a.PublishState == "intent_persisted" {
		if ok, e := matches(a, a.IntendedFinalPath); e != nil {
			return e
		} else if ok {
			if e = d.sync(a.IntendedFinalPath, false); e != nil {
				return e
			}
			var origin string
			if src := d.temp(a); src != "" {
				if _, err := os.Stat(filepath.Dir(src)); err == nil {
					origin = filepath.Dir(src)
				}
			}
			return d.published(ctx, a, origin)
		}
	}
	if ok, e := matches(a, a.StagingPath); e != nil {
		return e
	} else if ok {
		return d.finish(ctx, a, a.StagingPath)
	}
	src := d.temp(a)
	if ok, e := matches(a, src); e != nil {
		return e
	} else if ok {
		if e = removeFile(a.StagingPath); e != nil {
			return e
		}
		// 重试已增加代次。旧 staging 被判为不完整时，先登记新代次的路径再复制。
		if a.PublishState == "intent_persisted" && stageName(a) != a.StagingPath {
			a.StagingPath = stageName(a)
			if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.SetIntent(a.Fence(), a.IntendedFinalPath, a.StagingPath, 0) }); e != nil {
				return e
			}
		}
		return d.finish(ctx, a, src)
	}
	return d.reset(ctx, a)
}

func (d *Downloader) reset(ctx context.Context, a store.Task) error {
	if e := d.cleanup(a); e != nil {
		return e
	}
	return d.DB.Write(ctx, func(tx *store.Tx) error { return tx.RestartDownload(a.Fence()) })
}
