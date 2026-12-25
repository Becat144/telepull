package drive

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestOneDriveQuickXor(t *testing.T) {
	var state oneState
	data := make([]byte, 256)
	for i := range data {
		data[i] = byte(i)
	}
	state.add(data[:17], 0)
	state.add(data[17:], 17)
	want := []byte{66, 65, 132, 125, 40, 172, 101, 192, 59, 147, 225, 66, 135, 189, 107, 217, 214, 194, 107, 38}
	if state.checksum(256) != base64.StdEncoding.EncodeToString(want) {
		t.Fatal("QuickXorHash 与已知结果不符")
	}
}

func TestOneDriveStreamingRecovery(t *testing.T) {
	db, e := store.Open(filepath.Join(t.TempDir(), "drive.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ctx := context.Background()
	svc := Service{DB: db}
	task := store.Task{ID: 7, SourceID: 2, MsgID: 8, FileName: "视频?.mp4", FileSize: onePart + 3}
	part := make([]byte, onePart)
	sha := fmt.Sprintf("%x", sha256.Sum256(append(part, []byte("abc")...)))
	quick := base64.StdEncoding.EncodeToString([]byte{97, 16, 195, 24, 0, 0, 0, 0, 0, 0, 0, 0, 3, 0, 5, 0, 0, 0, 0, 0})
	const web = "https://onedrive.live.com/view.aspx?resid=abc"
	const upload = "https://sn3302.up.1drv.com/up/test?auth=private"
	receipt := fmt.Sprintf(`{"id":"final","size":327683,"webUrl":"%s","file":{"hashes":{"quickXorHash":"%s"}}}`, web, quick)
	var creates, puts, probes, lookups int
	tr := roundTrip(func(r *http.Request) (*http.Response, error) {
		response := func(status int, data string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data))}, nil
		}
		if r.URL.Host == "graph.microsoft.com" {
			if r.Header.Get("Authorization") != "Bearer token" {
				t.Fatal("未设置 Graph 授权")
			}
			if r.Method == "POST" {
				if !strings.HasSuffix(r.URL.Path, "/2_8_7_视频_.mp4:/createUploadSession") {
					t.Fatal("目标路径错误")
				}
				creates++
				return response(200, `{"uploadUrl":"`+upload+`"}`)
			}
			lookups++
			return response(200, receipt)
		}
		if r.URL.String() != upload || r.Header.Get("Authorization") != "" {
			t.Fatal("会话上传地址或认证头不符合要求")
		}
		if r.Method == "GET" {
			probes++
			return response(200, `{"nextExpectedRanges":["327680-"]}`)
		}
		puts++
		if puts == 1 {
			if r.Header.Get("Content-Range") != "bytes 0-327679/327683" {
				t.Fatal("首块范围无效")
			}
			return response(503, "")
		}
		if r.Header.Get("Content-Range") != "bytes 327680-327682/327683" {
			t.Fatal("尾块范围无效")
		}
		return response(404, "")
	})
	c := &client{acc: Account{ID: "one", Provider: "onedrive", Folder: "folder!1"}, token: "token", expires: time.Now().Add(time.Hour), http: &http.Client{Transport: tr}}
	u, e := svc.startOneDrive(ctx, c, task)
	if e != nil {
		t.Fatal(e)
	}
	if e = u.Write(ctx, part); e != nil || u.SHA != "" {
		t.Fatal("首块恢复异常", e)
	}
	if e = u.Write(ctx, []byte("abc")); e != nil || u.SHA != sha || u.Path() != web {
		t.Fatal("末块恢复异常", e)
	}
	retry, e := svc.startOneDrive(ctx, c, task)
	if e != nil || retry.SHA != sha || retry.Path() != web {
		t.Fatal("重启后未核实远端文件", e)
	}
	c.acc.ID = "two"
	other, e := svc.startOneDrive(ctx, c, task)
	if e != nil || other.key == u.key || other.SHA != "" {
		t.Fatal("未隔离账号", e)
	}
	if creates != 2 || puts != 2 || probes != 1 || lookups != 2 {
		t.Fatal("请求次数异常", creates, puts, probes, lookups)
	}
}

func TestOneDriveRejectBadResponse(t *testing.T) {
	for _, url := range []string{"http://example.up.1drv.com/file", "https://onedrive.live.com.example.org/file", "https://usr@tenant.sharepoint.com/file", "https://localhost/upload", "https://example.sharepoint.com:8443/upload"} {
		if oneSafeURL(url, true) || oneSafeURL(url, false) {
			t.Fatal("不允许的 OneDrive 地址已通过校验")
		}
	}
	u := Upload{size: 10}
	f := oneItem{ID: "1", WebURL: "https://tenant.sharepoint.com/myfile", Size: 10}
	f.File.Hashes.QuickXorHash = "bad"
	if u.verifyOne(f, "sha", "correct") == nil || u.SHA != "" {
		t.Fatal("错误校验值被接受")
	}
	f.Size = 11
	if u.verifyOne(f, "sha", "bad") == nil || u.SHA != "" {
		t.Fatal("错误大小被接受")
	}
}
