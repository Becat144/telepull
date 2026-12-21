package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/downloader"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/scanner"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type queueAPI struct {
	*Server
	*http.ServeMux
	t   *testing.T
	dir string
}

func newQueueAPI(t *testing.T) *queueAPI {
	t.Helper()
	ctx := context.Background()
	base, dir := t.TempDir(), t.TempDir()
	db, e := store.Open(filepath.Join(base, "api.db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	mockEngine := mock.New()
	ss, e := engine.NewSessions(ctx, mockEngine, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = db.Write(ctx, func(tx *store.Tx) error { return tx.SaveDialog(mockEngine.Dialogs[0]) }); e != nil {
		t.Fatal(e)
	}
	roots := []string{dir}
	s := &Server{db: db, cfg: config.Config{AllowedRoots: roots}, settings: Settings{MediaMode: "tvshow", DefaultTarget: dir, Rule: ruleengine.DefaultRule()}, sessions: ss, poller: poller.New(db, ss), scanner: scanner.New(db, ss), dl: downloader.New(db, ss, base, roots)}
	m := http.NewServeMux()
	s.registerQueue(m)
	return &queueAPI{s, m, t, dir}
}

func (q *queueAPI) request(method, path, body string, success bool) M {
	q.t.Helper()
	r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	q.ServeMux.ServeHTTP(w, r)
	if (w.Code/100 == 2) != success {
		q.t.Fatalf("%s %s 状态 %d %s", method, path, w.Code, w.Body.String())
	}
	var v M
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		q.t.Fatal(w.Body.String(), err)
	}
	return v
}

func TestQueueSourceScanAndControl(t *testing.T) {
	q := newQueueAPI(t)
	q.request("POST", "sources", `{"peer_key":"channel:1","filter_rules":{"min_size_mb":-1}}`, false)
	q.request("POST", "sources", `{"peer_key":"channel:1","naming_template":"../file"}`, false)
	q.request("POST", "sources", `{"peer_key":"channel:1","poll_interval_sec":59}`, false)
	q.request("POST", "sources", `{"peer_key":"channel:1","poll_interval_sec":3601}`, false)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, false)
	q.request("PUT", "sources/1", `{"auto_watch":false}`, true)
	q.request("POST", "sources/1/poll", "", true)
	q.request("PUT", "sources/1", `{"poll_interval_sec":3600}`, true)
	src, _ := q.db.Source(1)
	if src.AutoWatch || !src.WatermarkInitialized || src.LastSeenMsgID != 4 || src.PollIntervalSec != 3600 {
		t.Fatal(src)
	}
	body := `{"source_id":1,"mode":"all"}`
	for _, input := range []string{
		`{"source_id":1,"mode":"recent_n","recent":2}`,
		`{"source_id":1,"mode":"msg_id_range","from_id":2,"to_id":3}`,
		`{"source_id":1,"mode":"date_range","from_date":1767225602,"to_date":1767225603}`,
	} {
		if v := q.request("POST", "scans/preview", input, true); v["matched"] != float64(2) {
			t.Fatal(v)
		}
	}
	preview := q.request("POST", "scans/preview", body, true)
	if preview["matched"] != float64(3) || preview["scanned"] != float64(4) {
		t.Fatal(preview)
	}
	if q.request("GET", "scans", "", true)["total"] != float64(0) {
		t.Fatal("预览产生扫描记录")
	}
	q.request("POST", "scans", body, true)
	q.request("POST", "scans/1/pause", "", true)
	q.request("POST", "scans/1/resume", "", true)
	if e := q.scanner.Step(context.Background(), 1); e != nil {
		t.Fatal(e)
	}
	job := q.request("GET", "scans", "", true)["items"].([]any)[0].(M)
	if job["progress"] != float64(100) || job["skipped"].(M)["not_video"] != float64(1) {
		t.Fatal(job)
	}
	q.request("DELETE", "sources/1", "", false)
	q.request("POST", "scans", body, true)
	if e := q.scanner.Step(context.Background(), 2); e != nil {
		t.Fatal(e)
	}
	job = q.request("GET", "scans", "", true)["items"].([]any)[0].(M)
	if job["matched_count"] != float64(0) || job["skipped"].(M)["duplicate"] != float64(3) {
		t.Fatal(job)
	}
	q.request("POST", "scans", body, true)
	q.request("POST", "scans/3/cancel", "", true)
	q.request("POST", "tasks/1/priority", "", true)
	list := q.request("GET", "tasks?status=pending&source_id=1&page=1&page_size=2", "", true)
	if list["total"] != float64(3) || len(list["items"].([]any)) != 2 {
		t.Fatal(list)
	}
	if _, exposed := list["items"].([]any)[0].(M)["tdl_msg_json"]; exposed {
		t.Fatal("响应泄漏原始消息")
	}
	q.request("POST", "tasks/1/pause", `{"immediate":true}`, true)
	q.request("POST", "tasks/1/resume", "", true)
	result := q.request("POST", "tasks/batch", `{"ids":[1,2,3],"action":"cancel"}`, true)
	if result["affected"] != float64(3) {
		t.Fatal(result)
	}
	q.request("DELETE", "sources/1", "", true)
	if q.request("GET", "sources", "", true)["total"] != float64(0) {
		t.Fatal("来源未移除")
	}
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	if q.request("GET", "sources", "", true)["total"] != float64(1) {
		t.Fatal("来源未恢复")
	}
	src, err := q.db.Source(1)
	if err != nil || src.Deleted || src.WatermarkInitialized {
		t.Fatal("重新订阅没有复用来源或重置水位", src, err)
	}
}

func TestQueueCleanupKeepsVideoAndIndex(t *testing.T) {
	q := newQueueAPI(t)
	ctx := context.Background()
	q.request("POST", "sources", `{"peer_key":"channel:1","media_mode":"flat"}`, true)
	q.request("POST", "scans", `{"source_id":1,"mode":"msg_id_range","from_id":2,"to_id":2}`, true)
	if e := q.scanner.Step(ctx, 1); e != nil {
		t.Fatal(e)
	}
	q.dl.Reserve = 0
	q.dl.Assets = media.New(q.db, filepath.Join(q.dir, "missing-ffmpeg"))
	if e := q.dl.RunOnce(ctx); e != nil {
		t.Fatal(e)
	}
	task, e := q.db.Task(1)
	if e != nil || task.Status != "completed" {
		t.Fatal(task, e)
	}
	nfo := strings.TrimSuffix(task.FinalPath, filepath.Ext(task.FinalPath)) + ".nfo"
	if e = os.Remove(nfo); e != nil {
		t.Fatal(e)
	}
	roots := q.cfg.AllowedRoots
	q.cfg.AllowedRoots = []string{t.TempDir()}
	q.request("POST", "tasks/1/regenerate-media", "", false)
	if _, e = os.Stat(nfo); !os.IsNotExist(e) {
		t.Fatal("媒体重生成绕过了白名单", e)
	}
	q.cfg.AllowedRoots = roots
	// 故意缺少 ffmpeg 时仍应能独立补回 NFO，并报告封面失败。
	q.request("POST", "tasks/1/regenerate-media", "", false)
	if _, e = os.Stat(nfo); e != nil {
		t.Fatal(e)
	}
	if got := q.request("POST", "tasks/batch", `{"action":"clear_completed","ids":[1]}`, true); got["affected"] != float64(1) {
		t.Fatal(got)
	}
	if _, e = os.Stat(task.FinalPath); e != nil {
		t.Fatal("清理误删视频", e)
	}
	if got := q.request("GET", "index", "", true); got["total"] != float64(1) {
		t.Fatal("清理误删索引", got)
	}
	q.request("DELETE", "sources/1", "", true)
	q.request("POST", "index/1/redownload", "", false)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	q.request("POST", "index/1/redownload", "", true)
	q.request("POST", "index/1/redownload", "", false)
}

func TestQueueIndexAndRedownload(t *testing.T) {
	q := newQueueAPI(t)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	d := store.Downloaded{AccountID: 42, PeerKey: "channel:1", MsgID: 2, FileSize: 6 << 20, FinalPath: filepath.Join(q.dir, "missing.mp4")}
	if e := q.db.Write(context.Background(), func(tx *store.Tx) error { return tx.SaveDownloaded(&d) }); e != nil {
		t.Fatal(e)
	}
	if q.request("GET", "index?q=missing", "", true)["total"] != float64(1) {
		t.Fatal("索引检索失败")
	}
	if q.request("POST", "index/check-missing", "", true)["total"] != float64(1) {
		t.Fatal("缺失检查失败")
	}
	q.request("POST", "index/1/redownload", "", true)
	q.request("POST", "index/1/redownload", "", false)
	if n, e := q.db.PendingCount(); n != 1 || e != nil {
		t.Fatal(n, e)
	}
}

func TestQueueBrowseProbeAndPoster(t *testing.T) {
	q := newQueueAPI(t)
	q.request("POST", "sources", `{"peer_key":"channel:1"}`, true)
	outside := t.TempDir()
	q.request("GET", "fs/browse?path="+url.QueryEscape(outside), "", false)
	data, _ := json.Marshal(M{"path": outside})
	q.request("POST", "fs/probe", string(data), false)
	data, _ = json.Marshal(M{"path": q.dir})
	q.request("POST", "fs/probe", string(data), true)
	if q.request("GET", "fs/browse", "", true)["total"] != float64(1) {
		t.Fatal("根目录数量异常")
	}
	upload := func(data []byte, ok bool) {
		t.Helper()
		var b bytes.Buffer
		writer := multipart.NewWriter(&b)
		f, e := writer.CreateFormFile("file", "../../x.png")
		if e != nil {
			t.Fatal(e)
		}
		f.Write(data)
		writer.Close()
		r := httptest.NewRequest("POST", "/api/sources/1/poster", &b)
		r.Header.Set("Content-Type", writer.FormDataContentType())
		w := httptest.NewRecorder()
		q.ServeMux.ServeHTTP(w, r)
		if (w.Code/100 == 2) != ok {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	upload([]byte("假图片"), false)
	var buf bytes.Buffer
	if e := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); e != nil {
		t.Fatal(e)
	}
	upload(append(bytes.Clone(buf.Bytes()), make([]byte, 5<<20)...), false)
	upload(buf.Bytes(), true)
	poster := filepath.Join(q.dir, "演示频道", "poster.jpg")
	f, e := os.Open(poster)
	if e != nil {
		t.Fatal(e)
	}
	_, e = jpeg.Decode(f)
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(outside, filepath.Join(q.dir, "链接")); e == nil {
		q.request("PUT", "sources/1", `{"title":"链接"}`, true)
		upload(buf.Bytes(), false)
		if _, e = os.Stat(filepath.Join(outside, "poster.jpg")); !os.IsNotExist(e) {
			t.Fatal("海报越界写入", e)
		}
	}
}

func TestQueueGlobalPauseAndRedownloadAPI(t *testing.T) {
	q := newQueueAPI(t)
	ctx := context.Background()
	q.request("POST", "sources", `{"peer_key":"channel:1","media_mode":"flat"}`, true)
	q.request("POST", "scans", `{"source_id":1,"mode":"all"}`, true)
	if e := q.scanner.Step(ctx, 1); e != nil {
		t.Fatal(e)
	}
	// 全局暂停 / 恢复
	if got := q.request("POST", "downloader/pause", `{}`, true); got["paused"] != true {
		t.Fatal(got)
	}
	if !q.paused.Load() || !q.dl.Paused() {
		t.Fatal("全局暂停状态未生效")
	}
	row, e := q.db.Setting("download_paused")
	if e != nil || row.Value != "true" {
		t.Fatal("全局暂停未持久化", row, e)
	}
	q.dl.Reserve = 0
	q.dl.Assets = media.New(q.db, filepath.Join(q.dir, "missing-ffmpeg"))
	if e := q.dl.RunOnce(ctx); e != nil {
		t.Fatal(e)
	}
	if a, _ := q.db.Task(1); a.Status != "pending" {
		t.Fatalf("全局暂停期间不应下载任务: %+v", a)
	}
	if got := q.request("POST", "downloader/resume", `{}`, true); got["paused"] != false {
		t.Fatal(got)
	}
	if q.paused.Load() || q.dl.Paused() {
		t.Fatal("全局恢复状态未生效")
	}

	// 将任务 1、2 设为失败，任务 3 设为取消
	if e := q.db.Write(ctx, func(tx *store.Tx) error {
		b := store.Batch{Status: "running"}
		if e := tx.SaveBatch(&b); e != nil {
			return e
		}
		for _, id := range []int64{1, 2} {
			f, e := tx.StartTask(id, b.ID)
			if e != nil {
				return e
			}
			if e := tx.Fail(f, "download", "context deadline exceeded"); e != nil {
				return e
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	q.request("POST", "tasks/3/cancel", ``, true)

	// 单条重新下载已取消任务
	q.request("POST", "tasks/3/redownload", ``, true)
	if a, _ := q.db.Task(3); a.Status != "pending" {
		t.Fatalf("已取消任务重下失败: %+v", a)
	}

	// 一键重下全部失败任务（不传 ids）
	got := q.request("POST", "tasks/batch", `{"action":"redownload_failed"}`, true)
	if got["affected"] != float64(2) {
		t.Fatalf("一键重下全部失败异常: %v", got)
	}
	for _, id := range []int64{1, 2} {
		if a, _ := q.db.Task(id); a.Status != "pending" || a.RetryCount != 0 {
			t.Fatalf("失败任务 %d 未重置: %+v", id, a)
		}
	}

	// 下载完成后，通过任务接口重新下载已完成任务
	if e := q.dl.RunOnce(ctx); e != nil {
		t.Fatal(e)
	}
	if a, _ := q.db.Task(1); a.Status != "completed" {
		t.Fatalf("任务 1 未完成: %+v", a)
	}
	q.request("POST", "tasks/1/redownload", ``, true)
	q.request("POST", "tasks/1/redownload", ``, false)
	if n, e := q.db.PendingCount(); e != nil || n != 1 {
		t.Fatalf("已完成任务重下后待下载数量异常: n=%d err=%v", n, e)
	}
}
