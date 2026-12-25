package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTelegramProfiles(t *testing.T) {
	f := newFixture(t, "development")
	f.request("GET", "profiles", "", 401)
	f.request("POST", "profiles", `{"name":"工作"}`, 401)
	f.request("DELETE", "profiles/0123456789abcdef", "", 401)
	f.setup()
	f.request("PUT", "profiles/main", `{"enabled":false}`, 400)
	f.request("DELETE", "profiles/main", "", 400)
	f.request("DELETE", "profiles/nonexistent", "", 404)
	f.request("DELETE", "profiles/0123456789abcdef", "", 404)
	f.request("POST", "profiles", `{"name":"  "}`, 400)
	f.request("POST", "profiles", "csrf", 403)
	var p profileSpec
	body := f.request("POST", "profiles", `{"name":"工作"}`, 200)
	if json.Unmarshal([]byte(body), &p) != nil || !profileID.MatchString(p.ID) {
		t.Fatal(body)
	}
	f.request("POST", "profiles", `{"name":"工作"}`, 409)
	f.request("PUT", "profiles/"+p.ID, `{"name":"第二账号"}`, 200)
	other := *f
	other.base += "/a/" + p.ID
	// 子账号只改变请求路径，管理台仍然使用同一个来源。
	request := func(method, path, body string, code int) string {
		t.Helper()
		r, err := http.NewRequest(method, other.base+"/api/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", f.base)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Requested-With", "XMLHttpRequest")
		res, err := f.client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var buf strings.Builder
		_, _ = io.Copy(&buf, res.Body)
		if res.StatusCode != code {
			t.Fatalf("%s %d %s", path, res.StatusCode, buf.String())
		}
		return buf.String()
	}
	if a, b := f.request("GET", "settings", "", 200), request("GET", "settings", "", 200); strings.Contains(a, p.ID) || !strings.Contains(b, p.ID) {
		t.Fatal("下载目录未隔离")
	}
	request("POST", "telegram/dialogs/refresh", "{}", 200)
	request("POST", "sources", `{"peer_key":"channel:1"}`, 200)
	if !strings.Contains(f.request("GET", "sources", "", 200), `"total":0`) {
		t.Fatal("主账号出现其他账号的订阅")
	}
	request("POST", "downloader/pause", `{"mode":"graceful"}`, 200)
	if !strings.Contains(f.request("GET", "dashboard", "", 200), `"download_paused":false`) {
		t.Fatal("暂停影响了主账号")
	}
	if strings.Count(f.request("GET", "profiles", "", 200), `"online":true`) != 2 {
		t.Fatal("两个账号未同时在线")
	}
	f.request("PUT", "profiles/"+p.ID, `{"enabled":false}`, 200)
	request("GET", "dashboard", "", 404)
	f.request("PUT", "profiles/"+p.ID, `{"enabled":true}`, 200)
	if !strings.Contains(request("GET", "sources", "", 200), `"total":1`) || !strings.Contains(request("GET", "dashboard", "", 200), `"download_paused":true`) {
		t.Fatal("重新启用后订阅或队列状态丢失")
	}

	// 删除已停用的空账号：清理私有目录和空媒体目录，且可复用名称。
	f.request("PUT", "profiles/"+p.ID, `{"enabled":false}`, 200)
	f.request("DELETE", "profiles/"+p.ID, "csrf", 403)
	f.request("DELETE", "profiles/"+p.ID, "", 200)
	if strings.Contains(f.request("GET", "profiles", "", 200), p.ID) {
		t.Fatal("已删除的账号仍在列表中")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.PkgVar, "accounts", p.ID)); !os.IsNotExist(err) {
		t.Fatalf("账号私有目录未清理: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.DefaultTarget, "Telegram-"+p.ID)); !os.IsNotExist(err) {
		t.Fatalf("空的账号媒体目录未清理: %v", err)
	}

	// 删除运行中且已有已下载视频的账号：停服并清理私有目录，但保留视频文件，且跨账号去重不受影响。
	f.request("PUT", "profiles/dedup", `{"enabled":true}`, 200)
	var p2 profileSpec
	body = f.request("POST", "profiles", `{"name":"第二账号"}`, 200)
	if json.Unmarshal([]byte(body), &p2) != nil || !profileID.MatchString(p2.ID) {
		t.Fatal(body)
	}
	videoFile := filepath.Join(f.cfg.DefaultTarget, "Telegram-"+p2.ID, "saved.mp4")
	if err := os.WriteFile(videoFile, []byte("video"), 0644); err != nil {
		t.Fatal(err)
	}
	f.request("DELETE", "profiles/"+p2.ID, "", 200)
	if strings.Contains(f.request("GET", "profiles", "", 200), p2.ID) {
		t.Fatal("运行中账号删除后仍在列表中")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.PkgVar, "accounts", p2.ID)); !os.IsNotExist(err) {
		t.Fatalf("运行中账号私有目录未清理: %v", err)
	}
	if _, err := os.Stat(videoFile); err != nil {
		t.Fatalf("已下载视频文件被误删: %v", err)
	}
	// 主账号在跨账号去重开启状态下仍可正常查询/操作。
	f.request("POST", "telegram/dialogs/refresh", "{}", 200)
	f.request("POST", "sources", `{"peer_key":"channel:1"}`, 200)
	request("GET", "dashboard", "", 404)

	var p3 profileSpec
	body = f.request("POST", "profiles", `{"name":"第三账号"}`, 200)
	if json.Unmarshal([]byte(body), &p3) != nil || !profileID.MatchString(p3.ID) {
		t.Fatal(body)
	}
	other.base = f.base + "/a/" + p3.ID
	f.request("POST", "auth/logout", "{}", 200)
	request("GET", "dashboard", "", 401)
}
