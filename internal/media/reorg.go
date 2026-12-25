package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

const (
	maxReorgNotes = 100
	maxReorgItems = 500
)

// ErrReorgPlanStale 表示执行时规则或本地文件状态已偏离预览快照。
var ErrReorgPlanStale = errors.New("预览方案已过期：规则或本地文件已发生变化，请重新预览")

// SourceReorgOverride 允许在不写入数据库的情况下以草稿订阅配置试算整理方案。
type SourceReorgOverride struct {
	SourceID         int64
	Title            string
	TargetDir        string
	MediaMode        string
	NamingTemplate   string
	RoutingRulesJSON string
}

// ReorgOptions 定义一次存量归档预览或整理的完整输入参数。
type ReorgOptions struct {
	SourceID         int64
	GlobalRouting    ruleengine.RoutingConfig
	SourceOverride   *SourceReorgOverride
	AllowedRoots     []string
	DryRun           bool
	ExpectedPlanHash string
	MountCheck       func(root string) error
	Logf             func(string)
}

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
	Conflicts int    `json:"conflicts,omitempty"`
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
	Conflicts int               `json:"conflicts,omitempty"`
	DryRun    bool              `json:"dry_run"`
	PlanHash  string            `json:"plan_hash,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
	RuleStats []ReorgRuleStat   `json:"rule_stats,omitempty"`
	Items     []ReorgItemRecord `json:"items,omitempty"`
	Notes     []string          `json:"notes,omitempty"`
}

type plannedReorgItem struct {
	task        store.Task
	source      store.Source
	realOld     string
	oldRoot     string
	oldMode     string
	relOld      string
	newPath     string
	relNew      string
	targetDir   string
	mode        string
	meta        store.ArchivedRoutingUpdate
	metaChanged bool
	fileSize    int64
	fileModNano int64
	statRule    string
	statCat     string
	statAction  string
	matchDesc   string
	item        ReorgItemRecord
	action      string // rename | inplace | skip | conflict
}

type reorgPlan struct {
	summary ReorgSummary
	items   []plannedReorgItem
}

type reorgHashEntry struct {
	TaskID      int64  `json:"id"`
	OldPath     string `json:"old"`
	Size        int64  `json:"size"`
	ModTimeNano int64  `json:"mtime"`
	Action      string `json:"action"`
	NewPath     string `json:"new"`
	MetaChanged bool   `json:"meta_changed"`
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
	return ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:      sourceID,
		GlobalRouting: globalRouting,
		AllowedRoots:  allowedRoots,
		DryRun:        dryRun,
		Logf:          logf,
	})
}

func planReorg(ctx context.Context, db *store.Store, opts ReorgOptions) (reorgPlan, error) {
	if err := opts.GlobalRouting.Validate(); err != nil {
		return reorgPlan{}, err
	}
	tasks, err := db.CompletedTasksBySource(opts.SourceID)
	if err != nil {
		return reorgPlan{}, err
	}
	tasks = slices.DeleteFunc(tasks, func(a store.Task) bool {
		return drive.IsRemote(a.FinalPath)
	})
	sources := make(map[int64]store.Source)
	loadSource := func(id int64) (store.Source, error) {
		if s, ok := sources[id]; ok {
			return s, nil
		}
		s, err := db.Source(id)
		if err != nil {
			return store.Source{}, err
		}
		if opts.SourceOverride != nil && opts.SourceOverride.SourceID == id {
			ov := opts.SourceOverride
			s.Title = ov.Title
			s.TargetDir = ov.TargetDir
			s.MediaMode = ov.MediaMode
			s.NamingTemplate = ov.NamingTemplate
			s.RoutingRulesJSON = ov.RoutingRulesJSON
		}
		sources[id] = s
		return s, nil
	}

	batchOldPaths := make(map[string]int64, len(tasks))
	batchOldMovieDirs := make(map[string]int64, len(tasks))
	fileInfos := make(map[int64]os.FileInfo, len(tasks))
	realOlds := make(map[int64]string, len(tasks))

	for _, a := range tasks {
		if a.FinalPath == "" {
			continue
		}
		s, err := loadSource(a.SourceID)
		if err != nil || s.Deleted || s.TargetDir == "" {
			continue
		}
		roots := slices.Clone(opts.AllowedRoots)
		if !slices.Contains(roots, s.TargetDir) {
			roots = append(roots, s.TargetDir)
		}
		if a.ResolvedTargetDir != "" && !slices.Contains(roots, a.ResolvedTargetDir) {
			roots = append(roots, a.ResolvedTargetDir)
		}
		realOld, err := config.ValidateAllowedPath(a.FinalPath, roots)
		if err != nil || realOld != filepath.Clean(a.FinalPath) {
			continue
		}
		info, err := os.Lstat(realOld)
		if err != nil || !info.Mode().IsRegular() || (a.VerifiedSize > 0 && info.Size() != a.VerifiedSize) {
			continue
		}
		realOlds[a.ID] = realOld
		fileInfos[a.ID] = info
		batchOldPaths[realOld] = a.ID
		if a.EffectiveMediaMode(s) == "movie" {
			batchOldMovieDirs[filepath.Dir(realOld)] = a.ID
		}
	}

	plannedTargets := make(map[string]int64, len(tasks))
	plannedMovieDirs := make(map[string]int64, len(tasks))
	items := make([]plannedReorgItem, 0, len(tasks))
	hashEntries := make([]reorgHashEntry, 0, len(tasks))

	for _, a := range tasks {
		if ctx.Err() != nil {
			return reorgPlan{}, ctx.Err()
		}
		pi := plannedReorgItem{
			task: a,
			item: ReorgItemRecord{
				TaskID:   a.ID,
				SourceID: a.SourceID,
				MsgID:    a.MsgID,
				FileName: a.FileName,
			},
			action: "skip",
		}
		if a.FinalPath == "" {
			pi.item.Status = "skipped"
			pi.item.Reason = "归档路径为空"
			pi.statRule, pi.statAction = "异常/路径缺失", "error"
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, Action: pi.action})
			continue
		}
		s, err := loadSource(a.SourceID)
		if err != nil || s.Deleted || s.TargetDir == "" {
			pi.item.Status = "skipped"
			pi.item.OldPath = filepath.ToSlash(a.FinalPath)
			pi.item.Reason = "所属订阅源已删除或目标目录未配置"
			pi.statRule, pi.statAction = "异常/订阅缺失", "error"
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: pi.item.OldPath, Action: pi.action})
			continue
		}
		pi.source = s
		pi.item.SourceTitle = s.Title
		oldRoot := a.EffectiveTargetDir(s)
		oldMode := a.EffectiveMediaMode(s)
		pi.oldRoot = oldRoot
		pi.oldMode = oldMode

		realOld, ok := realOlds[a.ID]
		if !ok {
			roots := slices.Clone(opts.AllowedRoots)
			if !slices.Contains(roots, s.TargetDir) {
				roots = append(roots, s.TargetDir)
			}
			if a.ResolvedTargetDir != "" && !slices.Contains(roots, a.ResolvedTargetDir) {
				roots = append(roots, a.ResolvedTargetDir)
			}
			checkedOld, pathErr := config.ValidateAllowedPath(a.FinalPath, roots)
			if pathErr != nil || checkedOld != filepath.Clean(a.FinalPath) {
				pi.item.Status = "skipped"
				pi.item.OldPath = filepath.ToSlash(a.FinalPath)
				pi.item.Reason = "路径不可校验或超出授权目录"
				pi.statRule, pi.statAction = "异常/路径受限", "error"
			} else {
				pi.item.Status = "skipped"
				pi.item.OldPath = displayRelPath(oldRoot, checkedOld)
				pi.item.Reason = "源文件缺失或大小不符"
				pi.statRule, pi.statAction = "异常/文件缺失", "error"
			}
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: pi.item.OldPath, Action: pi.action})
			continue
		}

		info := fileInfos[a.ID]
		pi.realOld = realOld
		pi.fileSize = info.Size()
		pi.fileModNano = info.ModTime().UnixNano()
		relOld := displayRelPath(oldRoot, realOld)
		pi.relOld = relOld
		pi.item.OldPath = relOld

		srcRouting, err := ruleengine.ParseSourceRouting(s.RoutingRulesJSON)
		if err != nil {
			pi.item.Status = "skipped"
			pi.item.Reason = fmt.Sprintf("订阅路由规则无效: %v", err)
			pi.statRule, pi.statAction = "异常/规则无效", "error"
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action})
			continue
		}
		eff := ruleengine.EffectiveRouting(srcRouting, opts.GlobalRouting)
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
		pi.item.EffectiveTags = slices.Clone(dec.EffectiveTags)
		pi.item.MatchedTags = slices.Clone(dec.MatchedTags)

		if dec.SkipReason != "" {
			statRule, reason := describeSkipDecision(dec.SkipReason, dec.EffectiveTags)
			pi.item.Status = "skipped"
			pi.item.RuleName = statRule
			pi.item.Reason = reason
			pi.statRule, pi.statAction = statRule, "skip"
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action})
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
			pi.item.Status = "skipped"
			pi.item.Reason = fmt.Sprintf("渲染新路径失败: %v", err)
			pi.statRule, pi.statCat, pi.statAction = "异常/路径渲染失败", dec.Primary.CategorySubdir, "error"
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action})
			continue
		}
		newPath = filepath.Clean(newPath)
		checkRoots := opts.AllowedRoots
		if len(checkRoots) == 0 {
			checkRoots = []string{s.TargetDir}
		}
		if _, err := config.ValidateAllowedPath(newPath, checkRoots); err != nil {
			pi.item.Status = "skipped"
			pi.item.Reason = "新路径超出授权目录范围"
			pi.statRule, pi.statCat, pi.statAction = "异常/新路径越界", dec.Primary.CategorySubdir, "error"
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action})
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

		pi.targetDir = targetDir
		pi.mode = mode
		pi.newPath = newPath
		pi.meta = meta
		pi.metaChanged = metaChanged
		pi.task.ResolvedTargetDir = meta.ResolvedTargetDir
		pi.task.ResolvedMediaMode = meta.ResolvedMediaMode
		pi.task.ResolvedCategory = meta.ResolvedCategory
		pi.task.ResolvedTemplate = meta.ResolvedTemplate
		pi.task.MatchedRuleName = meta.MatchedRuleName
		pi.task.NFOGenresJSON = meta.NFOGenresJSON
		pi.task.MatchedTagsJSON = meta.MatchedTagsJSON
		pi.task.ExtraTagsJSON = meta.ExtraTagsJSON

		statRule, statAction, matchDesc := describeMatchedDecision(dec)
		pi.statRule = statRule
		pi.statCat = dec.Primary.CategorySubdir
		pi.statAction = statAction
		pi.matchDesc = matchDesc
		pi.item.RuleName = statRule
		pi.item.Category = dec.Primary.CategorySubdir
		pi.item.MediaMode = mode
		pi.relNew = displayRelPath(targetDir, newPath)
		pi.item.NewPath = pi.relNew

		if newPath == realOld {
			pi.action = "inplace"
			pi.item.Status = "unchanged"
			if metaChanged {
				pi.item.Reason = matchDesc + "；路径无需移动，执行时将同步更新规则记录与 NFO"
			} else {
				pi.item.Reason = matchDesc + "；路径与规则记录均无需变更"
			}
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action, NewPath: newPath, MetaChanged: metaChanged})
			continue
		}

		// 目标路径冲突预检：同批目标重名、目标电影目录已被占用、目标文件已存在
		if prevID, dup := plannedTargets[newPath]; dup {
			pi.action = "conflict"
			pi.item.Status = "conflict"
			pi.item.Reason = fmt.Sprintf("目标路径与任务 #%d 冲突，已跳过", prevID)
			items = append(items, pi)
			hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action, NewPath: newPath, MetaChanged: metaChanged})
			continue
		}
		if oldMode == "movie" && filepath.Dir(newPath) != filepath.Dir(realOld) {
			newDir := filepath.Dir(newPath)
			if prevID, dup := plannedMovieDirs[newDir]; dup {
				pi.action = "conflict"
				pi.item.Status = "conflict"
				pi.item.Reason = fmt.Sprintf("目标影片目录与任务 #%d 冲突，已跳过", prevID)
				items = append(items, pi)
				hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action, NewPath: newPath, MetaChanged: metaChanged})
				continue
			}
			if _, err := os.Lstat(newDir); err == nil {
				if _, isBatchSrc := batchOldMovieDirs[newDir]; !isBatchSrc {
					pi.action = "conflict"
					pi.item.Status = "conflict"
					pi.item.Reason = "目标影片目录已存在，已跳过"
					items = append(items, pi)
					hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action, NewPath: newPath, MetaChanged: metaChanged})
					continue
				}
			}
			plannedMovieDirs[newDir] = a.ID
		} else {
			if _, err := os.Lstat(newPath); err == nil {
				if _, isBatchSrc := batchOldPaths[newPath]; !isBatchSrc {
					pi.action = "conflict"
					pi.item.Status = "conflict"
					pi.item.Reason = "目标位置已存在同名文件，已跳过"
					items = append(items, pi)
					hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action, NewPath: newPath, MetaChanged: metaChanged})
					continue
				}
			}
		}

		plannedTargets[newPath] = a.ID
		pi.action = "rename"
		pi.item.Status = "renamed"
		pi.item.Reason = matchDesc + "；预计移动重命名"
		items = append(items, pi)
		hashEntries = append(hashEntries, reorgHashEntry{TaskID: a.ID, OldPath: realOld, Size: pi.fileSize, ModTimeNano: pi.fileModNano, Action: pi.action, NewPath: newPath, MetaChanged: metaChanged})
	}

	hashPayload := struct {
		SourceID       int64                    `json:"source_id"`
		GlobalRouting  ruleengine.RoutingConfig `json:"global_routing"`
		SourceOverride *SourceReorgOverride     `json:"source_override,omitempty"`
		Entries        []reorgHashEntry         `json:"entries"`
	}{
		SourceID:       opts.SourceID,
		GlobalRouting:  opts.GlobalRouting,
		SourceOverride: opts.SourceOverride,
		Entries:        hashEntries,
	}
	b, _ := json.Marshal(hashPayload)
	sum := sha256.Sum256(b)
	planHash := hex.EncodeToString(sum[:])

	return reorgPlan{
		summary: ReorgSummary{
			Total:    len(tasks),
			DryRun:   opts.DryRun,
			PlanHash: planHash,
		},
		items: items,
	}, nil
}

// ReorgWithOptions 支持草稿规则只读预览、目标路径冲突检测与基于 plan_hash 的防漂移执行。
func ReorgWithOptions(ctx context.Context, db *store.Store, opts ReorgOptions) (ReorgSummary, error) {
	plan, err := planReorg(ctx, db, opts)
	if err != nil {
		return ReorgSummary{}, err
	}
	if !opts.DryRun && opts.ExpectedPlanHash != "" && plan.summary.PlanHash != opts.ExpectedPlanHash {
		return ReorgSummary{}, ErrReorgPlanStale
	}

	res := plan.summary
	statIdx := make(map[string]int)
	emit := func(line string) {
		if line == "" {
			return
		}
		if len(res.Notes) < maxReorgNotes {
			res.Notes = append(res.Notes, line)
		}
		if opts.Logf != nil {
			opts.Logf(line)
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
		case "conflict":
			st.Conflicts++
		}
		if len(res.Items) < maxReorgItems {
			res.Items = append(res.Items, item)
		} else {
			res.Truncated = true
		}
		emit(note)
	}

	for _, pi := range plan.items {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		switch pi.action {
		case "skip":
			res.Skipped++
			note := fmt.Sprintf("跳过 #%d [%s]：%s", pi.task.ID, pi.statRule, pi.item.Reason)
			if pi.relOld != "" {
				note = fmt.Sprintf("跳过 #%d [%s]：%s（保留 %s）", pi.task.ID, pi.statRule, pi.item.Reason, pi.relOld)
			}
			record(pi.item, pi.statRule, pi.statCat, pi.statAction, note)
		case "conflict":
			res.Conflicts++
			note := fmt.Sprintf("冲突 #%d [%s]：%s（%s -> %s）", pi.task.ID, pi.statRule, pi.item.Reason, pi.relOld, pi.relNew)
			record(pi.item, pi.statRule, pi.statCat, "conflict", note)
		case "inplace":
			if opts.DryRun {
				res.Unchanged++
				note := ""
				if pi.metaChanged {
					note = fmt.Sprintf("原位更新 #%d [%s]: %s（%s）", pi.task.ID, pi.statRule, pi.relOld, pi.item.Reason)
				}
				record(pi.item, pi.statRule, pi.statCat, pi.statAction, note)
				continue
			}
			if pi.metaChanged {
				if err := db.Write(ctx, func(tx *store.Tx) error {
					return tx.UpdateArchivedRouting(pi.task.ID, pi.task.FinalPath, pi.realOld, &pi.meta)
				}); err != nil {
					return res, fmt.Errorf("更新 #%d 规则记录失败: %w", pi.task.ID, err)
				}
				pi.item.MetadataUpdated = true
			}
			nfoErr := WriteNFO(pi.task, pi.source)
			if nfoErr == nil {
				pi.item.NFORefreshed = true
			}
			res.Refreshed++
			pi.item.Status = "refreshed"
			switch {
			case nfoErr != nil:
				pi.item.Reason = fmt.Sprintf("%s；刷新 NFO 失败: %v", pi.matchDesc, nfoErr)
			case pi.metaChanged:
				pi.item.Reason = pi.matchDesc + "；路径未变，已同步更新规则记录与 NFO"
			default:
				pi.item.Reason = pi.matchDesc + "；路径未变，已刷新 NFO"
			}
			note := ""
			if pi.metaChanged || nfoErr != nil {
				note = fmt.Sprintf("原位刷新 #%d [%s]: %s（%s）", pi.task.ID, pi.statRule, pi.relOld, pi.item.Reason)
			}
			record(pi.item, pi.statRule, pi.statCat, pi.statAction, note)
		case "rename":
			if opts.DryRun {
				res.Renamed++
				record(pi.item, pi.statRule, pi.statCat, pi.statAction,
					fmt.Sprintf("预览 #%d [%s]: %s -> %s", pi.task.ID, pi.statRule, pi.relOld, pi.relNew))
				continue
			}
			if err := checkReorgMount(pi.targetDir, opts.MountCheck); err != nil {
				res.Skipped++
				pi.item.Status = "skipped"
				pi.item.Reason = fmt.Sprintf("目标挂载盘不可用: %v", err)
				record(pi.item, pi.statRule, pi.statCat, pi.statAction,
					fmt.Sprintf("跳过 #%d [%s]：目标挂载盘不可用 %v", pi.task.ID, pi.statRule, err))
				continue
			}
			if err := moveArchive(pi.realOld, pi.newPath, pi.oldMode); err != nil {
				res.Skipped++
				pi.item.Status = "skipped"
				pi.item.Reason = fmt.Sprintf("移动文件失败: %v", err)
				record(pi.item, pi.statRule, pi.statCat, pi.statAction,
					fmt.Sprintf("跳过 #%d [%s]：移动失败 %v", pi.task.ID, pi.statRule, err))
				continue
			}
			if err := db.Write(ctx, func(tx *store.Tx) error {
				return tx.UpdateArchivedRouting(pi.task.ID, pi.task.FinalPath, pi.newPath, &pi.meta)
			}); err != nil {
				_ = moveArchive(pi.newPath, pi.realOld, pi.mode)
				return res, fmt.Errorf("更新 #%d 数据库路径失败: %w", pi.task.ID, err)
			}
			cleanupEmptyParents(filepath.Dir(pi.realOld), pi.oldRoot, pi.source.Title)
			pi.task.FinalPath = pi.newPath
			pi.item.MetadataUpdated = true
			nfoErr := WriteNFO(pi.task, pi.source)
			if nfoErr == nil {
				pi.item.NFORefreshed = true
			}
			res.Renamed++
			pi.item.Status = "renamed"
			if nfoErr != nil {
				pi.item.Reason = fmt.Sprintf("%s；已移动并更新规则记录，但刷新 NFO 失败: %v", pi.matchDesc, nfoErr)
			} else {
				pi.item.Reason = pi.matchDesc + "；已移动并更新规则记录与 NFO"
			}
			record(pi.item, pi.statRule, pi.statCat, pi.statAction,
				fmt.Sprintf("已整理 #%d [%s]: %s -> %s", pi.task.ID, pi.statRule, pi.relOld, pi.relNew))
		}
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

var (
	renameFunc    = os.Rename
	fnCloudMount  = regexp.MustCompile(`^/vol0[0-9]+/[0-9]+-[^/]+(/|$)`)
	mountUnescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
)

func checkReorgMount(root string, hook func(string) error) error {
	if hook != nil {
		return hook(root)
	}
	if runtime.GOOS != "linux" {
		return nil
	}
	cleanRoot := path.Clean(root)
	if !fnCloudMount.MatchString(cleanRoot) {
		return nil
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	return verifyCloudMountInfo(cleanRoot, data)
}

func isVolatileFS(fsType string) bool {
	fs := strings.ToLower(strings.TrimSpace(fsType))
	if fs == "fuse" || strings.HasPrefix(fs, "fuse.") || fs == "fuseblk" {
		return true
	}
	switch fs {
	case "cifs", "smb3", "smbfs", "nfs", "nfs4", "davfs", "9p", "virtiofs", "sshfs":
		return true
	default:
		return false
	}
}

func verifyCloudMountInfo(cleanRoot string, data []byte) error {
	bestLen := -1
	bestVolatile := false
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		sep := -1
		for i := 5; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+2 >= len(fields) {
			continue
		}
		mp := path.Clean(mountUnescape.Replace(fields[4]))
		if mp != "/" && cleanRoot != mp && !strings.HasPrefix(cleanRoot, mp+"/") {
			continue
		}
		if len(mp) >= bestLen {
			bestLen = len(mp)
			bestVolatile = isVolatileFS(mountUnescape.Replace(fields[sep+1]))
		}
	}
	if bestLen < 0 || (!bestVolatile && fnCloudMount.MatchString(cleanRoot)) {
		return errors.New("挂载盘未就绪，已阻止写入本地目录")
	}
	return nil
}

func copyFileVerified(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("源文件不是常规文件")
	}
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return errors.New("目标文件已存在")
		}
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tg-reorg-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()
	n, err := io.Copy(tmp, in)
	if err == nil && n != info.Size() {
		err = io.ErrShortWrite
	}
	if err == nil {
		if syncErr := tmp.Sync(); !isSyncUnsupported(syncErr) {
			err = syncErr
		}
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return errors.New("目标文件已存在")
		}
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanupTmp = false
	_ = config.EnsureSharedFile(dst)
	return nil
}

func moveFileCrossDevice(src, dst string) error {
	if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return errors.New("目标文件已存在")
		}
		return err
	}
	if err := config.EnsureSharedDir(filepath.Dir(dst), ""); err != nil {
		return err
	}
	if err := renameFunc(src, dst); err == nil {
		_ = config.EnsureSharedFile(dst)
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := copyFileVerified(src, dst); err != nil {
		return err
	}
	if err := os.Remove(src); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

func moveMovieDirCrossDevice(oldDir, newDir, oldPath, newPath string) error {
	stageDir, err := os.MkdirTemp(filepath.Dir(newDir), ".tg-reorg-dir-*")
	if err != nil {
		return err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	entries, err := os.ReadDir(oldDir)
	if err != nil {
		return err
	}
	oldBase := filepath.Base(oldPath)
	newBase := filepath.Base(newPath)
	oldNFOName := strings.TrimSuffix(oldBase, filepath.Ext(oldBase)) + ".nfo"
	newNFOName := strings.TrimSuffix(newBase, filepath.Ext(newBase)) + ".nfo"

	var copiedSources []string
	var obsoleteNFO string
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		srcFile := filepath.Join(oldDir, entry.Name())
		if entry.Name() == oldNFOName && oldNFOName != newNFOName {
			obsoleteNFO = srcFile
			continue
		}
		dstName := entry.Name()
		if entry.Name() == oldBase {
			dstName = newBase
		}
		if err := copyFileVerified(srcFile, filepath.Join(stageDir, dstName)); err != nil {
			return err
		}
		copiedSources = append(copiedSources, srcFile)
	}
	if err := os.Rename(stageDir, newDir); err != nil {
		return err
	}
	cleanupStage = false
	_ = config.EnsureSharedDir(newDir, "")
	for _, srcFile := range copiedSources {
		_ = os.Remove(srcFile)
	}
	if obsoleteNFO != "" {
		_ = os.Remove(obsoleteNFO)
	}
	_ = os.Remove(oldDir)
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
		if err := config.EnsureSharedDir(filepath.Dir(newDir), ""); err != nil {
			return err
		}
		if err := renameFunc(oldDir, newDir); err != nil {
			if errors.Is(err, syscall.EXDEV) {
				return moveMovieDirCrossDevice(oldDir, newDir, oldPath, newPath)
			}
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

	if err := moveFileCrossDevice(oldPath, newPath); err != nil {
		return err
	}
	for _, suffix := range []string{"-poster.jpg", "-thumb.jpg"} {
		if _, err := os.Lstat(oldStem + suffix); err == nil {
			_ = moveFileCrossDevice(oldStem+suffix, newStem+suffix)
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
