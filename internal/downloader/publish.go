package downloader

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type interrupted struct{ error }

func (e interrupted) Unwrap() error { return e.error }

func (d *Downloader) verify(ctx context.Context, a store.Task, path string) error {
	sha, e := hashFile(path, a.FileSize)
	if e != nil {
		return e
	}
	if e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.ClearSoftPause(a.Fence()); e != nil {
			return e
		}
		return tx.Verify(a.Fence(), a.FileSize, sha)
	}); e != nil {
		return e
	}
	a, e = d.DB.Task(a.ID)
	if e != nil {
		return e
	}
	return d.finish(ctx, a, path)
}

func (d *Downloader) render(a store.Task, s store.Source) (string, error) {
	v := ruleengine.RuleResult{
		RawMessage: ruleengine.RawMessage{MsgID: a.MsgID,
			Caption:  a.Caption,
			FileName: a.FileName,
			Date:     a.MsgDate},
		PartIndex: int(a.PartIndex),
		PartTotal: int(a.PartTotal),
	}
	return ruleengine.RenderTargetPath(ruleengine.PathOptions{TargetDir: s.TargetDir, Mode: s.MediaMode, Channel: s.Title, Category: d.Categories.Classify(v.RawMessage), Template: s.NamingTemplate, Message: v, EpisodeNum: int(a.EpisodeNum)})
}

func stageName(a store.Task) string {
	return filepath.Join(filepath.Dir(a.IntendedFinalPath), fmt.Sprintf(".%s.tgdl_%d_%d.tmp", filepath.Base(a.IntendedFinalPath), a.ID, a.AttemptID))
}

func (d *Downloader) intent(ctx context.Context, a *store.Task, s store.Source) error {
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		if s.MediaMode == "tvshow" && a.EpisodeNum == 0 {
			a.SeasonYear = int64(time.Unix(a.MsgDate, 0).UTC().Year())
			n, e := tx.AssignEpisode(a.Fence(), a.SeasonYear)
			if e != nil {
				return e
			}
			a.EpisodeNum = n
		}
		p, e := d.render(*a, s)
		if e != nil {
			return e
		}
		a.IntendedFinalPath = p
		a.StagingPath = stageName(*a)
		a.PublishState = "intent_persisted"
		return tx.SetIntent(a.Fence(), p, a.StagingPath, 0)
	})
}

func (d *Downloader) conflict(ctx context.Context, a *store.Task, base string, n int) error {
	ext := filepath.Ext(base)
	suffix := fmt.Sprintf("_%d", a.MsgID)
	if n > 1 {
		suffix += fmt.Sprintf("_%d", n)
	}
	p := strings.TrimSuffix(base, ext) + suffix + ext
	a.IntendedFinalPath = p
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SetIntent(a.Fence(), p, a.StagingPath, 0); e != nil {
			return e
		}
		return tx.Audit(store.AuditLog{Level: "warn", Category: "publish", TaskID: &a.ID, Message: "同名文件校验不一致，已保留原文件并更新归档路径"})
	})
}

func (d *Downloader) finish(ctx context.Context, a store.Task, path string) error {
	e := d.publish(ctx, a, path)
	var stopped interrupted
	if e == nil || errors.As(e, &stopped) || errors.Is(e, store.ErrStale) || ctx.Err() != nil {
		return e
	}
	return errors.Join(e, d.DB.Write(ctx, func(tx *store.Tx) error {
		if errors.Is(e, errUnavailable) {
			return tx.StorageUnavailable(a.Fence())
		}
		if errors.Is(e, syscall.ENOSPC) {
			return tx.Pause(a.Fence(), "disk_low")
		}
		return tx.Fail(a.Fence(), "publish", e.Error())
	}))
}

func (d *Downloader) publish(ctx context.Context, a store.Task, path string) error {
	s, e := d.DB.Source(a.SourceID)
	if e != nil {
		return e
	}
	if _, e = d.target(ctx, s); e != nil {
		return errors.Join(errUnavailable, e)
	}
	if a.PublishState == "verified" {
		if e = d.intent(ctx, &a, s); e != nil {
			return e
		}
	}
	dir := filepath.Dir(a.IntendedFinalPath)
	if e = guardDir(dir, s.TargetDir); e != nil {
		return e
	}
	if e = os.MkdirAll(dir, 0750); e != nil {
		return e
	}
	if e = guardDir(dir, s.TargetDir); e != nil {
		return e
	}
	base, e := d.render(a, s)
	if e != nil {
		return e
	}
	if filepath.Dir(base) != dir {
		return errors.New("源的归档布局已变化，请核对意图路径")
	}
	if e = d.sync(path, false); e != nil {
		return e
	}
	for n := 1; ; n++ {
		if n > 100 {
			return errors.New("同名冲突次数过多")
		}
		cur, e := d.DB.Task(a.ID)
		if e != nil {
			return e
		}
		if cur.Fence() != a.Fence() || cur.Status != "moving" || cur.IntendedFinalPath != a.IntendedFinalPath {
			return store.ErrStale
		}
		e = d.rename(path, a.IntendedFinalPath)
		if errors.Is(e, syscall.EXDEV) && path != a.StagingPath {
			if e = d.copyStage(a, path); e != nil {
				return e
			}
			path = a.StagingPath
			e = d.rename(path, a.IntendedFinalPath)
		}
		if errors.Is(e, os.ErrExist) {
			if ok, _ := matches(a, a.IntendedFinalPath); ok {
				if e = d.sync(a.IntendedFinalPath, false); e != nil {
					return e
				}
				break
			}
			if e = d.conflict(ctx, &a, base, n); e != nil {
				return e
			}
			continue
		}
		if e != nil {
			return e
		}
		if d.Hooks.AfterRename != nil {
			if e = d.Hooks.AfterRename(a); e != nil {
				return interrupted{e}
			}
		}
		break
	}
	return d.published(ctx, a, filepath.Dir(path))
}

func guardDir(dir, root string) error {
	real, e := config.ValidateAllowedPath(dir, []string{root})
	if e != nil {
		return e
	}
	if filepath.Clean(dir) != real {
		return errors.New("拒绝通过链接写入归档目录")
	}
	return nil
}

func (d *Downloader) published(ctx context.Context, a store.Task, origin string) error {
	dir := filepath.Dir(a.IntendedFinalPath)
	if e := d.sync(dir, true); e != nil {
		return e
	}
	if origin != "" && origin != dir {
		if e := d.sync(origin, true); e != nil {
			return e
		}
	}
	a.FinalPath = a.IntendedFinalPath
	if e := d.DB.Write(ctx, func(tx *store.Tx) error { return tx.Published(a.Fence(), a.FinalPath) }); e != nil {
		return e
	}
	return d.complete(ctx, a)
}

func (d *Downloader) complete(ctx context.Context, a store.Task) error {
	s, e := d.DB.Source(a.SourceID)
	if e != nil {
		return e
	}
	v := d.Assets.GenerateAssets(ctx, a, s)
	e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SetAssets(a.Fence(), v.NFO, v.Poster); e != nil {
			return e
		}
		if v.Warning != nil {
			return tx.Audit(store.AuditLog{Level: "warn", Category: "media", TaskID: &a.ID, Message: v.Warning.Error()})
		}
		return nil
	})
	if e != nil {
		return e
	}
	a.PublishState = "assets_done"
	if d.Hooks.BeforeCommit != nil {
		if e = d.Hooks.BeforeCommit(a); e != nil {
			return interrupted{e}
		}
	}
	if e = d.DB.Write(ctx, func(tx *store.Tx) error { return tx.Complete(a.Fence()) }); e != nil {
		return e
	}
	return d.cleanup(a)
}
