package server

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestSwitchTaskDestination(t *testing.T) {
	q := newQueueAPI(t)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	q.request("POST", "scans", `{"source_id":1,"mode":"all"}`, true)
	if err := q.scanner.Step(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	q.Server.cfg.SecretKey = []byte("0123456789abcdef0123456789abcdef")
	svc := q.Server.driveService()
	acc, err := svc.UpsertAccount(context.Background(), drive.Account{
		Provider: drive.ProviderGoogle,
		RemoteID: "google-sub-1",
		Email:    "user@example.com",
		Folder:   "folder-123",
		Refresh:  "secret-refresh",
		Sources:  []int64{1},
	})
	if err != nil {
		t.Fatal(err)
	}

	readTask := func() (store.Task, taskDestination) {
		items, _, err := q.db.TaskPageFiltered("active", "", 0, "", 15, 0)
		if err != nil || len(items) == 0 {
			t.Fatalf("任务查询失败 %v", err)
		}
		cfg, err := svc.Load()
		if err != nil {
			t.Fatal(err)
		}
		return items[0], destinationForTask(items[0], cfg, nil)
	}

	task, dest := readTask()
	if dest.Provider != drive.ProviderGoogle {
		t.Fatalf("订阅已分配网盘，预期默认直传 Google Drive，实际 %+v", dest)
	}

	path := fmt.Sprintf("tasks/%d/destination", task.ID)

	// 1. 切换为本地 NAS（应覆盖订阅的 Google Drive 分配）
	q.request("POST", path, `{"destination":"local"}`, true)
	_, dest = readTask()
	if dest.Provider != "" || dest.Path != q.dir {
		t.Fatalf("切换为本地 NAS 失败: %+v", dest)
	}

	// 2. 切换回 Google Drive
	q.request("POST", path, `{"destination":"`+acc.ID+`"}`, true)
	_, dest = readTask()
	if dest.Provider != drive.ProviderGoogle || dest.Account != "user@example.com" {
		t.Fatalf("切换回 Google Drive 失败: %+v", dest)
	}

	// 3. 批量切换为本地 NAS
	q.request("POST", "tasks/batch", fmt.Sprintf(`{"ids":[%d],"action":"destination","destination":"local"}`, task.ID), true)
	_, dest = readTask()
	if dest.Provider != "" || dest.Path != q.dir {
		t.Fatalf("批量切换为本地 NAS 失败: %+v", dest)
	}

	// 4. 不存在的网盘账号应拒绝
	q.request("POST", path, `{"destination":"missing-account"}`, false)

	// 5. 正在下载中的任务不允许直接切换
	if err := q.db.Write(context.Background(), func(tx *store.Tx) error {
		b := store.Batch{Namespace: "main", Status: "running"}
		if e := tx.SaveBatch(&b); e != nil {
			return e
		}
		_, e := tx.StartTask(task.ID, b.ID)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	q.request("POST", path, `{"destination":"`+acc.ID+`"}`, false)
}
