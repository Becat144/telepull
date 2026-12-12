package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func runReorg(ctx context.Context, args []string, db *store.Store, out io.Writer) error {
	dryRun := false
	for _, a := range args {
		if a == "--dry-run" {
			dryRun = true
		} else {
			return errors.New("用法 tg-fnos-dl reorg [--dry-run]")
		}
	}
	tasks, err := db.CompletedTasks()
	if err != nil {
		return err
	}
	var renamed, refreshed, skipped int
	for _, a := range tasks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if a.FinalPath == "" {
			skipped++
			continue
		}
		s, err := db.Source(a.SourceID)
		if err != nil || s.Deleted || s.TargetDir == "" {
			skipped++
			continue
		}
		realOld, err := config.ValidateAllowedPath(a.FinalPath, []string{s.TargetDir})
		if err != nil || realOld != filepath.Clean(a.FinalPath) {
			fmt.Fprintf(out, "跳过 #%d：路径不可校验 %s\n", a.ID, a.FinalPath)
			skipped++
			continue
		}
		info, err := os.Lstat(realOld)
		if err != nil || !info.Mode().IsRegular() || (a.VerifiedSize > 0 && info.Size() != a.VerifiedSize) {
			fmt.Fprintf(out, "跳过 #%d：源文件缺失或大小不符 %s\n", a.ID, realOld)
			skipped++
			continue
		}
		newPath, err := ruleengine.RenderTargetPath(ruleengine.PathOptions{
			TargetDir:  s.TargetDir,
			Mode:       s.MediaMode,
			Channel:    s.Title,
			Template:   s.NamingTemplate,
			EpisodeNum: int(a.EpisodeNum),
			Message: ruleengine.RuleResult{
				RawMessage: ruleengine.RawMessage{
					MsgID:    a.MsgID,
					Caption:  a.Caption,
					FileName: a.FileName,
					Date:     a.MsgDate,
				},
				PartIndex: int(a.PartIndex),
				PartTotal: int(a.PartTotal),
			},
		})
		if err != nil {
			fmt.Fprintf(out, "跳过 #%d：渲染新路径失败 %v\n", a.ID, err)
			skipped++
			continue
		}
		newPath = filepath.Clean(newPath)
		if _, err := config.ValidateAllowedPath(newPath, []string{s.TargetDir}); err != nil {
			fmt.Fprintf(out, "跳过 #%d：新路径越界 %s\n", a.ID, newPath)
			skipped++
			continue
		}
		if newPath == realOld {
			if !dryRun {
				if err := media.WriteNFO(a, s); err == nil {
					refreshed++
				}
			}
			continue
		}
		if dryRun {
			fmt.Fprintf(out, "预览 #%d: %s -> %s\n", a.ID, filepath.Base(realOld), filepath.Base(newPath))
			renamed++
			continue
		}
		if err := moveArchive(realOld, newPath, s.MediaMode); err != nil {
			fmt.Fprintf(out, "跳过 #%d：移动失败 %v\n", a.ID, err)
			skipped++
			continue
		}
		if err := db.Write(ctx, func(tx *store.Tx) error {
			return tx.UpdateArchivedPath(a.ID, a.FinalPath, newPath)
		}); err != nil {
			// 数据库未更新则尝试回滚文件系统移动，保持一致性。
			_ = moveArchive(newPath, realOld, s.MediaMode)
			return fmt.Errorf("更新 #%d 数据库路径失败: %w", a.ID, err)
		}
		a.FinalPath = newPath
		if err := media.WriteNFO(a, s); err != nil {
			fmt.Fprintf(out, "警告 #%d：刷新 NFO 失败 %v\n", a.ID, err)
		}
		fmt.Fprintf(out, "已整理 #%d: %s -> %s\n", a.ID, filepath.Base(realOld), filepath.Base(newPath))
		renamed++
	}
	fmt.Fprintf(out, "整理完成：重命名 %d 项，刷新 NFO %d 项，跳过 %d 项。\n", renamed, refreshed, skipped)
	return nil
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
