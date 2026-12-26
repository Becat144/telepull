package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tgerr"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestCatalogStreamRanges(t *testing.T) {
	data := append(bytes.Repeat([]byte{'a'}, tgStreamChunk), []byte("xyz")...)
	for _, tc := range []struct {
		method, span  string
		status, calls int
		body          string
	}{
		{"GET", "bytes=524286-524289", 206, 2, "aaxy"},
		{"GET", "bytes=-2", 206, 1, "yz"},
		{"GET", "bytes=0-0", 206, 1, "a"},
		{"HEAD", "", 200, 0, ""},
		{"GET", "bytes=999999-", 416, 0, ""},
	} {
		t.Run(tc.method+tc.span, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/", nil)
			req.Header.Set("Range", tc.span)
			rec := httptest.NewRecorder()
			calls := 0
			reader := &tgDocReadSeeker{ctx: req.Context(), doc: tgCatalogDoc{Size: int64(len(data))}, fetch: func(_ context.Context, off int64) ([]byte, error) {
				calls++
				return data[off:min(off+tgStreamChunk, int64(len(data)))], nil
			}}
			serveCatalogStream(rec, req, "a.mp4", time.Time{}, reader)
			if rec.Code != tc.status || calls != tc.calls || (tc.status != 416 && rec.Body.String() != tc.body) {
				t.Fatalf("状态=%d 请求次数=%d 返回长度=%d", rec.Code, calls, rec.Body.Len())
			}
		})
	}
}

func TestCatalogStreamFirstReadError(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Range", "bytes=0-")
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "video/mp4")
	reader := &tgDocReadSeeker{ctx: req.Context(), doc: tgCatalogDoc{Size: 42}, fetch: func(context.Context, int64) ([]byte, error) { return nil, context.DeadlineExceeded }}
	serveCatalogStream(rec, req, "a.mp4", time.Now(), reader)
	if rec.Code != 502 || rec.Header().Get("Content-Length") != "" || rec.Header().Get("Content-Range") != "" || !bytes.Contains(rec.Body.Bytes(), []byte("超时")) {
		t.Fatalf("响应错误 %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}

func TestParseCatalogDocAndThumbTier(t *testing.T) {
	raw := `{"raw":{"Media":{"Document":{"ID":123456,"AccessHash":789,"FileReference":"AQID","DCID":4,"Size":35000000,"MimeType":"video/mp4","Thumbs":[{"Type":"i","Bytes":"AQID"},{"Type":"m","W":320,"H":180,"Size":21000}],"Attributes":[{"FileName":"demo.mp4"}]}}}}`
	doc, ok := parseCatalogDoc(raw)
	if !ok {
		t.Fatal("expected parseCatalogDoc to succeed")
	}
	if doc.ID != 123456 || doc.DCID != 4 || doc.BestThumbType != "m" || doc.FileName != "demo.mp4" {
		t.Fatalf("unexpected doc parsed: %+v", doc)
	}
}

func TestCatalogThumbDiskCacheHeader(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()

	var buf bytes.Buffer
	img := image.NewYCbCr(image.Rect(0, 0, 16, 16), image.YCbCrSubsampleRatio420)
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	hdBytes := buf.Bytes()

	acctID := f.wave2bAccountID()
	var item store.CatalogItem
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		src := store.Source{AccountID: acctID, PeerKey: "channel:1001", PeerType: "channel", Title: "Test", Enabled: true}
		if err := tx.SaveSource(&src); err != nil {
			return err
		}
		full := buf.Bytes()
		start := bytes.Index(full, []byte{0xff, 0xda})
		start += 2 + int(full[start+2])*256 + int(full[start+3])
		stripped := append([]byte{1, 16, 16}, full[start:len(full)-2]...)
		raw := fmt.Sprintf(`{"raw":{"Media":{"Document":{"ID":99,"AccessHash":1,"DCID":2,"Thumbs":[{"Type":"i","Bytes":"%s"},{"Type":"m","W":320,"H":180}]}}}}`,
			base64.StdEncoding.EncodeToString(stripped))
		item = store.CatalogItem{
			AccountID: acctID,
			SourceID:  src.ID,
			PeerKey:   "channel:1001",
			MsgID:     42,
			FileName:  "sample.mp4",
			RawJSON:   raw,
		}
		return tx.UpsertCatalogItem(&item)
	}); err != nil {
		t.Fatal(err)
	}
	if item.ID <= 0 {
		t.Fatalf("expected item.ID > 0, got %d", item.ID)
	}

	// 1. 无磁盘缓存时返回 stripped 档位
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/catalog/items/%d/cover", item.ID), nil)
	req.SetPathValue("id", fmt.Sprintf("%d", item.ID))
	f.catalogThumbnail(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Thumb-Tier") != "stripped" {
		t.Fatalf("expected stripped tier 200, got %d tier=%q", rec.Code, rec.Header().Get("X-Thumb-Tier"))
	}

	// 2. 写入磁盘缓存后返回 hd 档位
	cachePath := f.catalogThumbCachePath(item.ID)
	if err := os.MkdirAll(filepath.Dir(cachePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, hdBytes, 0600); err != nil {
		t.Fatal(err)
	}
	rec2 := httptest.NewRecorder()
	f.catalogThumbnail(rec2, req)
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Thumb-Tier") != "hd" || !bytes.Equal(rec2.Body.Bytes(), hdBytes) {
		t.Fatalf("expected hd tier 200, got %d tier=%q len=%d", rec2.Code, rec2.Header().Get("X-Thumb-Tier"), rec2.Body.Len())
	}
}

type testMediaDC struct {
	telegram.CloseInvoker
	closes atomic.Int32
}

func (d *testMediaDC) Close() error { d.closes.Add(1); return nil }

func TestMediaPoolReuse(t *testing.T) {
	pools := newMediaPools()
	dc := &testMediaDC{}
	var opens atomic.Int32
	open := func() (telegram.CloseInvoker, error) { opens.Add(1); return dc, nil }
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := pools.get(context.Background(), 4, open)
			if err != nil || got != dc {
				t.Errorf("复用失败 %v", err)
			}
		}()
	}
	wg.Wait()
	pools.close()
	if _, err := pools.get(context.Background(), 4, open); err == nil {
		t.Fatal("已关闭的客户端仍能取流")
	}
	if opens.Load() != 1 || dc.closes.Load() != 1 {
		t.Fatalf("连接次数 %d，关闭次数 %d", opens.Load(), dc.closes.Load())
	}
}

func TestMediaPoolFloodWait(t *testing.T) {
	pools := newMediaPools()
	defer pools.close()
	count := 0
	open := func() (telegram.CloseInvoker, error) {
		count++
		return nil, fmt.Errorf("授权失败: %w", tgerr.New(420, "FLOOD_PREMIUM_WAIT_180"))
	}
	for i := 0; i < 2; i++ {
		_, err := pools.get(context.Background(), 4, open)
		if parseFloodWait(err) < 179*time.Second || transientMediaError(err) {
			t.Fatalf("限流未生效 %v", err)
		}
	}
	if count != 1 {
		t.Fatal("限流期间重复授权")
	}
	if _, err := pools.get(context.Background(), 2, func() (telegram.CloseInvoker, error) { return &testMediaDC{}, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestMediaFailureIsolation(t *testing.T) {
	rt := &tgMediaRuntime{}
	msg := mediaErrorMessage(fmt.Errorf("敏感字段: %w", tgerr.New(400, "AUTH_BYTES_INVALID")))
	rt.recordFailure(3, "first", msg)
	if msg != "Telegram 读取失败（400 AUTH_BYTES_INVALID）" || rt.failure(3, "first") != msg || rt.failure(3, "second") != "" || rt.failure(4, "first") != "" {
		t.Fatal("播放诊断混淆或暴露了原始错误")
	}
}
