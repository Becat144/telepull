package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const (
	maxReorgNotes = 100
	maxReorgItems = 500
)

// ReorgRuleStat 汇总单条规则（或兜底/跳过分类）在本次整理中的命中与执行统计。
type ReorgRuleStat struct {
	RuleName  string `json:"rule_name"`
	Category  string `json:"category,omitempty"`
	Action    string `json:"action"`
	Matched   int    `json:"matched"`
	Renamed   int    `json:"renamed"`
	Refreshed int    `json:"refreshed"`
	Unchanged int    `json:"unchanged"`
	Skipped   int    `json:"skipped"`
}

// ReorgItemRecord 记录单个已下载文件在规则匹配与整理过程中的明细。
type ReorgItemRecord struct {
	TaskID          int64    `json:"task_id"`
	SourceID        int64    `json:"source_id"`
	SourceTitle     string   `json:"source_title,omitempty"`
	MsgID           int64    `json:"msg_id"`
	FileName        string   `json:"file_name,omitempty"`
	Status          string   `json:"status"`
	RuleName        string   `json:"rule_name,omitempty"`
	MatchedTags     []string `json:"matched_tags,omitempty"`
	EffectiveTags   []string `json:"effective_tags,omitempty"`
	Category        string   `json:"category,omitempty"`
	MediaMode       string   `json:"media_mode,omitempty"`
	OldPath         string   `json:"old_path,omitempty"`
	NewPath         string   `json:"new_path,omitempty"`
	Reason          string   `json:"reason,omitempty"`
	MetadataUpdated bool     `json:"metadata_updated,omitempty"`
	NFORefreshed    bool     `json:"nfo_refreshed,omitempty"`
}

// ReorgSummary 汇总一次已归档文件整理的结果。
type ReorgSummary struct {
	Total     int               `json:"total"`
	Renamed   int               `json:"renamed"`
	Refreshed int               `json:"refreshed"`
	Unchanged int               `json:"unchanged"`
	Skipped   int               `json:"skipped"`
	DryRun    bool              `json:"dry_run"`
	Truncated bool              `json:"truncated,omitempty"`
	RuleStats []ReorgRuleStat   `json:"rule_stats,omitempty"`
	Items     []ReorgItemRecord `json:"items,omitempty"`
	Notes     []string          `json:"notes,omitempty"`
}

// Reorg 按当前命名与标签分类规则安全重命名/移动已完成的归档视频，同步更新数据库和 NFO。
func Reorg(ctx context.Context, db *store.Store, categories ruleengine.CategoryConfig, dryRun bool, logf func(string)) (ReorgSummary, error) {
	if err := categories.Validate(); err != nil {
		return ReorgSummary{}, err
	}
	return ReorgWithRouting(ctx, db, 0, ruleengine.RoutingFromCategories(categories), nil, dryRun, logf)
}

// ReorgWithRouting 支持按订阅源与新版 #标签 智能路由规则预览及整理已归档视频。
func ReorgWithRouting(ctx context.Context, db *store.Store, sourceID int64, globalRouting ruleengine.RoutingConfig, allowedRoots []string, dryRun bool, logf func(string)) (ReorgSummary, error) {
	if err := globalRouting.Validate(); err != nil {
		return ReorgSummary{}, err
	}
	tasks, err := db.CompletedTasksBySource(sourceID)
	if err != nil {
		return ReorgSummary{}, err
	}
	res := ReorgSummary{
		Total:  len(tasks),
		DryRun: dryRun,
	}
	statIdx := make(map[string]int)
	emit := func(line string) {
		if line == "" {
			return
		}
		if len(res.Notes) < maxReorgNotes {
			res.Notes = append(res.Notes, line)
		}
		if logf != nil {
			logf(line)
		}
	}
	record := func(item ReorgItemRecord, statRule, statCat, statAction, note string) {
		key := statAction + "\x00" + statRule + "\x00" + statCat
		idx, ok := statIdx[key]
		if !ok {
			idx = len(res.RuleStats)
			statIdx[key] = idx
			res.RuleStats = append(res.RuleStats, ReorgRuleStat{
				RuleName: statRule,
				Category: statCat,
				Action:   statAction,
			})
		}
		st := &res.RuleStats[idx]
		st.Matched++
		switch item.Status {
		case "renamed":
			st.Renamed++
		case "refreshed":
			st.Refreshed++
		case "unchanged":
			st.Unchanged++
		case "skipped":
			st.Skipped++
		}
		if len(res.Items) < maxReorgItems {
			res.Items = append(res.Items, item)
		} else {
			res.Truncated = true
		}
		emit(note)
	}

	for _, a := range tasks {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		baseItem := ReorgItemRecord{
			TaskID:   a.ID,
			SourceID: a.SourceID,
			MsgID:    a.MsgID,
			FileName: a.FileName,
		}
		if a.FinalPath == "" {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.Reason = "归档路径为空"
			record(baseItem, "异常/路径缺失", "", "error", fmt.Sprintf("跳过 #%d：归档路径为空", a.ID))
			continue
		}
		s, err := db.Source(a.SourceID)
		if err != nil || s.Deleted || s.TargetDir == "" {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.OldPath = filepath.ToSlash(a.FinalPath)
			baseItem.Reason = "所属订阅源已删除或目标目录未配置"
			record(baseItem, "异常/订阅缺失", "", "error", fmt.Sprintf("跳过 #%d：所属订阅源已删除或目标目录未配置", a.ID))
			continue
		}
		baseItem.SourceTitle = s.Title
		oldRoot := a.EffectiveTargetDir(s)
		oldMode := a.EffectiveMediaMode(s)

		roots := slices.Clone(allowedRoots)
		if !slices.Contains(roots, s.TargetDir) {
			roots = append(roots, s.TargetDir)
		}
		if a.ResolvedTargetDir != "" && !slices.Contains(roots, a.ResolvedTargetDir) {
			roots = append(roots, a.ResolvedTargetDir)
		}
		realOld, err := config.ValidateAllowedPath(a.FinalPath, roots)
		if err != nil || realOld != filepath.Clean(a.FinalPath) {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.OldPath = filepath.ToSlash(a.FinalPath)
			baseItem.Reason = "路径不可校验或超出授权目录"
			record(baseItem, "异常/路径受限", "", "error", fmt.Sprintf("跳过 #%d：路径不可校验 %s", a.ID, a.FinalPath))
			continue
		}
		relOld := displayRelPath(oldRoot, realOld)
		baseItem.OldPath = relOld

		info, err := os.Lstat(realOld)
		if err != nil || !info.Mode().IsRegular() || (a.VerifiedSize > 0 && info.Size() != a.VerifiedSize) {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.Reason = "源文件缺失或大小不符"
			record(baseItem, "异常/文件缺失", "", "error", fmt.Sprintf("跳过 #%d：源文件缺失或大小不符 %s", a.ID, realOld))
			continue
		}
		srcRouting, err := ruleengine.ParseSourceRouting(s.RoutingRulesJSON)
		if err != nil {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.Reason = fmt.Sprintf("订阅路由规则无效: %v", err)
			record(baseItem, "异常/规则无效", "", "error", fmt.Sprintf("跳过 #%d：订阅路由规则无效 %v", a.ID, err))
			continue
		}
		eff := ruleengine.EffectiveRouting(srcRouting, globalRouting)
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
		baseItem.EffectiveTags = slices.Clone(dec.EffectiveTags)
		baseItem.MatchedTags = slices.Clone(dec.MatchedTags)

		if dec.SkipReason != "" {
			res.Skipped++
			statRule, reason := describeSkipDecision(dec.SkipReason, dec.EffectiveTags)
			baseItem.Status = "skipped"
			baseItem.RuleName = statRule
			baseItem.Reason = reason
			record(baseItem, statRule, "", "skip", fmt.Sprintf("跳过 #%d [%s]：%s（保留 %s）", a.ID, statRule, reason, relOld))
			continue
		}

		targetDir := s.TargetDir
		if dec.Primary.TargetDir != "" {
			targetDir = dec.Primary.TargetDir
		}
		mode := s.MediaMode
		if dec.Primary.MediaMode != "" && (dec.Primary.MediaMode != "tvshow" || a.EpisodeNum > 0) {
			mode = dec.Primary.MediaMode
		}
		tpl := s.NamingTemplate
		if dec.Primary.NamingTemplate != "" {
			tpl = dec.Primary.NamingTemplate
		}
		newPath, err := ruleengine.RenderTargetPath(ruleengine.PathOptions{
			TargetDir:  targetDir,
			Mode:       mode,
			Channel:    s.Title,
			Category:   dec.Primary.CategorySubdir,
			Template:   tpl,
			EpisodeNum: int(a.EpisodeNum),
			Message: ruleengine.RuleResult{
				RawMessage: raw,
				PartIndex:  int(a.PartIndex),
				PartTotal:  int(a.PartTotal),
			},
		})
		if err != nil {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.Reason = fmt.Sprintf("渲染新路径失败: %v", err)
			record(baseItem, "异常/路径渲染失败", dec.Primary.CategorySubdir, "error", fmt.Sprintf("跳过 #%d：渲染新路径失败 %v", a.ID, err))
			continue
		}
		newPath = filepath.Clean(newPath)
		checkRoots := allowedRoots
		if len(checkRoots) == 0 {
			checkRoots = []string{s.TargetDir}
		}
		if _, err := config.ValidateAllowedPath(newPath, checkRoots); err != nil {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.Reason = "新路径超出授权目录范围"
			record(baseItem, "异常/新路径越界", dec.Primary.CategorySubdir, "error", fmt.Sprintf("跳过 #%d：新路径越界 %s", a.ID, newPath))
			continue
		}

		genresBytes, _ := json.Marshal(dec.Primary.NFOGenres)
		tagsBytes, _ := json.Marshal(dec.MatchedTags)
		extraBytes, _ := json.Marshal(dec.Primary.ExtraNFOTags)
		meta := store.ArchivedRoutingUpdate{
			ResolvedTargetDir: targetDir,
			ResolvedMediaMode: mode,
			ResolvedCategory:  dec.Primary.CategorySubdir,
			ResolvedTemplate:  tpl,
			MatchedRuleName:   dec.Primary.RuleName,
			NFOGenresJSON:     string(genresBytes),
			MatchedTagsJSON:   string(tagsBytes),
			ExtraTagsJSON:     string(extraBytes),
		}
		metaChanged := a.ResolvedTargetDir != meta.ResolvedTargetDir ||
			a.ResolvedMediaMode != meta.ResolvedMediaMode ||
			a.ResolvedCategory != meta.ResolvedCategory ||
			a.ResolvedTemplate != meta.ResolvedTemplate ||
			a.MatchedRuleName != meta.MatchedRuleName ||
			a.NFOGenresJSON != meta.NFOGenresJSON ||
			a.MatchedTagsJSON != meta.MatchedTagsJSON ||
			a.ExtraTagsJSON != meta.ExtraTagsJSON

		a.ResolvedTargetDir = meta.ResolvedTargetDir
		a.ResolvedMediaMode = meta.ResolvedMediaMode
		a.ResolvedCategory = meta.ResolvedCategory
		a.ResolvedTemplate = meta.ResolvedTemplate
		a.MatchedRuleName = meta.MatchedRuleName
		a.NFOGenresJSON = meta.NFOGenresJSON
		a.MatchedTagsJSON = meta.MatchedTagsJSON
		a.ExtraTagsJSON = meta.ExtraTagsJSON

		statRule, statAction, matchDesc := describeMatchedDecision(dec)
		baseItem.RuleName = statRule
		baseItem.Category = dec.Primary.CategorySubdir
		baseItem.MediaMode = mode
		relNew := displayRelPath(targetDir, newPath)
		baseItem.NewPath = relNew

		if newPath == realOld {
			if dryRun {
				res.Unchanged++
				baseItem.Status = "unchanged"
				if metaChanged {
					baseItem.Reason = matchDesc + "；路径无需移动，执行时将同步更新规则记录与 NFO"
				} else {
					baseItem.Reason = matchDesc + "；路径与规则记录均无需变更"
				}
				note := ""
				if metaChanged {
					note = fmt.Sprintf("原位更新 #%d [%s]: %s（%s）", a.ID, statRule, relOld, baseItem.Reason)
				}
				record(baseItem, statRule, dec.Primary.CategorySubdir, statAction, note)
				continue
			}
			if metaChanged {
				if err := db.Write(ctx, func(tx *store.Tx) error {
					return tx.UpdateArchivedRouting(a.ID, a.FinalPath, realOld, &meta)
				}); err != nil {
					return res, fmt.Errorf("更新 #%d 规则记录失败: %w", a.ID, err)
				}
				baseItem.MetadataUpdated = true
			}
			nfoErr := WriteNFO(a, s)
			if nfoErr == nil {
				baseItem.NFORefreshed = true
			}
			res.Refreshed++
			baseItem.Status = "refreshed"
			switch {
			case nfoErr != nil:
				baseItem.Reason = fmt.Sprintf("%s；刷新 NFO 失败: %v", matchDesc, nfoErr)
			case metaChanged:
				baseItem.Reason = matchDesc + "；路径未变，已同步更新规则记录与 NFO"
			default:
				baseItem.Reason = matchDesc + "；路径未变，已刷新 NFO"
			}
			note := ""
			if metaChanged || nfoErr != nil {
				note = fmt.Sprintf("原位刷新 #%d [%s]: %s（%s）", a.ID, statRule, relOld, baseItem.Reason)
			}
			record(baseItem, statRule, dec.Primary.CategorySubdir, statAction, note)
			continue
		}

		if dryRun {
			res.Renamed++
			baseItem.Status = "renamed"
			baseItem.Reason = matchDesc + "；预计移动重命名"
			record(baseItem, statRule, dec.Primary.CategorySubdir, statAction,
				fmt.Sprintf("预览 #%d [%s]: %s -> %s", a.ID, statRule, relOld, relNew))
			continue
		}

		if err := moveArchive(realOld, newPath, oldMode); err != nil {
			res.Skipped++
			baseItem.Status = "skipped"
			baseItem.Reason = fmt.Sprintf("移动文件失败: %v", err)
			record(baseItem, statRule, dec.Primary.CategorySubdir, statAction,
				fmt.Sprintf("跳过 #%d [%s]：移动失败 %v", a.ID, statRule, err))
			continue
		}
		if err := db.Write(ctx, func(tx *store.Tx) error {
			return tx.UpdateArchivedRouting(a.ID, a.FinalPath, newPath, &meta)
		}); err != nil {
			_ = moveArchive(newPath, realOld, mode)
			return res, fmt.Errorf("更新 #%d 数据库路径失败: %w", a.ID, err)
		}
		cleanupEmptyParents(filepath.Dir(realOld), oldRoot, s.Title)
		a.FinalPath = newPath
		baseItem.MetadataUpdated = true
		nfoErr := WriteNFO(a, s)
		if nfoErr == nil {
			baseItem.NFORefreshed = true
		}
		res.Renamed++
		baseItem.Status = "renamed"
		if nfoErr != nil {
			baseItem.Reason = fmt.Sprintf("%s；已移动并更新规则记录，但刷新 NFO 失败: %v", matchDesc, nfoErr)
		} else {
			baseItem.Reason = matchDesc + "；已移动并更新规则记录与 NFO"
		}
		record(baseItem, statRule, dec.Primary.CategorySubdir, statAction,
			fmt.Sprintf("已整理 #%d [%s]: %s -> %s", a.ID, statRule, relOld, relNew))
	}
	return res, nil
}

func displayRelPath(base, full string) string {
	if base != "" {
		if rel, err := filepath.Rel(base, full); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(full)
}

func describeSkipDecision(reason ruleengine.SkipReason, tags []string) (ruleName, detail string) {
	tagPart := ""
	if len(tags) > 0 {
		tagPart = "（消息标签: #" + strings.Join(tags, " #") + "）"
	}
	switch reason {
	case ruleengine.SkipExcludedTag:
		return "黑名单排除", "命中全局或订阅排除标签" + tagPart + "，保留原已下载文件"
	case ruleengine.SkipRuleSkipped:
		return "跳过规则", "命中跳过规则" + tagPart + "，保留原已下载文件"
	case ruleengine.SkipTagNotMatched:
		return "白名单未命中", "白名单模式下未命中任何下载规则" + tagPart + "，保留原已下载文件"
	default:
		return "规则跳过", fmt.Sprintf("规则判定跳过(%s)%s，保留原已下载文件", reason, tagPart)
	}
}

func describeMatchedDecision(dec ruleengine.RoutingDecision) (ruleName, action, desc string) {
	var parts []string
	if dec.Primary.RuleName != "" {
		ruleName = dec.Primary.RuleName
		action = "download"
		parts = append(parts, fmt.Sprintf("命中规则「%s」", dec.Primary.RuleName))
	} else if dec.Primary.CategorySubdir != "" {
		ruleName = "兜底: " + dec.Primary.CategorySubdir
		action = "fallback"
		parts = append(parts, fmt.Sprintf("未命中规则，归入兜底目录「%s」", dec.Primary.CategorySubdir))
	} else {
		ruleName = "默认根目录"
		action = "fallback"
		parts = append(parts, "未命中规则，归入频道默认目录")
	}
	if len(dec.MatchedTags) > 0 {
		parts = append(parts, "命中标签 #"+strings.Join(dec.MatchedTags, " #"))
	} else if len(dec.EffectiveTags) > 0 {
		parts = append(parts, "消息标签 #"+strings.Join(dec.EffectiveTags, " #"))
	}
	if dec.Primary.CategorySubdir != "" {
		parts = append(parts, "分类目录 "+dec.Primary.CategorySubdir)
	}
	return ruleName, action, strings.Join(parts, " · ")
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
