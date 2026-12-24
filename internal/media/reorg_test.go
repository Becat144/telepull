package media

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
