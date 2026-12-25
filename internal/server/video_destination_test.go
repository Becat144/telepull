package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestVideoDestination(t *testing.T) {
	q := newQueueAPI(t)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	q.request("POST", "scans", `{"source_id":1,"mode":"all"}`, true)
	if err := q.scanner.Step(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	read := func() store.Task {
		items, _, err := q.db.TaskPageFiltered("active", "", 0, "", 15, 0)
		if err != nil || len(items) == 0 {
			t.Fatalf("任务查询失败 %v", err)
		}
		return items[0]
	}
	task := read()
	if dest := destinationForTask(task, drive.Config{}, nil); dest.Path != q.dir {
		t.Fatalf("未使用订阅目录 %+v", dest)
	}
	task.ResolvedTargetDir = "/vol3/archive"
	if dest := destinationForTask(task, drive.Config{}, nil); dest.Path != task.ResolvedTargetDir {
		t.Fatal("路由目录未生效")
	}
	cfg := drive.Config{Accounts: []drive.Account{
		{ID: "current", Provider: drive.ProviderGoogle, Sources: []int64{task.SourceID}, Folder: "folder", Refresh: "private-token"},
		{ID: "original", Provider: drive.ProviderOneDrive, Email: "test@example.com"},
	}}
	if dest := destinationForTask(task, cfg, nil); dest.Provider != "google" || !strings.HasSuffix(dest.Path, "/folder") {
		t.Fatal("待下载未使用当前网盘分配")
	}
	if err := q.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: drive.BindingKey(task.ID), Value: "original"})
	}); err != nil {
		t.Fatal(err)
	}
	task = read()
	if dest := destinationForTask(task, cfg, nil); dest.Provider != "onedrive" || dest.Account != "test@example.com" {
		t.Fatal("重试未保留原网盘")
	}
	if dest := destinationForTask(task, drive.Config{}, nil); dest.Issue == "" || dest.Path != "" {
		t.Fatal("失效绑定不应回退到本地")
	}
	data, _ := json.Marshal(task)
	if strings.Contains(string(data), "original") {
		t.Fatal("暴露了内部网盘绑定")
	}
	task.Status = "completed"
	task.FinalPath = "/vol2/films/demo.mp4"
	if dest := destinationForTask(task, cfg, nil); dest.Path != task.FinalPath || dest.Provider != "" {
		t.Fatal("历史任务必须使用实际保存位置")
	}
}
