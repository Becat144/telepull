package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestReorgCompletedMovie(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "media")
	oldDir := filepath.Join(target, "测试频道", "2026-12-07_#摄影_101")
	if err := os.MkdirAll(oldDir, 0750); err != nil {
		t.Fatal(err)
	}
	oldVideo := filepath.Join(oldDir, "2026-12-07_#摄影_101.mp4")
	if err := os.WriteFile(oldVideo, []byte("video-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "poster.jpg"), []byte("jpeg"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "2026-12-07_#摄影_101.nfo"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	var srcID, taskID int64
	err = db.Write(ctx, func(tx *store.Tx) error {
		src := store.Source{AccountID: 1, PeerKey: "channel:1", PeerType: "channel", RawPeerID: 1, TDLChatArg: "1", Title: "测试频道", TargetDir: target, MediaMode: "movie", Enabled: true}
		if e := tx.SaveSource(&src); e != nil {
			return e
		}
		srcID = src.ID
		id, e := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: 1, SourceID: srcID, PeerKey: "channel:1", MsgID: 101,
			FileName: "50.mp4", FileSize: 11, Caption: "#摄影\n\n秋日日落风景",
			MsgDate: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC).Unix(),
		}})
		if e != nil {
			return e
		}
		taskID = id
		batch := store.Batch{Namespace: "control", BatchDir: dir, Status: "running", ManifestFilesJSON: "[]", TaskIDsJSON: "[1]"}
		if e := tx.SaveBatch(&batch); e != nil {
			return e
		}
		f, e := tx.StartTask(taskID, batch.ID)
		if e != nil {
			return e
		}
		sha := strings.Repeat("a", 64)
		if e := tx.Verify(f, 11, sha); e != nil {
			return e
		}
		if e := tx.SetIntent(f, oldVideo, oldVideo+".tmp", 0); e != nil {
			return e
		}
		if e := tx.Published(f, oldVideo); e != nil {
			return e
		}
		if e := tx.SetAssets(f, true, true); e != nil {
			return e
		}
		return tx.Complete(f)
	})
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := runReorg(ctx, nil, db, &buf); err != nil {
		t.Fatal(err)
	}

	wantDir := filepath.Join(target, "测试频道", "[摄影] 秋日日落风景_101")
	wantVideo := filepath.Join(wantDir, "[摄影] 秋日日落风景_101.mp4")
	wantNFO := filepath.Join(wantDir, "[摄影] 秋日日落风景_101.nfo")
	for _, p := range []string{wantVideo, wantNFO, filepath.Join(wantDir, "poster.jpg")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("整理后缺少 %s: %v\n%s", p, err, buf.String())
		}
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("旧目录未移除 %s", oldDir)
	}
	nfoBytes, _ := os.ReadFile(wantNFO)
	if !strings.Contains(string(nfoBytes), "<title>[摄影] 秋日日落风景</title>") {
		t.Fatalf("NFO 标题未刷新: %s", string(nfoBytes))
	}
	updated, err := db.Task(taskID)
	if err != nil || updated.FinalPath != wantVideo {
		t.Fatalf("任务路径未更新: %+v %v", updated, err)
	}

	// 开启标签分类规则后再次整理，应自动迁入分类子目录并清理原目录。
	if err := db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{
			Key:   "web_settings",
			Value: `{"categories":{"enabled":true,"fallback_mode":"uncategorized","uncategorized":"其他","rules":[{"name":"风光摄影","tags":["摄影"]}]}}`,
		})
	}); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := runReorg(ctx, nil, db, &buf); err != nil {
		t.Fatal(err)
	}
	catVideo := filepath.Join(target, "测试频道", "风光摄影", "[摄影] 秋日日落风景_101", "[摄影] 秋日日落风景_101.mp4")
	if _, err := os.Stat(catVideo); err != nil {
		t.Fatalf("分类目录整理失败 %s: %v\n%s", catVideo, err, buf.String())
	}
	if _, err := os.Stat(wantDir); !os.IsNotExist(err) {
		t.Fatalf("迁移后旧目录未清理 %s", wantDir)
	}
}
