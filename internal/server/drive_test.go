package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func saveDriveTestConfig(t *testing.T, s *Server, cfg drive.Config) {
	t.Helper()
	if err := (&drive.Service{DB: s.db, Key: s.cfg.SecretKey}).Save(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func seedDriveSources(t *testing.T, db *store.Store, keys ...string) []store.Source {
	t.Helper()
	var out []store.Source
	err := db.Write(context.Background(), func(tx *store.Tx) error {
		for _, k := range keys {
			src := store.Source{AccountID: 1, PeerKey: k, Title: "频道 " + k, Enabled: true, PollIntervalSec: 60}
			if err := tx.SaveSource(&src); err != nil {
				return err
			}
			got, err := tx.SourceByPeer(1, k)
			if err != nil {
				return err
			}
			out = append(out, got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// mockDriveOAuth 启动本地 TLS OAuth/Drive Mock 服务，并将 Google/Microsoft 授权与 API 域名的连接重定向到该服务。
func mockDriveOAuth(t *testing.T, handler http.Handler) {
	t.Helper()
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	tsURL, _ := url.Parse(ts.URL)
	_, port, _ := net.SplitHostPort(tsURL.Host)

	// drive 客户端从 http.DefaultTransport.(*http.Transport) Clone，这里克隆原默认 Transport 并配置可信 CA 与目标重定向。
	origDefault := http.DefaultTransport
	origTr := origDefault.(*http.Transport)
	origDial := origTr.DialContext
	cloneTr := origTr.Clone()
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	cloneTr.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: "example.com"}
	cloneTr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		switch host {
		case "oauth2.googleapis.com", "www.googleapis.com", "login.microsoftonline.com", "graph.microsoft.com":
			return origDial(ctx, network, net.JoinHostPort("127.0.0.1", port))
		default:
			return origDial(ctx, network, addr)
		}
	}
	http.DefaultTransport = cloneTr
	t.Cleanup(func() { http.DefaultTransport = origDefault })
}

func TestDriveAuthAndSecretRedaction(t *testing.T) {
	f := newFixture(t, "development")
	f.request("GET", "drive", "", 401)
	f.request("PUT", "drive/cache", `{"mode":"disk","size_mb":256}`, 401)
	f.request("PUT", "drive/accounts/a", `{"sources":[]}`, 401)
	f.request("DELETE", "drive/accounts/a", "", 401)
	f.request("POST", "drive/device/start", `{}`, 401)
	f.request("GET", "drive/device/x", "", 401)
	f.request("DELETE", "drive/device/x", "", 401)

	f.setup()
	saveDriveTestConfig(t, f.Server, drive.Config{
		Cache: engine.StreamCache{Mode: "disk", SizeMB: 256},
		Accounts: []drive.Account{{
			ID:       "acc-1",
			Provider: "google",
			Email:    "owner@example.com",
			ClientID: "client-id-value",
			Secret:   "super-secret-value",
			Refresh:  "super-refresh-token",
			Folder:   "folder123",
			Sources:  []int64{},
		}},
	})
	// 配置在数据库中必须加密保存
	row, err := f.db.Setting("google_drive")
	if err != nil || !row.Encrypted || strings.Contains(row.Value, "super-secret-value") {
		t.Fatalf("网盘配置未加密或读取失败: %v", err)
	}

	b := f.request("GET", "drive", "", 200)
	for _, leak := range []string{"super-secret-value", "super-refresh-token", `"secret"`, `"refresh"`} {
		if strings.Contains(b, leak) {
			t.Fatalf("接口泄露了敏感凭据 %q: %s", leak, b)
		}
	}
	var got struct {
		Cache     engine.StreamCache   `json:"cache"`
		Providers []drive.ProviderInfo `json:"providers"`
		Accounts  []struct {
			ID        string  `json:"id"`
			Provider  string  `json:"provider"`
			Email     string  `json:"email"`
			Folder    string  `json:"folder"`
			FolderURL string  `json:"folder_url"`
			Sources   []int64 `json:"sources"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal([]byte(b), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Accounts) != 1 || got.Accounts[0].ID != "acc-1" || got.Accounts[0].FolderURL == "" || len(got.Providers) != 2 {
		t.Fatalf("GET /api/drive 响应结构不符: %s", b)
	}
	if got.Accounts[0].Sources == nil {
		t.Fatalf("sources 应返回空数组而非 null: %s", b)
	}
}

func TestDriveCacheValidation(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	// 0 个网盘账号时也应可正常读写缓存配置
	f.request("PUT", "drive/cache", `{"mode":"disk","size_mb":512}`, 200)
	var res struct {
		Cache engine.StreamCache `json:"cache"`
	}
	if err := json.Unmarshal([]byte(f.request("GET", "drive", "", 200)), &res); err != nil || res.Cache.Mode != "disk" || res.Cache.SizeMB != 512 {
		t.Fatalf("磁盘缓存保存失败: %+v %v", res, err)
	}
	f.request("PUT", "drive/cache", `{"mode":"memory","size_mb":64}`, 200)
	if err := json.Unmarshal([]byte(f.request("GET", "drive", "", 200)), &res); err != nil || res.Cache.Mode != "memory" || res.Cache.SizeMB != 64 {
		t.Fatalf("内存缓存保存失败: %+v %v", res, err)
	}

	invalid := []string{
		`{"mode":"disk","size_mb":15}`,
		`{"mode":"disk","size_mb":4097}`,
		`{"mode":"memory","size_mb":15}`,
		`{"mode":"memory","size_mb":257}`,
		`{"mode":"other","size_mb":64}`,
		`{"mode":"disk","size_mb":0}`,
	}
	for _, body := range invalid {
		f.request("PUT", "drive/cache", body, 400)
	}
	// 非法请求后配置保持不变
	if err := json.Unmarshal([]byte(f.request("GET", "drive", "", 200)), &res); err != nil || res.Cache.Mode != "memory" || res.Cache.SizeMB != 64 {
		t.Fatalf("非法请求不应覆盖已有缓存配置: %+v", res.Cache)
	}
}

func TestDriveAccountSourcesAndDelete(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	srcs := seedDriveSources(t, f.db, "channel_a", "channel_b", "channel_c")

	saveDriveTestConfig(t, f.Server, drive.Config{
		Cache: engine.StreamCache{Mode: "disk", SizeMB: 256},
		Accounts: []drive.Account{
			{ID: "acc-1", Provider: "google", Folder: "f1"},
			{ID: "acc-2", Provider: drive.ProviderOneDrive, Folder: "f2"},
		},
	})

	// 正常分配
	f.request("PUT", "drive/accounts/acc-1", fmt.Sprintf(`{"sources":[%d,%d]}`, srcs[0].ID, srcs[1].ID), 200)
	// 重复 source ID 拒绝
	f.request("PUT", "drive/accounts/acc-1", fmt.Sprintf(`{"sources":[%d,%d]}`, srcs[0].ID, srcs[0].ID), 400)
	// 未知 source ID 拒绝
	f.request("PUT", "drive/accounts/acc-1", `{"sources":[999999]}`, 400)
	// 跨账号冲突拒绝
	body := f.request("PUT", "drive/accounts/acc-2", fmt.Sprintf(`{"sources":[%d]}`, srcs[1].ID), 400)
	if !strings.Contains(body, "其他网盘账号") {
		t.Fatalf("冲突错误提示应清晰说明已被其他账号占用: %s", body)
	}
	// 分配给自己已有的订阅不冲突
	f.request("PUT", "drive/accounts/acc-1", fmt.Sprintf(`{"sources":[%d]}`, srcs[0].ID), 200)
	// 不存在的账号返回 404
	f.request("PUT", "drive/accounts/missing", `{"sources":[]}`, 404)
	f.request("DELETE", "drive/accounts/missing", "", 404)

	// 检查持久化结果未被失败请求破坏
	cfg, err := (&drive.Service{DB: f.db, Key: f.cfg.SecretKey}).Load()
	if err != nil || len(cfg.Accounts) != 2 || len(cfg.Accounts[0].Sources) != 1 || cfg.Accounts[0].Sources[0] != srcs[0].ID {
		t.Fatalf("订阅分配持久化异常: %+v %v", cfg, err)
	}

	// 删除账号
	f.request("DELETE", "drive/accounts/acc-1", "", 200)
	f.request("DELETE", "drive/accounts/acc-1", "", 404)
	cfg, err = (&drive.Service{DB: f.db, Key: f.cfg.SecretKey}).Load()
	if err != nil || len(cfg.Accounts) != 1 || cfg.Accounts[0].ID != "acc-2" {
		t.Fatalf("删除账号结果异常: %+v %v", cfg, err)
	}
}

func TestDriveDeviceFlowLifecycle(t *testing.T) {
	var polls int32
	var mu sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("POST /device/code", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("client_id") != "test-client" {
			http.Error(w, "bad client", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"verification_url": "https://www.google.com/device",
			"user_code":        "ABCD-EFGH",
			"device_code":      "dev-secret-code",
			"expires_in":       900,
			"interval":         1,
		})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		// 第一次轮询返回 pending，第二次返回令牌，覆盖 pending -> done 状态迁移
		mu.Lock()
		polls++
		n := polls
		mu.Unlock()
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-token-value",
			"refresh_token": "refresh-token-secret",
			"expires_in":    3600,
		})
	})
	mux.HandleFunc("GET /drive/v3/about", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"user": map[string]any{"permissionId": "perm-user-1", "emailAddress": "alice@example.com"},
		})
	})
	mux.HandleFunc("POST /drive/v3/files", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "folderABC123"})
	})
	mockDriveOAuth(t, mux)

	f := newFixture(t, "development")
	f.setup()

	// 参数校验：未知 provider、缺少凭据与不存在账号均拒绝
	f.request("POST", "drive/device/start", `{"provider":"dropbox","client_id":"x"}`, 400)
	f.request("POST", "drive/device/start", `{"provider":"google","client_id":"","secret":""}`, 400)
	f.request("POST", "drive/device/start", `{"provider":"google","account_id":"nonexistent"}`, 404)

	// 开启设备登录
	startBody := f.request("POST", "drive/device/start", `{"provider":"google","client_id":"test-client","secret":"device-secret-value"}`, 200)
	if strings.Contains(startBody, "device-secret-value") {
		t.Fatal("start 响应不应回显 secret")
	}
	var started struct {
		LoginID   string    `json:"login_id"`
		Provider  string    `json:"provider"`
		URL       string    `json:"url"`
		Code      string    `json:"code"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(startBody), &started); err != nil {
		t.Fatal(err)
	}
	if started.LoginID == "" || started.Provider != "google" || started.URL != "https://www.google.com/device" || started.Code != "ABCD-EFGH" || started.ExpiresAt.IsZero() {
		t.Fatalf("start 响应字段异常: %s", startBody)
	}

	// 另一个登录会话不可查看或取消该设备登录
	ownerJar := f.client.Jar
	f.client = client() // 切换为全新的 HTTP 客户端
	f.login()           // 创建另一个独立管理会话
	f.request("GET", "drive/device/"+started.LoginID, "", 404)
	f.request("DELETE", "drive/device/"+started.LoginID, "", 404)

	// 恢复原会话轮询直至完成
	f.client.Jar = ownerJar
	deadline := time.Now().Add(15 * time.Second)
	var status struct {
		Status    string `json:"status"`
		Error     string `json:"error"`
		AccountID string `json:"account_id"`
	}
	for {
		b := f.request("GET", "drive/device/"+started.LoginID, "", 200)
		if err := json.Unmarshal([]byte(b), &status); err != nil {
			t.Fatal(err)
		}
		if status.Status == "done" || status.Status == "error" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("设备登录轮询超时: %s", b)
		}
		time.Sleep(150 * time.Millisecond)
	}
	if status.Status != "done" || status.AccountID == "" || status.Error != "" {
		t.Fatalf("设备登录未完成: %+v", status)
	}

	// 验证账号已保存且敏感字段不回显
	b := f.request("GET", "drive", "", 200)
	if strings.Contains(b, "refresh-token-secret") || strings.Contains(b, "device-secret-value") {
		t.Fatalf("登录后泄露了令牌: %s", b)
	}
	if !strings.Contains(b, "alice@example.com") || !strings.Contains(b, status.AccountID) {
		t.Fatalf("未找到新登录的账号: %s", b)
	}

	// 删除后会话不可再查
	f.request("DELETE", "drive/device/"+started.LoginID, "", 200)
	f.request("GET", "drive/device/"+started.LoginID, "", 404)
	f.request("DELETE", "drive/device/"+started.LoginID, "", 404)
}

func TestDriveDevicePendingAndReauth(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /device/code", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"verification_url": "https://www.google.com/device",
			"user_code":        "ZZZZ-1111",
			"device_code":      "dev-code-pending",
			"expires_in":       900,
			"interval":         60,
		})
	})
	mockDriveOAuth(t, mux)

	f := newFixture(t, "development")
	f.setup()

	// 预置账号，测试 account_id 重新授权时沿用已有 Folder/Sources/ClientID
	srcs := seedDriveSources(t, f.db, "reauth_chan")
	saveDriveTestConfig(t, f.Server, drive.Config{
		Accounts: []drive.Account{{
			ID:       "reauth-1",
			Provider: "google",
			Folder:   "existingFolder",
			ClientID: "cid",
			Secret:   "sec",
			Sources:  []int64{srcs[0].ID},
		}},
	})

	startBody := f.request("POST", "drive/device/start", `{"provider":"google","client_id":"","secret":"","account_id":"reauth-1"}`, 200)
	var started struct {
		LoginID string `json:"login_id"`
	}
	_ = json.Unmarshal([]byte(startBody), &started)
	if started.LoginID == "" {
		t.Fatalf("重新授权启动失败: %s", startBody)
	}

	pollBody := f.request("GET", "drive/device/"+started.LoginID, "", 200)
	var st struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal([]byte(pollBody), &st)
	if st.Status != "pending" {
		t.Fatalf("新会话应为 pending: %s", pollBody)
	}

	f.request("DELETE", "drive/device/"+started.LoginID, "", 200)
	f.request("GET", "drive/device/"+started.LoginID, "", 404)
}

func TestDriveQuotas(t *testing.T) {
	f := newFixture(t, "development")
	f.request("GET", "drive/quotas", "", 401)
	f.setup()
	saveDriveTestConfig(t, f.Server, drive.Config{Cache: engine.StreamCache{Mode: "disk", SizeMB: 256}, Accounts: []drive.Account{
		{ID: "google-1", Provider: "google", Email: "test@example.com", ClientID: "demo", Refresh: "private-refresh", Folder: "folder123"},
		{ID: "ms-1", Provider: "onedrive", Refresh: "other-refresh"},
	}})
	var calls atomic.Int32
	mockDriveOAuth(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			fmt.Fprint(w, `{"access_token":"test-access","expires_in":3600}`)
		case "/drive/v3/about":
			calls.Add(1)
			if r.URL.Query().Get("fields") != "storageQuota(limit,usage)" {
				t.Error("配额请求字段错误")
			}
			fmt.Fprint(w, `{"storageQuota":{"limit":"5497558138880","usage":"19865997"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	for range 2 {
		body := f.request("GET", "drive/quotas", "", 200)
		var rows []quotaEntry
		if json.Unmarshal([]byte(body), &rows) != nil || len(rows) != 1 || rows[0].Failed || rows[0].Total == nil || *rows[0].Total != 5497558138880 || rows[0].Used != 19865997 || strings.Contains(body, "private-refresh") {
			t.Fatalf("配额错误 %s", body)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("未复用配额缓存")
	}
}
