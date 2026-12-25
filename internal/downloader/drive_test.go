package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/proxy"
)

type directDrive struct{}

func (directDrive) Acquire(context.Context) (*proxy.Lease, error) {
	return &proxy.Lease{Release: func() {}}, nil
}

func TestDriveBatch(t *testing.T) {
	f := setup(t, 2)
	data := bytes.Repeat([]byte{7}, 1024)
	sha := fmt.Sprintf("%x", sha256.Sum256(data))
	metadata := fmt.Sprintf(`{"id":"video","size":"1024","sha256Checksum":"%s"}`, sha)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" && r.Header.Get("Authorization") != "Bearer access" {
			t.Error("未携带授权")
		}
		switch r.URL.Path {
		case "/token":
			fmt.Fprint(w, `{"access_token":"access","expires_in":3600}`)
		case "/drive/v3/files/generateIds":
			fmt.Fprint(w, `{"ids":["video"]}`)
		case "/upload/drive/v3/files":
			w.Header().Set("Location", "https://www.googleapis.com/upload/test")
		case "/upload/test":
			body, _ := io.ReadAll(r.Body)
			if !bytes.Equal(body, data) || r.Header.Get("Content-Range") != "bytes 0-1023/1024" {
				t.Error("上传内容或范围不符")
			}
			http.Error(w, "模拟末块回执丢失", 404)
		case "/drive/v3/files/video":
			fmt.Fprint(w, metadata)
		default:
			t.Errorf("未预期的请求 %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer fake.Close()
	// 将全部 Google 请求限定到本机测试服务器。
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	http.DefaultTransport = &http.Transport{DialTLSContext: func(c context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(c, "tcp", fake.Listener.Addr().String())
	}}
	f.Drive = &drive.Service{DB: f.DB, Key: make([]byte, 32), Proxy: directDrive{}}
	must(t, f.Drive.Save(ctx, drive.Config{Accounts: []drive.Account{{ID: "acc1", Provider: drive.ProviderGoogle, Folder: "folder", Refresh: "private", Sources: []int64{1}}}}))
	f.Reserve = ^uint64(0)
	calls := 0
	f.m.DownloadHook = func(c context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		calls++
		if r.Cache.Mode != "disk" || r.Cache.SizeMB != 256 || r.DiskReserve != f.Reserve {
			t.Fatalf("未下发硬盘缓存设置 %+v", r.Cache)
		}
		if len(r.Items) != 1 || r.Stream == nil || r.Threads != 1 || r.Limit != 1 {
			t.Fatal("直传未独立运行")
		}
		return engine.DownloadBatchResult{}, r.Stream(c, data)
	}
	if e := f.RunOnce(ctx); e == nil || !strings.Contains(e.Error(), "404") {
		t.Fatalf("预期回执失败，实际 %v", e)
	}
	must(t, f.RunOnce(ctx))
	a := f.task(1)
	if calls != 1 || a.Status != "completed" || a.VerifiedSHA256 != sha || a.FinalPath != "https://drive.google.com/file/d/video/view" || f.task(2).Status != "pending" {
		t.Fatalf("直传恢复失败 %+v", a)
	}
	if entries, e := os.ReadDir(f.dir); e != nil || len(entries) != 0 {
		t.Fatal("不应写入本地视频", e)
	}
	must(t, f.RecoverOnStartup(ctx))
	if f.task(1).Status != "completed" {
		t.Fatal("重启后不应回退")
	}
}

func TestDriveNoLocalFallback(t *testing.T) {
	f := setup(t, 1)
	f.Drive = &drive.Service{DB: f.DB, Key: make([]byte, 32), Proxy: badDriveProxy{}}
	must(t, f.Drive.Save(ctx, drive.Config{Accounts: []drive.Account{{ID: "acc1", Provider: drive.ProviderGoogle, Folder: "folder", Sources: []int64{1}}}}))
	if !errors.Is(f.RunOnce(ctx), proxy.ErrProxyUnavailable) || f.task(1).Status != "pending" {
		t.Fatal("代理故障时不能改写本地")
	}
}

type badDriveProxy struct{}

func (badDriveProxy) Acquire(context.Context) (*proxy.Lease, error) {
	return nil, proxy.ErrProxyUnavailable
}
