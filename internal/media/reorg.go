package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// ReorgSummary 汇总一次已归档文件整理的结果。
type ReorgSummary struct {
	Renamed   int      `json:"renamed"`
	Refreshed int      `json:"refreshed"`
	Skipped   int      `json:"skipped"`
	Notes     []string `json:"notes,omitempty"`
}

// Reorg 按当前命名与标签分类规则安全重命名/移动已完成的归档视频，同步更新数据库和 NFO。
func Reorg(ctx context.Context, db *store.Store, categories ruleengine.CategoryConfig, dryRun bool, logf func(string)) (ReorgSummary, error) {
	if err := categories.Validate(); err != nil {
		return ReorgSummary{}, err
	}
	tasks, err := db.CompletedTasks()
	if err != nil {
		return ReorgSummary{}, err
	}
	var res ReorgSummary
	emit := func(line string) {
		if len(res.Notes) < 100 {
			res.Notes = append(res.Notes, line)
		}
		if logf != nil {
			logf(line)
		}
	}
	for _, a := range tasks {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if a.FinalPath == "" {
			res.Skipped++
			continue
		}
		s, err := db.Source(a.SourceID)
		if err != nil || s.Deleted || s.TargetDir == "" {
			res.Skipped++
			continue
		}
		realOld, err := config.ValidateAllowedPath(a.FinalPath, []string{s.TargetDir})
		if err != nil || realOld != filepath.Clean(a.FinalPath) {
			emit(fmt.Sprintf("跳过 #%d：路径不可校验 %s", a.ID, a.FinalPath))
			res.Skipped++
			continue
		}
		info, err := os.Lstat(realOld)
		if err != nil || !info.Mode().IsRegular() || (a.VerifiedSize > 0 && info.Size() != a.VerifiedSize) {
			emit(fmt.Sprintf("跳过 #%d：源文件缺失或大小不符 %s", a.ID, realOld))
			res.Skipped++
			continue
		}
		raw := ruleengine.RawMessage{
			MsgID:    a.MsgID,
			Caption:  a.Caption,
			FileName: a.FileName,
			Date:     a.MsgDate,
		}
		newPath, err := ruleengine.RenderTargetPath(ruleengine.PathOptions{
			TargetDir:  s.TargetDir,
			Mode:       s.MediaMode,
			Channel:    s.Title,
			Category:   categories.Classify(raw),
			Template:   s.NamingTemplate,
			EpisodeNum: int(a.EpisodeNum),
			Message: ruleengine.RuleResult{
				RawMessage: raw,
				PartIndex:  int(a.PartIndex),
				PartTotal:  int(a.PartTotal),
			},
		})
		if err != nil {
			emit(fmt.Sprintf("跳过 #%d：渲染新路径失败 %v", a.ID, err))
			res.Skipped++
			continue
		}
		newPath = filepath.Clean(newPath)
		if _, err := config.ValidateAllowedPath(newPath, []string{s.TargetDir}); err != nil {
			emit(fmt.Sprintf("跳过 #%d：新路径越界 %s", a.ID, newPath))
			res.Skipped++
			continue
		}
		if newPath == realOld {
			if !dryRun {
				if err := WriteNFO(a, s); err == nil {
					res.Refreshed++
				}
			}
			continue
		}
		relOld, _ := filepath.Rel(s.TargetDir, realOld)
		relNew, _ := filepath.Rel(s.TargetDir, newPath)
		if dryRun {
			emit(fmt.Sprintf("预览 #%d: %s -> %s", a.ID, filepath.ToSlash(relOld), filepath.ToSlash(relNew)))
			res.Renamed++
			continue
		}
		if err := moveArchive(realOld, newPath, s.MediaMode); err != nil {
			emit(fmt.Sprintf("跳过 #%d：移动失败 %v", a.ID, err))
			res.Skipped++
			continue
		}
		if err := db.Write(ctx, func(tx *store.Tx) error {
			return tx.UpdateArchivedPath(a.ID, a.FinalPath, newPath)
		}); err != nil {
			_ = moveArchive(newPath, realOld, s.MediaMode)
			return res, fmt.Errorf("更新 #%d 数据库路径失败: %w", a.ID, err)
		}
		cleanupEmptyParents(filepath.Dir(realOld), s.TargetDir, s.Title)
		a.FinalPath = newPath
		if err := WriteNFO(a, s); err != nil {
			emit(fmt.Sprintf("警告 #%d：刷新 NFO 失败 %v", a.ID, err))
		}
		emit(fmt.Sprintf("已整理 #%d: %s -> %s", a.ID, filepath.ToSlash(relOld), filepath.ToSlash(relNew)))
		res.Renamed++
	}
	return res, nil
}

func moveArchive(oldPath, newPath, mode string) error {
	oldDir, newDir := filepath.Dir(oldPath), filepath.Dir(newPath)
	oldStem := strings.TrimSuffix(oldPath, filepath.Ext(oldPath))
	newStem := strings.TrimSuffix(newPath, filepath.Ext(newPath))

	if mode == "movie" && oldDir != newDir {
		if _, err := os.Lstat(newDir); !errors.Is(err, os.ErrNotExist) {
			return errors.New("目标目录已存在")
		}
		if err := os.MkdirAll(filepath.Dir(newDir), 0750); err != nil {
			return err
		}
		if err := os.Rename(oldDir, newDir); err != nil {
			return err
		}
		movedOldFile := filepath.Join(newDir, filepath.Base(oldPath))
		if movedOldFile != newPath {
			if err := os.Rename(movedOldFile, newPath); err != nil {
				_ = os.Rename(newDir, oldDir)
				return err
			}
			oldMovedNFO := strings.TrimSuffix(movedOldFile, filepath.Ext(movedOldFile)) + ".nfo"
			if oldMovedNFO != newStem+".nfo" {
				_ = os.Remove(oldMovedNFO)
			}
		}
		return nil
	}

	if _, err := os.Lstat(newPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("目标文件已存在")
	}
	if err := os.MkdirAll(newDir, 0750); err != nil {
		return err
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		return err
	}
	for _, suffix := range []string{"-poster.jpg", "-thumb.jpg"} {
		if _, err := os.Lstat(oldStem + suffix); err == nil {
			_ = os.Rename(oldStem+suffix, newStem+suffix)
		}
	}
	if oldStem+".nfo" != newStem+".nfo" {
		_ = os.Remove(oldStem + ".nfo")
	}
	return nil
}

// cleanupEmptyParents 仅清理频道目录之下遗留的空分类/旧电影目录，绝不删除频道目录和目标根目录。
func cleanupEmptyParents(dir, targetDir, channelTitle string) {
	ch, err := ruleengine.ChannelName(channelTitle)
	if err != nil {
		return
	}
	stopAt := filepath.Clean(filepath.Join(targetDir, ch))
	cur := filepath.Clean(dir)
	for cur != stopAt && strings.HasPrefix(cur, stopAt+string(filepath.Separator)) {
		if err := os.Remove(cur); err != nil {
			break
		}
		cur = filepath.Dir(cur)
	}
}
