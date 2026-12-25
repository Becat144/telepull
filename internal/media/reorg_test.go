package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func seedReorgTask(t *testing.T, db *store.Store, src store.Source, msgID int64, caption, fileName, finalPath string, size int64) store.Task {
	t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Dir(finalPath), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(finalPath, make([]byte, size), 0600); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := db.Write(ctx, func(tx *store.Tx) error {
		id, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{
			Task: store.Task{
				AccountID:      src.AccountID,
				SourceID:       src.ID,
				PeerKey:        src.PeerKey,
				MsgID:          msgID,
				PartIndex:      1,
				PartTotal:      1,
				TGFileUniqueID: fileName,
				FileName:       fileName,
				FileSize:       size,
				Caption:        caption,
				MsgDate:        1767225600,
			},
		})
		if err != nil {
			return err
		}
		taskID = id
		b := store.Batch{Status: "running"}
		if err := tx.SaveBatch(&b); err != nil {
			return err
		}
		f, err := tx.StartTask(id, b.ID)
		if err != nil {
			return err
		}
		if err := tx.Verify(f, size, strings.Repeat("a", 64)); err != nil {
			return err
		}
		if err := tx.SetIntent(f, finalPath, finalPath+".tmp", 2026); err != nil {
			return err
		}
		if err := tx.Published(f, finalPath); err != nil {
			return err
		}
		if err := tx.SetAssets(f, false, false); err != nil {
			return err
		}
		return tx.Complete(f)
	}); err != nil {
		t.Fatal(err)
	}
	got, err := db.Task(taskID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReorgWithRoutingDetailedRecords(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reorg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	src := store.Source{
		AccountID: 1,
		PeerKey:   "channel:100",
		PeerType:  "channel",
		Title:     "测试频道",
		TargetDir: root,
		MediaMode: "flat",
		Enabled:   true,
	}
	if err := db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSource(&src)
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 原本在频道根目录的视频，新增 #纪录片 规则后应移动归类并更新规则记录
	oldDoc := filepath.Join(root, "测试频道", "doc.mp4")
	t1 := seedReorgTask(t, db, src, 1, "BBC 自然 #纪录片", "doc.mp4", oldDoc, 128)

	// 2. 已经在对应分类目录且文件名已符合模板的视频，新增 #科普 规则后路径不变，应原位刷新并写入规则记录
	oldSci := filepath.Join(root, "测试频道", "科普精选", "[科普] 探索宇宙_2.mp4")
	t2 := seedReorgTask(t, db, src, 2, "探索宇宙 #科普", "sci.mp4", oldSci, 256)

	// 3. 命中新加的跳过/黑名单规则的已下载视频：应保留原文件不移动，并清晰记录跳过原因
	oldAd := filepath.Join(root, "测试频道", "ad.mp4")
	t3 := seedReorgTask(t, db, src, 3, "促销 #广告", "ad.mp4", oldAd, 64)

	routing := ruleengine.RoutingConfig{
		RoutingMode:   "inherit_global",
		TagIngestMode: "all",
		ExcludeTags:   []string{"广告"},
		Rules: []ruleengine.RoutingRule{
			{
				ID:     "r_doc",
				Name:   "4K纪录片",
				Action: "download",
				Match:  ruleengine.RoutingMatch{Tags: []string{"纪录片"}, TagMatch: "any"},
				Target: ruleengine.RoutingTarget{CategorySubdir: "纪录片"},
			},
			{
				ID:     "r_sci",
				Name:   "科学探索",
				Action: "download",
				Match:  ruleengine.RoutingMatch{Tags: []string{"科普"}, TagMatch: "any"},
				Target: ruleengine.RoutingTarget{CategorySubdir: "科普精选"},
			},
		},
	}

	// 先执行试跑预览
	preview, err := ReorgWithRouting(ctx, db, src.ID, routing, []string{root}, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !preview.DryRun || preview.Total != 3 || preview.Renamed != 1 || preview.Unchanged != 1 || preview.Skipped != 1 {
		t.Fatalf("预览统计不符: %+v", preview)
	}
	if len(preview.RuleStats) != 3 || len(preview.Items) != 3 {
		t.Fatalf("预览明细数量不符: stats=%+v items=%+v", preview.RuleStats, preview.Items)
	}

	// 执行正式整理
	execRes, err := ReorgWithRouting(ctx, db, src.ID, routing, []string{root}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if execRes.DryRun || execRes.Total != 3 || execRes.Renamed != 1 || execRes.Refreshed != 1 || execRes.Skipped != 1 {
		t.Fatalf("执行统计不符: %+v", execRes)
	}

	// 验证任务 1 已移动且数据库同步记录了命中的规则名与标签
	got1, err := db.Task(t1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.FinalPath == oldDoc || !strings.Contains(got1.FinalPath, "纪录片") {
		t.Fatalf("任务 1 路径未按规则移动: %s", got1.FinalPath)
	}
	if got1.MatchedRuleName != "4K纪录片" || got1.ResolvedCategory != "纪录片" || !strings.Contains(got1.MatchedTagsJSON, "纪录片") {
		t.Fatalf("任务 1 规则记录未持久化: %+v", got1)
	}
	if _, err := os.Stat(got1.FinalPath); err != nil {
		t.Fatalf("任务 1 新文件不存在: %v", err)
	}

	// 验证任务 2 路径未变，但规则记录已原位补齐
	got2, err := db.Task(t2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.FinalPath != oldSci {
		t.Fatalf("任务 2 路径不应变化: %s", got2.FinalPath)
	}
	if got2.MatchedRuleName != "科学探索" || got2.ResolvedCategory != "科普精选" {
		t.Fatalf("任务 2 原位刷新后规则记录未更新: %+v", got2)
	}

	// 验证任务 3 保留在原处未被移动或删除
	if _, err := os.Stat(oldAd); err != nil {
		t.Fatalf("命中黑名单的已下载文件应保留在原处: %v", err)
	}
	_ = t3
}

func TestReorgWithOptionsDraftConflictAndPlanHash(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reorg-draft.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	src := store.Source{
		AccountID:      1,
		PeerKey:        "channel:200",
		PeerType:       "channel",
		Title:          "草稿频道",
		TargetDir:      root,
		MediaMode:      "flat",
		NamingTemplate: "{title}_{msg_id}{ext}",
		Enabled:        true,
	}
	if err := db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&src) }); err != nil {
		t.Fatal(err)
	}
	old1 := filepath.Join(root, "草稿频道", "a.mp4")
	old2 := filepath.Join(root, "草稿频道", "b.mp4")
	seedReorgTask(t, db, src, 1, "同一标题", "a.mp4", old1, 100)
	seedReorgTask(t, db, src, 2, "同一标题", "b.mp4", old2, 100)

	// 使用草稿模板让两条任务撞到同一路径，验证只读冲突检测且不修改数据库
	preview, err := ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:      src.ID,
		GlobalRouting: ruleengine.DefaultRoutingConfig(),
		SourceOverride: &SourceReorgOverride{
			SourceID:         src.ID,
			Title:            src.Title,
			TargetDir:        root,
			MediaMode:        "flat",
			NamingTemplate:   "{title}{ext}",
			RoutingRulesJSON: "",
		},
		AllowedRoots: []string{root},
		DryRun:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.PlanHash == "" || preview.Renamed != 1 || preview.Conflicts != 1 {
		t.Fatalf("草稿预览冲突检测异常: %+v", preview)
	}
	gotSrc, _ := db.Source(src.ID)
	if gotSrc.NamingTemplate != "{title}_{msg_id}{ext}" {
		t.Fatalf("草稿预览不应修改数据库订阅模板: %s", gotSrc.NamingTemplate)
	}

	// 验证目标磁盘位置已有非本批次文件时标记冲突
	existing := filepath.Join(root, "草稿频道", "已存在.mp4")
	if err := os.WriteFile(existing, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	occupiedPreview, err := ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:      src.ID,
		GlobalRouting: ruleengine.DefaultRoutingConfig(),
		SourceOverride: &SourceReorgOverride{
			SourceID:       src.ID,
			Title:          src.Title,
			TargetDir:      root,
			MediaMode:      "flat",
			NamingTemplate: "已存在{ext}",
		},
		AllowedRoots: []string{root},
		DryRun:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if occupiedPreview.Conflicts != 2 {
		t.Fatalf("预期目标已被占用冲突 2 条: %+v", occupiedPreview)
	}

	// 验证 plan_hash 不一致时拒绝执行且不移动任何文件
	_, err = ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:         src.ID,
		GlobalRouting:    ruleengine.DefaultRoutingConfig(),
		AllowedRoots:     []string{root},
		DryRun:           false,
		ExpectedPlanHash: "stale-hash",
	})
	if err != ErrReorgPlanStale {
		t.Fatalf("预期返回 ErrReorgPlanStale，实际: %v", err)
	}
	if _, statErr := os.Stat(old1); statErr != nil {
		t.Fatalf("hash 失效后不应移动文件: %v", statErr)
	}
}

func TestReorgCrossMountMigration(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reorg-mount.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}

	localRoot := t.TempDir()
	mountRoot := t.TempDir()

	// 模拟本地盘 -> 挂载网盘跨文件系统 rename 返回 EXDEV
	origRename := renameFunc
	renameFunc = func(oldpath, newpath string) error {
		inLocal := strings.HasPrefix(filepath.Clean(oldpath), filepath.Clean(localRoot))
		inMount := strings.HasPrefix(filepath.Clean(newpath), filepath.Clean(mountRoot))
		if inLocal && inMount {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EXDEV}
		}
		return origRename(oldpath, newpath)
	}
	defer func() { renameFunc = origRename }()

	// 1. flat 模式已下载文件 + 伴生封面迁移到挂载网盘
	flatSrc := store.Source{
		AccountID: 1,
		PeerKey:   "channel:201",
		PeerType:  "channel",
		Title:     "平铺频道",
		TargetDir: localRoot,
		MediaMode: "flat",
		Enabled:   true,
	}
	if err := db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&flatSrc) }); err != nil {
		t.Fatal(err)
	}
	oldFlat := filepath.Join(localRoot, "平铺频道", "demo.mp4")
	flatTask := seedReorgTask(t, db, flatSrc, 10, "挂载测试视频 #迁移", "demo.mp4", oldFlat, 256)
	flatData := []byte(strings.Repeat("F", 256))
	if err := os.WriteFile(oldFlat, flatData, 0600); err != nil {
		t.Fatal(err)
	}
	oldFlatPoster := strings.TrimSuffix(oldFlat, ".mp4") + "-poster.jpg"
	if err := os.WriteFile(oldFlatPoster, []byte("flat-poster"), 0600); err != nil {
		t.Fatal(err)
	}

	// 2. movie 模式已下载影片目录 + poster/fanart 迁移到挂载网盘
	movieSrc := store.Source{
		AccountID: 1,
		PeerKey:   "channel:202",
		PeerType:  "channel",
		Title:     "电影频道",
		TargetDir: localRoot,
		MediaMode: "movie",
		Enabled:   true,
	}
	if err := db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&movieSrc) }); err != nil {
		t.Fatal(err)
	}
	oldMovieDir := filepath.Join(localRoot, "电影频道", "老影片 (2026)")
	oldMovie := filepath.Join(oldMovieDir, "老影片 (2026).mp4")
	movieTask := seedReorgTask(t, db, movieSrc, 20, "星际穿越", "interstellar.mp4", oldMovie, 512)
	movieData := []byte(strings.Repeat("M", 512))
	if err := os.WriteFile(oldMovie, movieData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldMovieDir, "poster.jpg"), []byte("movie-poster"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldMovieDir, "fanart.jpg"), []byte("movie-fanart"), 0600); err != nil {
		t.Fatal(err)
	}

	// 执行 flat 源跨挂载迁移
	flatRes, err := ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:      flatSrc.ID,
		GlobalRouting: ruleengine.DefaultRoutingConfig(),
		SourceOverride: &SourceReorgOverride{
			SourceID:  flatSrc.ID,
			Title:     flatSrc.Title,
			TargetDir: mountRoot,
			MediaMode: "flat",
		},
		AllowedRoots: []string{localRoot, mountRoot},
		DryRun:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if flatRes.Renamed != 1 || flatRes.Skipped != 0 {
		t.Fatalf("flat 跨挂载迁移结果异常: %+v", flatRes)
	}
	gotFlat, err := db.Task(flatTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(gotFlat.FinalPath, mountRoot) {
		t.Fatalf("数据库路径未更新到挂载盘: %s", gotFlat.FinalPath)
	}
	gotBytes, err := os.ReadFile(gotFlat.FinalPath)
	if err != nil || string(gotBytes) != string(flatData) {
		t.Fatalf("挂载盘迁移文件内容不匹配: err=%v len=%d", err, len(gotBytes))
	}
	newFlatPoster := strings.TrimSuffix(gotFlat.FinalPath, ".mp4") + "-poster.jpg"
	if b, err := os.ReadFile(newFlatPoster); err != nil || string(b) != "flat-poster" {
		t.Fatalf("flat 伴生封面未随文件迁移到挂载盘: err=%v", err)
	}
	if _, err := os.Stat(oldFlat); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("迁移完成后本地源文件未清理: %v", err)
	}
	if _, err := os.Stat(strings.TrimSuffix(gotFlat.FinalPath, ".mp4") + ".nfo"); err != nil {
		t.Fatalf("挂载盘未生成刷新后的 NFO: %v", err)
	}

	// 执行 movie 源跨挂载迁移
	movieRes, err := ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:      movieSrc.ID,
		GlobalRouting: ruleengine.DefaultRoutingConfig(),
		SourceOverride: &SourceReorgOverride{
			SourceID:  movieSrc.ID,
			Title:     movieSrc.Title,
			TargetDir: mountRoot,
			MediaMode: "movie",
		},
		AllowedRoots: []string{localRoot, mountRoot},
		DryRun:       false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if movieRes.Renamed != 1 || movieRes.Skipped != 0 {
		t.Fatalf("movie 跨挂载迁移结果异常: %+v", movieRes)
	}
	gotMovie, err := db.Task(movieTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(gotMovie.FinalPath, mountRoot) {
		t.Fatalf("movie 数据库路径未更新到挂载盘: %s", gotMovie.FinalPath)
	}
	gotMovieBytes, err := os.ReadFile(gotMovie.FinalPath)
	if err != nil || string(gotMovieBytes) != string(movieData) {
		t.Fatalf("movie 挂载盘文件内容不匹配: err=%v len=%d", err, len(gotMovieBytes))
	}
	newMovieDir := filepath.Dir(gotMovie.FinalPath)
	for name, want := range map[string]string{"poster.jpg": "movie-poster", "fanart.jpg": "movie-fanart"} {
		if b, err := os.ReadFile(filepath.Join(newMovieDir, name)); err != nil || string(b) != want {
			t.Fatalf("movie 伴生文件 %s 未迁移: err=%v", name, err)
		}
	}
	if _, err := os.Stat(oldMovie); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("movie 迁移后本地源文件未清理: %v", err)
	}
}

func TestReorgMountOfflineProtection(t *testing.T) {
	localMountInfo := "1 0 1:1 / / rw - ext4 /dev/sda rw\n"
	cloudMountInfo := localMountInfo + "2 1 0:1 / /vol02/1000-1-abc rw - fuse.rclone drive: rw\n"
	if err := verifyCloudMountInfo("/vol02/1000-1-abc/video", []byte(localMountInfo)); err == nil {
		t.Fatal("挂载盘离线时应阻止迁移写入")
	}
	if err := verifyCloudMountInfo("/vol02/1000-1-abc/video", []byte(cloudMountInfo)); err != nil {
		t.Fatalf("挂载盘在线时应允许迁移: %v", err)
	}

	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "reorg-offline.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	localRoot := t.TempDir()
	mountRoot := t.TempDir()
	src := store.Source{
		AccountID: 1,
		PeerKey:   "channel:203",
		PeerType:  "channel",
		Title:     "离线保护频道",
		TargetDir: localRoot,
		MediaMode: "flat",
		Enabled:   true,
	}
	if err := db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&src) }); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(localRoot, "离线保护频道", "keep.mp4")
	seedReorgTask(t, db, src, 30, "离线保护测试", "keep.mp4", oldPath, 128)

	res, err := ReorgWithOptions(ctx, db, ReorgOptions{
		SourceID:      src.ID,
		GlobalRouting: ruleengine.DefaultRoutingConfig(),
		SourceOverride: &SourceReorgOverride{
			SourceID:  src.ID,
			Title:     src.Title,
			TargetDir: mountRoot,
			MediaMode: "flat",
		},
		AllowedRoots: []string{localRoot, mountRoot},
		DryRun:       false,
		MountCheck: func(string) error {
			return errors.New("挂载盘未就绪，已阻止写入本地目录")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Renamed != 0 || res.Skipped != 1 {
		t.Fatalf("挂载盘离线时应跳过迁移: %+v", res)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("跳过迁移后本地源文件应完好保留: %v", err)
	}
	entries, err := os.ReadDir(mountRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("挂载盘离线时不应在裸挂载目录创建任何文件: err=%v entries=%d", err, len(entries))
	}
}
