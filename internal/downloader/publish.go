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
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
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
	category := a.ResolvedCategory
	if category == "" && a.MatchedRuleName == "" && s.RoutingRulesJSON == "" {
		category = d.Categories.Classify(v.RawMessage)
	}
	return ruleengine.RenderTargetPath(ruleengine.PathOptions{
		TargetDir:  a.EffectiveTargetDir(s),
		Mode:       a.EffectiveMediaMode(s),
		Channel:    s.Title,
		Category:   category,
		Template:   a.EffectiveTemplate(s),
		Message:    v,
		EpisodeNum: int(a.EpisodeNum),
	})
}

func stageName(a store.Task) string {
	return filepath.Join(filepath.Dir(a.IntendedFinalPath), fmt.Sprintf(".%s.tgdl_%d_%d.tmp", filepath.Base(a.IntendedFinalPath), a.ID, a.AttemptID))
}

func (d *Downloader) intent(ctx context.Context, a *store.Task, s store.Source) error {
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		if a.EffectiveMediaMode(s) == "tvshow" && a.EpisodeNum == 0 {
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
	targetRoot := a.EffectiveTargetDir(s)
	if _, e = d.taskTarget(ctx, a, s); e != nil {
		return errors.Join(errUnavailable, e)
	}
	if a.PublishState == "verified" {
		if e = d.intent(ctx, &a, s); e != nil {
			return e
		}
	}
	dir := filepath.Dir(a.IntendedFinalPath)
	if e = guardDir(dir, targetRoot); e != nil {
		return e
	}
	// 大文件复制期间可能掉线，创建目录、写入暂存文件及发布前都复核挂载。
	root, e := config.ValidateAllowedPath(targetRoot, d.Roots)
	if e != nil {
		return errors.Join(errUnavailable, e)
	}
	bound, e := d.DB.Setting("storage_volume:" + root)
	if e != nil {
		return errors.Join(errUnavailable, e)
	}
	checkMount := func() error {
		identity, err := d.probeMount(root)
		if err != nil {
			return errors.Join(errUnavailable, err)
		}
		if (identity != "" || strings.HasPrefix(bound.Value, "mount:")) && bound.Value != "mount:"+identity {
			return errUnavailable
		}
		return nil
	}
	if e = checkMount(); e != nil {
		return e
	}
	if e = config.EnsureSharedDir(dir, root); e != nil {
		return e
	}
	if e = guardDir(dir, targetRoot); e != nil {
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
	var orig store.Task
	if a.RedownloadStrategy == "overwrite" && a.ReplacesTaskID != nil {
		orig, _ = d.DB.Task(*a.ReplacesTaskID)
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
		if e = checkMount(); e != nil {
			return e
		}
		e = d.rename(path, a.IntendedFinalPath)
		if errors.Is(e, syscall.EXDEV) && path != a.StagingPath {
			if e = checkMount(); e != nil {
				return e
			}
			if e = d.copyStage(a, path); e != nil {
				return e
			}
			path = a.StagingPath
			if e = checkMount(); e != nil {
				return e
			}
			e = d.rename(path, a.IntendedFinalPath)
		}
		if errors.Is(e, os.ErrExist) {
			if ok, _ := matches(a, a.IntendedFinalPath); ok {
				if e = d.sync(a.IntendedFinalPath, false); e != nil {
					return e
				}
				break
			}
			if a.RedownloadStrategy == "overwrite" && orig.ID > 0 && filepath.Clean(orig.FinalPath) == filepath.Clean(a.IntendedFinalPath) {
				if path != a.StagingPath {
					if e = checkMount(); e != nil {
						return e
					}
					if e = d.copyStage(a, path); e != nil {
						return e
					}
					path = a.StagingPath
				}
				if fi, stErr := os.Lstat(a.IntendedFinalPath); stErr == nil && fi.Mode().IsRegular() {
					if e = checkMount(); e != nil {
						return e
					}
					if e = os.Rename(path, a.IntendedFinalPath); e != nil {
						return e
					}
					if e = d.sync(a.IntendedFinalPath, false); e != nil {
						return e
					}
					break
				}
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
	_ = config.EnsureSharedFile(a.IntendedFinalPath)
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
	warnStr := ""
	if v.Warning != nil {
		warnStr = v.Warning.Error()
	}
	e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.SetAssetsWithWarning(a.Fence(), v.NFO, v.Poster, warnStr); e != nil {
			return e
		}
		if v.Warning != nil {
			return tx.Audit(store.AuditLog{Level: "warn", Category: "media", TaskID: &a.ID, Message: warnStr})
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
	if e = d.DB.Write(ctx, func(tx *store.Tx) error {
		if err := tx.Complete(a.Fence()); err != nil {
			return err
		}
		return tx.DeleteSetting(drive.BindingKey(a.ID))
	}); e != nil {
		return e
	}
	if a.RedownloadStrategy == "overwrite" && a.ReplacesTaskID != nil {
		if orig, err := d.DB.Task(*a.ReplacesTaskID); err == nil && orig.FinalPath != "" && filepath.Clean(orig.FinalPath) != filepath.Clean(a.FinalPath) {
			_, _ = media.RemoveTaskFiles(orig, s, d.Roots)
		}
	}
	d.publishSecondaryHardlinks(a, s)
	if d.OnTaskCompleted != nil {
		if latest, err := d.DB.Task(a.ID); err == nil {
			d.OnTaskCompleted(latest, s)
		}
	}
	return d.cleanup(a)
}

func (d *Downloader) publishSecondaryHardlinks(a store.Task, s store.Source) {
	srcCfg, err := ruleengine.ParseSourceRouting(s.RoutingRulesJSON)
	if err != nil {
		return
	}
	eff := ruleengine.EffectiveRouting(srcCfg, d.GlobalRouting)
	if eff.MultiMatchPolicy != "hardlink_all" {
		return
	}
	raw := ruleengine.RawMessage{
		MsgID:       a.MsgID,
		Caption:     a.Caption,
		FileName:    a.FileName,
		Date:        a.MsgDate,
		Size:        a.FileSize,
		DurationSec: a.DurationSec,
		Width:       int(a.Width),
		Height:      int(a.Height),
	}
	dec := ruleengine.EvaluateRouting(raw, nil, eff)
	for _, route := range dec.SecondaryRoutes {
		targetDir := s.TargetDir
		if route.TargetDir != "" {
			targetDir = route.TargetDir
		}
		if _, err := config.ValidateAllowedPath(targetDir, d.Roots); err != nil {
			continue
		}
		mode := a.EffectiveMediaMode(s)
		if route.MediaMode != "" && (route.MediaMode != "tvshow" || a.EpisodeNum > 0) {
			mode = route.MediaMode
		}
		tpl := a.EffectiveTemplate(s)
		if route.NamingTemplate != "" {
			tpl = route.NamingTemplate
		}
		secPath, err := ruleengine.RenderTargetPath(ruleengine.PathOptions{
			TargetDir:  targetDir,
			Mode:       mode,
			Channel:    s.Title,
			Category:   route.CategorySubdir,
			Template:   tpl,
			EpisodeNum: int(a.EpisodeNum),
			Message: ruleengine.RuleResult{
				RawMessage: raw,
				PartIndex:  int(a.PartIndex),
				PartTotal:  int(a.PartTotal),
			},
		})
		if err != nil || filepath.Clean(secPath) == filepath.Clean(a.FinalPath) {
			continue
		}
		secDir := filepath.Dir(secPath)
		if guardDir(secDir, targetDir) != nil || config.EnsureSharedDir(secDir, targetDir) != nil || guardDir(secDir, targetDir) != nil {
			continue
		}
		if err := os.Link(a.FinalPath, secPath); err == nil {
			clone := a
			clone.FinalPath = secPath
			clone.ResolvedMediaMode = mode
			clone.ResolvedCategory = route.CategorySubdir
			_ = media.WriteNFO(clone, s)
		}
	}
}
