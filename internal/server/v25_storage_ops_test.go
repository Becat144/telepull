package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func newStorageOpsFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, "development")
	f.setup()
	f.mu.Lock()
	f.stopWorkers()
	f.mu.Unlock()
	return f
}

func createVerifiedAsset(t *testing.T, f *fixture, sourceID int64, accountID int64, peerKey string, msgID int64, path string, createdOffset time.Duration) store.Asset {
	t.Helper()
	payload := []byte(fmt.Sprintf("tgdl:%s:%d", peerKey, msgID))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	asset := store.Asset{
		AccountID: accountID, SourceID: sourceID, PeerKey: peerKey, MsgID: msgID,
		Kind: "telegram", FinalPath: path, Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:]),
	}
	if err := f.db.UpsertAsset(f.ctx, &asset); err != nil {
		t.Fatal(err)
	}
	created := time.Now().Add(createdOffset).Unix()
	if err := f.db.Write(f.ctx, func(tx *store.Tx) error {
		return tx.MarkAssetCreated(asset.ID, created)
	}); err != nil {
		t.Fatal(err)
	}
	return asset
}

func findIntegrityItem(t *testing.T, f *fixture, assetID int64) map[string]any {
	t.Helper()
	res := f.reqJSON("GET", "integrity/results?limit=200", nil, 200)
	items, ok := res["items"].([]any)
	if !ok {
		t.Fatalf("unexpected integrity results: %+v", res)
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if ok && item["asset_id"] == float64(assetID) {
			return item
		}
	}
	t.Fatalf("integrity result for asset %d not found: %+v", assetID, res)
	return nil
}

func findAssetInList(t *testing.T, f *fixture, assetID int64) map[string]any {
	t.Helper()
	res := f.reqJSON("GET", "assets?limit=200", nil, 200)
	items, ok := res["items"].([]any)
	if !ok {
		t.Fatalf("unexpected asset list: %+v", res)
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if ok && item["id"] == float64(assetID) {
			return item
		}
	}
	return nil
}

func TestV25StorageOps_RetentionTrashIntegrityRepairMatrix(t *testing.T) {
	f := newStorageOpsFixture(t)
	accountID := f.extAccountID()
	if accountID <= 0 {
		t.Fatal("测试账号未初始化")
	}
	root := f.cfg.AllowedRoots[0]
	dataDir := filepath.Join(root, "storage-ops", "retention")

	// #39 外部只读导入：入库后不得移动文件，也绝不进入清理候选。
	externalFile := filepath.Join(dataDir, "external", "ext.mp4")
	if err := os.MkdirAll(filepath.Dir(externalFile), 0o755); err != nil {
		t.Fatal(err)
	}
	externalPayload := []byte("external read only")
	if err := os.WriteFile(externalFile, externalPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	importPreview := f.reqJSON("POST", "library/imports", M{"root_dir": filepath.Dir(externalFile)}, 200)
	planID := importPreview["plan_id"].(string)
	f.reqJSON("POST", "library/imports/"+planID+"/commit", M{"request_id": "storage-ops-external", "revision": importPreview["revision"]}, 200)
	externalAsset, err := f.db.AssetByPath(accountID, externalFile)
	if err != nil {
		t.Fatal(err)
	}
	if externalAsset.Kind != "external" || !externalAsset.Protected {
		t.Fatalf("unexpected external asset: %+v", externalAsset)
	}
	if got, _ := os.ReadFile(externalFile); string(got) != string(externalPayload) {
		t.Fatal("external file changed after import")
	}

	// 种子来源与两个 Telegram 资产，保证清理候选与补档来源链路完整。
	source := store.Source{AccountID: accountID, PeerKey: "channel:990001", PeerType: "channel", RawPeerID: 990001, TDLChatArg: "990001", Title: "Storage Ops Source", Enabled: true}
	if err := f.db.Write(f.ctx, func(tx *store.Tx) error { return tx.SaveSource(&source) }); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(dataDir, "telegram", "old.mp4")
	newPath := filepath.Join(dataDir, "telegram", "new.mp4")
	assetOld := createVerifiedAsset(t, f, source.ID, accountID, source.PeerKey, 8801, oldPath, -2*24*time.Hour)
	assetNew := createVerifiedAsset(t, f, source.ID, accountID, source.PeerKey, 8802, newPath, -1*time.Hour)

	// #38 自动清理：仅选中最旧资产，同时保留 min_keep_count。
	f.reqJSON("PUT", "retention/policy", M{
		"enabled": true, "max_age_days": 1, "min_keep_count": 1, "purge_grace_days": 7,
		"trash_dir": filepath.Join(root, "storage-ops-trash"),
	}, 200)
	plan := f.reqJSON("POST", "retention/plans", M{"source_id": source.ID}, 200)
	if plan["total_bytes"] != float64(assetOld.Size) {
		t.Fatalf("retention candidates: %+v", plan)
	}
	commit := f.reqJSON("POST", fmt.Sprintf("retention/plans/%s/commit", plan["plan_id"]), M{"request_id": "storage-ops-retention", "revision": plan["revision"]}, 200)
	if commit["trashed"] != float64(1) || commit["excluded"] != float64(1) {
		t.Fatalf("retention commit: %+v", commit)
	}
	trash := f.reqJSON("GET", "trash", nil, 200)
	items := trash["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("trash entries: %+v", trash)
	}
	entry := items[0].(map[string]any)
	if entry["asset_id"] != float64(assetOld.ID) || entry["state"] != "trashed" {
		t.Fatalf("wrong trash entry: %+v", entry)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old asset should be moved away: %v", err)
	}
	excluded, err := f.db.HasRetentionExclusion(accountID, assetOld.PeerKey, assetOld.MsgID)
	if err != nil || !excluded {
		t.Fatalf("retention exclusion: excluded=%v err=%v", excluded, err)
	}
	if got := findAssetInList(t, f, assetNew.ID); got == nil {
		t.Fatalf("assetNew should remain healthy")
	}

	// #44 完整性巡检只记录观察结果，不覆盖资产基线摘要。
	if err := os.Remove(newPath); err != nil {
		t.Fatal(err)
	}
	integrity := f.reqJSON("POST", "integrity/runs", M{"mode": "quick"}, 200)
	checked, ok := integrity["checked"].(float64)
	if !ok || checked != 2 {
		t.Fatalf("integrity checked: %+v", integrity)
	}
	missing := findIntegrityItem(t, f, assetNew.ID)
	if missing["state"] != "missing" {
		t.Fatalf("assetNew integrity state: %+v", missing)
	}
	current, err := f.db.GetAsset(assetNew.ID)
	if err != nil || current.SHA256 == "" || current.SHA256 != assetNew.SHA256 {
		t.Fatalf("assetNew SHA baseline changed: asset=%+v err=%v", current, err)
	}

	// #45 补档：外部导入与回收排除资产必须跳过，健康资产生成人工处理记录。
	repair := f.reqJSON("POST", "repairs", M{"asset_ids": []int64{externalAsset.ID, assetOld.ID, assetNew.ID}}, 200)
	if repair["excluded_skipped"] != float64(2) || repair["created"] != float64(1) {
		t.Fatalf("repair response: %+v", repair)
	}
	repairItems := repair["items"].([]any)
	if len(repairItems) != 1 || repairItems[0].(map[string]any)["asset_id"] != float64(assetNew.ID) {
		t.Fatalf("unexpected repair items: %+v", repairItems)
	}

	// 回收恢复：文件还原后同步解除清理排除。
	f.reqJSON("POST", fmt.Sprintf("trash/%.0f/restore", entry["id"].(float64)), M{}, 200)
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("restored file missing: %v", err)
	}
	excluded, err = f.db.HasRetentionExclusion(accountID, assetOld.PeerKey, assetOld.MsgID)
	if err != nil || excluded {
		t.Fatalf("retention exclusion after restore: excluded=%v err=%v", excluded, err)
	}
}

func TestV25StorageOps_PoolsWebDAVProxyHealthAndRecovery(t *testing.T) {
	f := newStorageOpsFixture(t)
	accountID := f.extAccountID()
	root := f.cfg.AllowedRoots[0]

	// #37 存储池：保存两个授权成员并验证容量预览。
	poolDir1 := filepath.Join(root, "pools-a")
	poolDir2 := filepath.Join(root, "pools-b")
	if err := os.MkdirAll(poolDir1, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(poolDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	saved := f.reqJSON("PUT", "storage/pools", M{"pools": []M{{
		"name": "media-pool", "enabled": true, "strategy": "ordered", "min_free_mb": 16,
		"members": []M{{"path": poolDir1, "weight": 1}, {"path": poolDir2, "weight": 2}},
	}}}, 200)
	poolItems := saved["items"].([]any)
	if len(poolItems) != 1 {
		t.Fatalf("pool save: %+v", saved)
	}
	poolItem := poolItems[0].(map[string]any)
	if got := f.reqJSON("GET", "storage/pools", nil, 200); len(got["items"].([]any)) != 1 {
		t.Fatalf("pool list: %+v", got)
	}
	poolID := int64(poolItem["id"].(float64))
	preview := f.reqJSON("POST", "storage/pools/preview", M{"pool_id": poolID, "file_size": 1024}, 200)
	previewMembers := preview["members"].([]any)
	if len(previewMembers) != 2 || preview["selected_member"] == nil {
		t.Fatalf("pool preview: %+v", preview)
	}

	// #40 WebDAV 探测、账号创建与脱敏更新。
	folder := "webdav-folder"
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodOptions:
			w.Header().Set("DAV", "1, 2")
			w.Header().Set("Allow", "OPTIONS, HEAD, GET, PROPFIND, PUT, MKCOL, DELETE, MOVE")
			w.WriteHeader(http.StatusOK)
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><D:multistatus xmlns:D="DAV:"><D:response><D:href>%s</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response></D:multistatus>`, r.URL.EscapedPath())
		case http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
		case "MOVE":
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(dav.Close)
	probe := f.reqJSON("POST", "drive/probe", M{"provider": "webdav", "endpoint": dav.URL, "username": "user", "password": "pass", "folder": folder}, 200)
	if probe["ok"] != true || probe["upload_mode"] == "" {
		t.Fatalf("webdav probe: %+v", probe)
	}
	account := f.reqJSON("POST", "drive/accounts", M{
		"provider": "webdav", "endpoint": dav.URL, "username": "user", "password": "pass", "folder": folder,
	}, 200)
	rawAccount, _ := json.Marshal(account)
	if strings.Contains(string(rawAccount), `"pass"`) {
		t.Fatalf("drive account leaked password: %s", rawAccount)
	}
	accountView := account["account"].(map[string]any)
	accountIDText := fmt.Sprint(accountView["id"])
	if accountView["has_secret"] != true {
		t.Fatalf("drive account secret flag: %+v", accountView)
	}
	updated := f.reqJSON("PUT", "drive/accounts/"+accountIDText, M{
		"provider": "webdav", "endpoint": dav.URL, "username": "user", "folder": "updated-folder", "keep_secret": true,
	}, 200)
	rawUpdated, _ := json.Marshal(updated)
	updatedView := updated["account"].(map[string]any)
	if strings.Contains(string(rawUpdated), `"pass"`) || updatedView["folder"] != "updated-folder" {
		t.Fatalf("drive account update: %s %+v", rawUpdated, updatedView)
	}

	// #41/#42 故障切换与代理排序配置。
	failover := f.reqJSON("GET", "proxy/failover", nil, 200)
	if failover["enabled"] != false {
		t.Fatalf("default proxy failover: %+v", failover)
	}
	savedFailover := f.reqJSON("PUT", "proxy/failover", M{
		"enabled": true, "candidate_node_ids": []string{}, "failure_threshold": 3, "cooldown_sec": 60, "auto_failback": true,
	}, 200)
	if savedFailover["enabled"] != true || savedFailover["cooldown_sec"] != float64(60) {
		t.Fatalf("proxy failover save: %+v", savedFailover)
	}
	if events := f.reqJSON("GET", "proxy/failover/events", nil, 200); events["items"] == nil {
		t.Fatalf("failover events: %+v", events)
	}
	ranking := f.reqJSON("GET", "proxy/ranking", nil, 200)
	if ranking["auto_apply"] != false {
		t.Fatalf("default proxy ranking: %+v", ranking)
	}
	savedRanking := f.reqJSON("PUT", "proxy/ranking", M{
		"enabled": true, "auto_apply": true, "monthly_budget_mb": 500, "interval_min": 5,
	}, 200)
	if savedRanking["auto_apply"] != true || savedRanking["interval_min"] != float64(5) {
		t.Fatalf("proxy ranking save: %+v", savedRanking)
	}

	// #49 健康指标有认证边界，阈值更新可即时生效。
	unauth := newFixture(t, "development")
	unauth.request("GET", "health/metrics", "", 401)
	metrics := f.reqJSON("GET", "health/metrics", nil, 200)
	if metrics["scope"] == nil || metrics["thresholds"] == nil {
		t.Fatalf("health metrics: %+v", metrics)
	}
	f.reqJSON("PUT", "health/thresholds", M{"cpu_percent": 72.5, "rss_mb": 512}, 200)

	// #50 自动恢复：手动暂停与系统暂停严格隔离。
	pauseOut := f.reqJSON("POST", "downloader/pause", M{"mode": "immediate"}, 200)
	if pauseOut["paused"] != true {
		t.Fatalf("pause queue: %+v", pauseOut)
	}
	source := store.Source{AccountID: accountID, PeerKey: "channel:990002", PeerType: "channel", RawPeerID: 990002, TDLChatArg: "990002", Title: "Recovery Source", Enabled: true}
	if err := f.db.Write(f.ctx, func(tx *store.Tx) error { return tx.SaveSource(&source) }); err != nil {
		t.Fatal(err)
	}
	var userTaskID, storageTaskID int64
	err := f.db.Write(f.ctx, func(tx *store.Tx) error {
		var writeErr error
		userTaskID, writeErr = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: source.ID, PeerKey: source.PeerKey, MsgID: 990201,
			FileName: "user-paused.mp4", FileSize: 4096, Status: "paused", PauseReason: "user",
		}})
		if writeErr != nil {
			return writeErr
		}
		if writeErr = tx.Pause(store.Fence{ID: userTaskID}, "user"); writeErr != nil {
			return writeErr
		}
		storageTaskID, writeErr = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
			AccountID: accountID, SourceID: source.ID, PeerKey: source.PeerKey, MsgID: 990202,
			FileName: "storage-paused.mp4", FileSize: 4096, Status: "paused", PauseReason: "storage_unavailable",
		}})
		if writeErr != nil {
			return writeErr
		}
		return tx.Pause(store.Fence{ID: storageTaskID}, "storage_unavailable")
	})
	if err != nil {
		t.Fatal(err)
	}
	userTask, err := f.db.Task(userTaskID)
	if err != nil || userTask.Status != "paused" || userTask.PauseReason != "user" {
		t.Fatalf("user task seed: %+v err=%v", userTask, err)
	}
	if blocked, err := f.db.CountBlockedRecoveryTasks(); err != nil || blocked < 1 {
		t.Fatalf("blocked tasks: %d err=%v", blocked, err)
	}
	check := f.reqJSON("POST", "recovery/check", M{}, 200)
	if check["resumed_tasks"] != float64(0) {
		t.Fatalf("recovery check resumed while paused: %+v", check)
	}
	status := f.reqJSON("GET", "recovery/status", nil, 200)
	if status["manual_paused"] != true || status["blocked_tasks"] != float64(1) {
		t.Fatalf("recovery status: %+v", status)
	}
	userTask, err = f.db.Task(userTaskID)
	if err != nil || userTask.Status != "paused" || userTask.PauseReason != "user" {
		t.Fatalf("user task changed: %+v err=%v", userTask, err)
	}
	storageTask, err := f.db.Task(storageTaskID)
	if err != nil || storageTask.Status != "paused" || storageTask.PauseReason != "storage_unavailable" {
		t.Fatalf("storage task changed: %+v err=%v", storageTask, err)
	}
}
