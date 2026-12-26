package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestMessageThumbnail(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 32, 18))
	for y := 0; y < 18; y++ {
		for x := 0; x < 32; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 7), uint8(y * 11), 60, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 20}); err != nil {
		t.Fatal(err)
	}
	full := buf.Bytes()
	start := bytes.Index(full, []byte{0xff, 0xda}) + 14
	stripped := append([]byte{1, 18, 32}, full[start:len(full)-2]...)
	preview := fmt.Sprintf(`{"Type":"i","Bytes":"%s"}`, base64.StdEncoding.EncodeToString(stripped))
	raw := func(thumbs string) string {
		return fmt.Sprintf(`{"raw":{"Media":{"Document":{"Thumbs":[%s]}}}}`, thumbs)
	}
	if got := messageThumbnail(raw(preview)); !bytes.Equal(got, full) {
		t.Fatal("未能还原精简预览")
	}
	cached := fmt.Sprintf(`{"Type":"m","Bytes":"%s"}`, base64.StdEncoding.EncodeToString(full))
	rec := httptest.NewRecorder()
	serveMessageThumbnail(rec, raw(cached))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(rec.Body.Bytes(), full) {
		t.Fatal("未能返回消息内嵌图片")
	}
	for _, bad := range []string{"", "{}", raw(`{"Type":"i","Bytes":"AQAA"}`), raw(`{"Bytes":"YWFh"}`)} {
		if messageThumbnail(bad) != nil {
			t.Fatal("损坏预览应被跳过")
		}
	}
}

func TestVideoThumbnailCache(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("未安装 FFmpeg")
	}
	root := t.TempDir()
	video := filepath.Join(root, "sample.mp4")
	cmd := exec.Command(ff, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=640x360:d=1", "-c:v", "mpeg4", video)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("FFmpeg 不支持测试片源 %v %s", err, out)
	}
	s := &Server{}
	s.cfg.PkgVar = t.TempDir()
	s.cfg.AllowedRoots = []string{root}
	s.settings.FFmpegPath = ff
	task := store.Task{ID: 17, FinalPath: video, DurationSec: 1}
	for i := 0; i < 2; i++ {
		f, _, mime, ok := s.extractAndCacheTaskCover(httptest.NewRequest("GET", "/", nil), task)
		if !ok || mime != "image/jpeg" {
			t.Fatal("截帧或缓存读取失败")
		}
		cfg, err := jpeg.DecodeConfig(f)
		f.Close()
		if err != nil || cfg.Width != 320 || cfg.Height != 180 {
			t.Fatalf("截帧尺寸异常 %v %v", cfg, err)
		}
		s.settings.FFmpegPath = filepath.Join(root, "unavailable")
	}
}
