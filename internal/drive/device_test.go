package drive

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type deviceTestProxy struct{}

func (deviceTestProxy) Acquire(context.Context) (*proxy.Lease, error) {
	return &proxy.Lease{Release: func() {}}, nil
}

// 使用本地服务接管所有网盘 OAuth 与 Graph 的 HTTPS 请求（DialTLSContext 直连明文测试服务器），避免测试访问外部网络。
func withDeviceServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	prev := http.DefaultTransport
	http.DefaultTransport = &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
	}
	t.Cleanup(func() {
		http.DefaultTransport = prev
		srv.Close()
	})
	return srv
}

func newDeviceService(t *testing.T) Service {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "device.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return Service{DB: db, Key: make([]byte, 32), Proxy: deviceTestProxy{}}
}

func TestGoogleDeviceFlow(t *testing.T) {
	var polls atomic.Int32
	srv := withDeviceServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device/code":
			fmt.Fprint(w, `{"verification_url":"https://www.google.com/device","user_code":"GOOG-CODE","device_code":"dev-1","expires_in":300,"interval":1}`)
		case "/token":
			_ = r.ParseForm()
			if r.Form.Get("client_id") != "g-cid" || r.Form.Get("client_secret") != "g-secret" {
				http.Error(w, "bad client", 400)
				return
			}
			if r.Form.Get("grant_type") == deviceGrant && polls.Add(1) <= 2 {
				w.WriteHeader(400)
				if polls.Load() == 1 {
					fmt.Fprint(w, `{"error":"authorization_pending"}`)
				} else {
					fmt.Fprint(w, `{"error":"slow_down"}`)
				}
				return
			}
			fmt.Fprint(w, `{"access_token":"at-1","refresh_token":"rt-1","expires_in":3600}`)
		case "/drive/v3/about":
			if r.Header.Get("Authorization") != "Bearer at-1" {
				http.Error(w, "unauthorized", 401)
				return
			}
			fmt.Fprint(w, `{"user":{"permissionId":"perm-123","emailAddress":"me@gmail.com"}}`)
		case "/drive/v3/files":
			fmt.Fprint(w, `{"id":"folder123"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	_ = srv

	// 通过默认凭据回退获取 Google ClientID / Secret。
	t.Setenv("TG_FNOS_GOOGLE_CLIENT_ID", "g-cid")
	t.Setenv("TG_FNOS_GOOGLE_CLIENT_SECRET", "g-secret")
	svc := newDeviceService(t)

	dev, err := svc.StartDevice(context.Background(), Account{Provider: ProviderGoogle})
	if err != nil {
		t.Fatal(err)
	}
	if dev.URL != "https://www.google.com/device" || dev.Code != "GOOG-CODE" || dev.acc.ClientID != "g-cid" || dev.acc.Secret != "g-secret" {
		t.Fatalf("设备登录信息不符 %+v", dev)
	}

	// 先验证 slow_down 与 pending 错误分类，再将间隔调短走完整 Wait 流程。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pollClient, err := svc.connect(ctx, dev.acc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dev.poll(ctx, pollClient); err != errDevicePending {
		t.Fatalf("预期 pending，实际 %v", err)
	}
	if _, err := dev.poll(ctx, pollClient); err != errDeviceSlow {
		t.Fatalf("预期 slow_down，实际 %v", err)
	}
	pollClient.close()

	dev.interval = 20 * time.Millisecond
	acc, err := dev.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if acc.ID != "" || acc.RemoteID != "perm-123" || acc.Email != "me@gmail.com" || acc.Folder != "folder123" || acc.Refresh != "rt-1" || acc.Provider != ProviderGoogle {
		t.Fatalf("Google 登录账号字段不符 %+v", acc)
	}

	// 账号不匹配场景：预设 RemoteID 与云端返回不一致。
	dev2, err := svc.StartDevice(context.Background(), Account{Provider: ProviderGoogle, ClientID: "g-cid", Secret: "g-secret", RemoteID: "other-user", Folder: "preset"})
	if err != nil {
		t.Fatal(err)
	}
	dev2.interval = 20 * time.Millisecond
	if _, err = dev2.Wait(ctx); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("预期账号不一致错误，实际 %v", err)
	}
}

func TestOneDriveDeviceFlowAndRefreshPersist(t *testing.T) {
	var mode atomic.Value
	mode.Store("pending")
	srv := withDeviceServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/common/oauth2/v2.0/devicecode":
			fmt.Fprint(w, `{"verification_uri":"https://www.microsoft.com/link","user_code":"MS-CODE","device_code":"ms-dev","expires_in":600,"interval":1}`)
		case "/common/oauth2/v2.0/token":
			_ = r.ParseForm()
			if r.Form.Get("client_id") != "ms-cid" {
				http.Error(w, "bad client", 400)
				return
			}
			if r.Form.Get("grant_type") == deviceGrant && mode.Load() == "pending" {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"slow_down"}`)
				return
			}
			if r.Form.Get("grant_type") == "refresh_token" {
				if r.Form.Get("refresh_token") != "ms-rt-1" {
					http.Error(w, "bad refresh", 400)
					return
				}
				fmt.Fprint(w, `{"access_token":"ms-at-2","refresh_token":"ms-rt-2","expires_in":3600}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"ms-at-1","refresh_token":"ms-rt-1","expires_in":3600}`)
		case "/v1.0/me/drive":
			if r.Method == http.MethodPost {
				fmt.Fprint(w, `{"id":"ms-folder"}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer ms-at-1" && r.Header.Get("Authorization") != "Bearer ms-at-2" {
				http.Error(w, "unauthorized", 401)
				return
			}
			fmt.Fprint(w, `{"id":"drive-99","owner":{"user":{"email":"me@outlook.com"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	_ = srv

	t.Setenv("TG_FNOS_ONEDRIVE_CLIENT_ID", "ms-cid")
	svc := newDeviceService(t)
	dev, err := svc.StartDevice(context.Background(), Account{Provider: ProviderOneDrive, Folder: "keep-folder"})
	if err != nil {
		t.Fatal(err)
	}
	if dev.URL != "https://www.microsoft.com/link" || dev.Code != "MS-CODE" || dev.acc.Secret != "" {
		t.Fatalf("OneDrive 设备参数错误 %+v", dev)
	}
	// 预设 slow_down 路径：先直接 poll 确认慢速分类，再切换为成功。
	c, err := svc.connect(context.Background(), dev.acc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dev.poll(context.Background(), c); err != errDeviceSlow {
		t.Fatalf("预期 slow_down，实际 %v", err)
	}
	c.close()

	mode.Store("ok")
	dev.interval = 20 * time.Millisecond
	acc, err := dev.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 预设 Folder 不应被覆盖，RemoteID 与 Email 从 Graph 获取。
	if acc.RemoteID != "drive-99" || acc.Email != "me@outlook.com" || acc.Folder != "keep-folder" || acc.Refresh != "ms-rt-1" || acc.Provider != ProviderOneDrive {
		t.Fatalf("OneDrive 账号字段不符 %+v", acc)
	}

	// 持久化账号后验证 refresh_token 轮换会写回配置而非覆盖其他账号。
	saved, err := svc.UpsertAccount(context.Background(), acc)
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.UpsertAccount(context.Background(), Account{Provider: ProviderGoogle, RemoteID: "g-remote", Refresh: "g-rt"})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := svc.connect(context.Background(), saved)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.close()
	if err = rc.authorize(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	cfg, err := svc.Load()
	if err != nil || len(cfg.Accounts) != 2 {
		t.Fatalf("加载配置失败 %v", err)
	}
	for _, a := range cfg.Accounts {
		if a.ID == saved.ID && a.Refresh != "ms-rt-2" {
			t.Fatalf("轮换后的 OneDrive refresh 未保存: %+v", a)
		}
		if a.ID == other.ID && a.Refresh != "g-rt" {
			t.Fatalf("其他账号 refresh 被覆盖: %+v", a)
		}
	}
}

func TestIsRemoteAndUpsertAccount(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://drive.google.com/file/d/abc/view":    true,
		"https://onedrive.live.com/view.aspx?resid=1": true,
		"https://tenant.sharepoint.com/:v:/s/x":       true,
		"https://drive.google.com.evil.org/file":      false,
		"https://evil.sharepoint.com.evil.org/file":   false,
		"http://drive.google.com/file":                false,
		"/vol1/downloads/video.mp4":                   false,
		"D:\\videos\\a.mp4":                           false,
	} {
		if got := IsRemote(raw); got != want {
			t.Errorf("IsRemote(%q) = %v, 期望 %v", raw, got, want)
		}
	}
	if (Account{Provider: ProviderGoogle, Folder: "abc"}).FolderURL() != "https://drive.google.com/drive/folders/abc" ||
		(Account{Provider: ProviderOneDrive, Folder: "abc"}).FolderURL() != "https://onedrive.live.com/" ||
		(Account{Provider: ProviderGoogle}).FolderURL() != "" {
		t.Fatal("FolderURL 返回不符")
	}
	if len(Providers()) != 4 || BindingKey(42) != "drive_binding:42" {
		t.Fatal("Providers / BindingKey 不符")
	}
	id1, err := NewAccountID()
	if err != nil || len(id1) != 32 {
		t.Fatalf("NewAccountID 异常 %q %v", id1, err)
	}
	if id2, _ := NewAccountID(); id2 == id1 {
		t.Fatal("NewAccountID 重复")
	}

	svc := newDeviceService(t)
	ctx := context.Background()
	acc1, err := svc.UpsertAccount(ctx, Account{Provider: ProviderGoogle, RemoteID: "rid-1", Email: "a@x.com", Refresh: "r1", Folder: "f1", ClientID: "c1", Secret: "s1"})
	if err != nil || acc1.ID == "" {
		t.Fatalf("首次新增失败 %v", err)
	}
	// 模拟绑定来源后直接按 RemoteID 更新，应保留 ID、Sources、空 Folder 回退。
	cfg, _ := svc.Load()
	cfg.Accounts[0].Sources = []int64{3, 4}
	if err := svc.Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	acc2, err := svc.UpsertAccount(ctx, Account{Provider: ProviderGoogle, RemoteID: "rid-1", Email: "new@x.com", Refresh: "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if acc2.ID != acc1.ID || acc2.Email != "new@x.com" || acc2.Refresh != "r2" || acc2.Folder != "f1" || len(acc2.Sources) != 2 {
		t.Fatalf("按 RemoteID 合并失败 %+v", acc2)
	}
	// 指定 ID 更新另一个账号。
	acc3, err := svc.UpsertAccount(ctx, Account{ID: acc1.ID, Provider: ProviderOneDrive, RemoteID: "rid-9", Email: "od@x.com", Refresh: "r3"})
	if err != nil || acc3.ID != acc1.ID {
		t.Fatalf("按 ID 更新失败 %+v %v", acc3, err)
	}
	if err := svc.UpdateRefresh(ctx, acc1.ID, "r4"); err != nil {
		t.Fatal(err)
	}
	finalCfg, err := svc.Load()
	if err != nil || len(finalCfg.Accounts) != 1 || finalCfg.Accounts[0].Refresh != "r4" || finalCfg.Accounts[0].Email != "od@x.com" {
		t.Fatalf("UpdateRefresh 异常 %+v %v", finalCfg, err)
	}
}

func TestBuiltinCredentialsFallback(t *testing.T) {
	prevGID, prevGSec, prevMID := builtinGoogleClientID, builtinGoogleClientSecret, builtinOneDriveClientID
	defer func() {
		builtinGoogleClientID, builtinGoogleClientSecret, builtinOneDriveClientID = prevGID, prevGSec, prevMID
	}()

	builtinGoogleClientID = "builtin-g-id"
	builtinGoogleClientSecret = "builtin-g-sec"
	builtinOneDriveClientID = "builtin-ms-id"

	t.Setenv("TG_FNOS_GOOGLE_CLIENT_ID", "")
	t.Setenv("TG_FNOS_GOOGLE_CLIENT_SECRET", "")
	t.Setenv("TG_FNOS_ONEDRIVE_CLIENT_ID", "")

	gid, gsec := DefaultCredentials(ProviderGoogle)
	if gid != "builtin-g-id" || gsec != "builtin-g-sec" {
		t.Fatalf("expected builtin google creds, got %q / %q", gid, gsec)
	}
	mid, msec := DefaultCredentials(ProviderOneDrive)
	if mid != "builtin-ms-id" || msec != "" {
		t.Fatalf("expected builtin onedrive creds, got %q / %q", mid, msec)
	}
	for _, p := range Providers() {
		wantDefault := p.ID == ProviderGoogle || p.ID == ProviderOneDrive
		if p.HasDefaultApp != wantDefault {
			t.Fatalf("expected provider %s HasDefaultApp=%v, got %v", p.ID, wantDefault, p.HasDefaultApp)
		}
	}

	// 运行时环境变量优先于构建内置凭据。
	t.Setenv("TG_FNOS_GOOGLE_CLIENT_ID", "env-g-id")
	gid, gsec = DefaultCredentials(ProviderGoogle)
	if gid != "env-g-id" || gsec != "builtin-g-sec" {
		t.Fatalf("expected env override for google id, got %q / %q", gid, gsec)
	}
}
