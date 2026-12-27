package downloader

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// errCodecReview 表示 #25 下载后编码复核未通过，任务转入 paused/codec_review 等待人工决策。
var errCodecReview = errors.New("编码复核未通过，任务等待人工决策")

// codecDecisionPrefix 保存用户对待复核任务的发布决定，恢复流程消费后删除。
const codecDecisionPrefix = "codec_decision:"

// SetCodecDecisionPublish 标记待复核任务在恢复时直接发布。
func (d *Downloader) SetCodecDecisionPublish(ctx context.Context, taskID int64) error {
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: fmt.Sprintf("%s%d", codecDecisionPrefix, taskID), Value: "publish"})
	})
}

// ClearCodecDecision 移除复核决定标记。
func (d *Downloader) ClearCodecDecision(ctx context.Context, taskID int64) error {
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		return tx.DeleteSetting(fmt.Sprintf("%s%d", codecDecisionPrefix, taskID))
	})
}

// dedupPolicy 读取 #21 去重策略，默认仅提示。
type dedupPolicy struct {
	Mode                string `json:"mode"`
	CrossAccountSummary bool   `json:"cross_account_summary"`
}

func (d *Downloader) dedupPolicy() dedupPolicy {
	p := dedupPolicy{Mode: "notify_only"}
	row, err := d.DB.Setting("dedup_policy_v1")
	if err != nil {
		return p
	}
	_ = json.Unmarshal([]byte(row.Value), &p)
	if p.Mode != "hardlink" {
		p.Mode = "notify_only"
	}
	return p
}

// effectiveCodecRule 合并全局与订阅规则；解析失败时退回默认规则，不阻断发布。
func (d *Downloader) effectiveCodecRule(s store.Source) ruleengine.Rule {
	base := ruleengine.DefaultRule()
	if row, err := d.DB.Setting("web_settings"); err == nil {
		var v struct {
			Rule ruleengine.Rule `json:"rule"`
		}
		if json.Unmarshal([]byte(row.Value), &v) == nil {
			base = v.Rule
		}
	}
	rule, err := base.WithOverrides([]byte(s.FilterRulesJSON))
	if err != nil {
		return ruleengine.DefaultRule()
	}
	return rule
}

// codecReviewRequired 判断 #25 是否需要在发布前对暂存文件执行 ffprobe 复核。
// 用户已确认发布（codec-decision publish）时跳过复核。
func (d *Downloader) codecReviewRequired(a store.Task, s store.Source) bool {
	if _, err := d.DB.Setting(fmt.Sprintf("%s%d", codecDecisionPrefix, a.ID)); err == nil {
		return false
	}
	rule := d.effectiveCodecRule(s)
	return len(rule.AllowedCodecs) > 0 && rule.UnknownCodec == "probe_after_download"
}

// reviewCodec 对已验证暂存执行探测；编码不匹配或探测失败都转入人工复核。
func (d *Downloader) reviewCodec(ctx context.Context, a store.Task, s store.Source, path string) error {
	rule := d.effectiveCodecRule(s)
	custom := ""
	if row, err := d.DB.Setting("web_settings"); err == nil {
		var v struct {
			FFmpegPath string `json:"ffmpeg_path"`
		}
		if json.Unmarshal([]byte(row.Value), &v) == nil {
			custom = v.FFmpegPath
		}
	}
	prober := media.NewProber(custom)
	res, err := prober.ProbeFile(ctx, path)
	codec := ruleengine.NormalizeCodec(res.VideoCodec)
	if err != nil || codec == "" || !slices.Contains(rule.AllowedCodecs, codec) {
		detail := "探测失败"
		if err == nil {
			detail = fmt.Sprintf("实测编码 %s 不在允许列表", codec)
		}
		if e := d.DB.Write(ctx, func(tx *store.Tx) error {
			if e := tx.Pause(a.Fence(), "codec_review"); e != nil {
				return e
			}
			return tx.Audit(store.AuditLog{Level: "warn", Category: "codec_review", TaskID: &a.ID,
				Message: "下载后编码复核未通过：" + detail + "，已保留验证暂存，等待发布或删除"})
		}); e != nil {
			return e
		}
		return errCodecReview
	}
	return nil
}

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
	// #25 校验完成后、媒体发布前复核编码；云端直传不经此路径。
	if s, se := d.DB.Source(a.SourceID); se == nil && d.codecReviewRequired(a, s) {
		if e = d.reviewCodec(ctx, a, s, path); e != nil {
			return e
		}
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
	if e == nil || errors.As(e, &stopped) || errors.Is(e, store.ErrStale) || errors.Is(e, errCodecReview) || ctx.Err() != nil {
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
	// 恢复路径（断电、暂停恢复）同样执行 #25 复核；决策发布后自动跳过。
	if d.codecReviewRequired(a, s) {
		if e = d.reviewCodec(ctx, a, s, path); e != nil {
			return e
		}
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
	root, e := config.ValidateAllowedPath(targetRoot, d.allowedRoots())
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
	// #21 硬链接复用：同账号同长同摘要且原件复核通过时，改走临时硬链接发布。
	var dedupSrc *store.Asset
	if d.dedupPolicy().Mode == "hardlink" && a.RedownloadStrategy != "overwrite" && a.VerifiedSHA256 != "" {
		unlock := lockAssetDigest(a.VerifiedSHA256)
		dedupSrc = d.findDedupSource(a, dir)
		if dedupSrc == nil {
			unlock()
		} else {
			defer unlock()
		}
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
		if dedupSrc != nil {
			done, le := d.publishHardlink(a, s, path, dir, *dedupSrc, checkMount)
			if le != nil {
				return le
			}
			if done {
				break
			}
			dedupSrc = nil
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

// findDedupSource 查找同账号健康同内容资产，重新打开复核原件仍在磁盘且摘要一致。
func (d *Downloader) findDedupSource(a store.Task, targetDir string) *store.Asset {
	candidates, err := d.DB.SameContentAssets(a.AccountID, a.VerifiedSize, a.VerifiedSHA256, 0)
	if err != nil {
		return nil
	}
	for _, cand := range candidates {
		if drive.IsRemote(cand.FinalPath) || filepath.Clean(cand.FinalPath) == filepath.Clean(a.IntendedFinalPath) {
			continue
		}
		real, err := config.ValidateAllowedPath(cand.FinalPath, d.allowedRoots())
		if err != nil || real != filepath.Clean(cand.FinalPath) {
			continue
		}
		info, err := os.Lstat(real)
		if err != nil || !info.Mode().IsRegular() || info.Size() != a.VerifiedSize {
			continue
		}
		sha, err := hashFile(real, a.VerifiedSize)
		if err != nil || sha != a.VerifiedSHA256 {
			continue
		}
		return &cand
	}
	return nil
}

// publishHardlink 在目标目录建临时硬链接并原子改名；EXDEV 或不支持硬链接时回退普通发布。
// 返回 done=true 表示已发布；done=false 表示应回退普通流程。
func (d *Downloader) publishHardlink(a store.Task, s store.Source, srcPath, dir string, cand store.Asset, checkMount func() error) (bool, error) {
	tmp, err := os.CreateTemp(dir, ".tgdl_dedup_*")
	if err != nil {
		return false, nil
	}
	tmpName := tmp.Name()
	tmp.Close()
	os.Remove(tmpName)
	defer os.Remove(tmpName)
	if err := os.Link(cand.FinalPath, tmpName); err != nil {
		return false, nil
	}
	if err := checkMount(); err != nil {
		return false, err
	}
	if err := d.rename(tmpName, a.IntendedFinalPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, err
		}
		return false, nil
	}
	if err := d.sync(a.IntendedFinalPath, false); err != nil {
		return false, err
	}
	// 新消息保留独立 NFO 与海报；暂存副本已冗余，验证后清理。
	if ok, _ := matches(a, a.IntendedFinalPath); ok {
		_ = removeFile(srcPath)
	}
	if d.Hooks.AfterRename != nil {
		if err := d.Hooks.AfterRename(a); err != nil {
			return true, interrupted{err}
		}
	}
	_ = d.DB.Write(context.Background(), func(tx *store.Tx) error {
		return tx.Audit(store.AuditLog{Level: "info", Category: "dedup", TaskID: &a.ID,
			Message: "命中同内容资产，已用同卷硬链接发布：" + cand.FinalPath})
	})
	return true, nil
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
	identity, idErr := store.IdentifyFile(a.FinalPath)
	if e := d.DB.Write(ctx, func(tx *store.Tx) error {
		if e := tx.Published(a.Fence(), a.FinalPath); e != nil {
			return e
		}
		// #21 完成即建立资产索引，文件身份缺失时保留零值待巡检回填。
		return d.upsertTaskAsset(tx, a, identity, idErr == nil)
	}); e != nil {
		return e
	}
	return d.complete(ctx, a)
}

// upsertTaskAsset 在发布与完成事务内建立 assets + asset_links。
func (d *Downloader) upsertTaskAsset(tx *store.Tx, a store.Task, identity store.FileIdentity, identityOK bool) error {
	if a.FinalPath == "" || drive.IsRemote(a.FinalPath) {
		return nil
	}
	root := ""
	rel := a.FinalPath
	s, err := tx.Source(a.SourceID)
	if err == nil {
		root = a.EffectiveTargetDir(s)
		if r, relErr := filepath.Rel(root, a.FinalPath); relErr == nil {
			rel = filepath.ToSlash(r)
		}
	}
	v := store.Asset{
		AccountID: a.AccountID, SourceID: a.SourceID, PeerKey: a.PeerKey, MsgID: a.MsgID,
		Kind: "telegram", RootID: root, RelativePath: rel, FinalPath: a.FinalPath,
		Caption: a.Caption, Size: a.VerifiedSize, SHA256: a.VerifiedSHA256, State: "healthy",
	}
	if identityOK {
		v.Device, v.Inode, v.MtimeNS = identity.Device, identity.Inode, identity.MtimeNS
	}
	if err := tx.UpsertAsset(&v); err != nil {
		return err
	}
	idx, err := tx.FindDownloaded(a.AccountID, a.PeerKey, a.MsgID)
	if err == nil {
		return tx.LinkAssetIndex(v.ID, idx.ID, "primary")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

// assetIndexMu 按摘要串行化处理，避免并发发布对同一原件的重复复核与链接竞争。
var assetIndexMu sync.Map

func lockAssetDigest(sha string) func() {
	if sha == "" {
		return func() {}
	}
	v, _ := assetIndexMu.LoadOrStore(sha, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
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
		// 完成事务内再次落索引并关联下载索引，保证 assets + asset_links 一致。
		identity, idErr := store.IdentifyFile(a.FinalPath)
		if err := d.upsertTaskAsset(tx, a, identity, idErr == nil); err != nil {
			return err
		}
		return tx.DeleteSetting(drive.BindingKey(a.ID))
	}); e != nil {
		return e
	}
	if a.RedownloadStrategy == "overwrite" && a.ReplacesTaskID != nil {
		if orig, err := d.DB.Task(*a.ReplacesTaskID); err == nil && orig.FinalPath != "" && filepath.Clean(orig.FinalPath) != filepath.Clean(a.FinalPath) {
			_, _ = media.RemoveTaskFiles(orig, s, d.allowedRoots())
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
		if _, err := config.ValidateAllowedPath(targetDir, d.allowedRoots()); err != nil {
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
