package media

import (
	"context"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestNFOAndFallback(t *testing.T) {
	for _, mode := range []string{"flat", "tvshow", "movie"} {
		dir := filepath.Join(t.TempDir(), "频道", "Season 2026")
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
		a := store.Task{FinalPath: filepath.Join(dir, "v.mp4"), Caption: "a & b\n#甲 #乙", MsgDate: 1767225600, SeasonYear: 2026, EpisodeNum: 5, PeerKey: "channel:1", MsgID: 2, PartIndex: 1, PartTotal: 3}
		if e := os.WriteFile(a.FinalPath, []byte("无效视频"), 0600); e != nil {
			t.Fatal(e)
		}
		g := New(nil, filepath.Join(dir, "不存在"))
		v := g.GenerateAssets(context.Background(), a, store.Source{MediaMode: mode, Title: "频道"})
		b, e := os.ReadFile(filepath.Join(dir, "v.nfo"))
		if e != nil || !v.NFO || v.Poster || v.Warning == nil {
			t.Fatal(v, e)
		}
		tags := []string{"<title>[甲] a &amp; b (P01/03)</title>", "<tag>甲</tag>", "<tag>乙</tag>", "<uniqueid type=\"telegram\" default=\"true\">channel:1:2"}
		if mode == "tvshow" {
			tags = append(tags, "<season>2026</season>", "<episode>5</episode>", "<aired>2026-01-01")
			if _, e = os.Stat(filepath.Join(dir, "..", "tvshow.nfo")); e != nil {
				t.Fatal(e)
			}
		}
		for _, s := range tags {
			if !strings.Contains(string(b), s) {
				t.Fatal(string(b))
			}
		}
	}
}

func TestCopyPosterExclusive(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "thumb.jpg"), filepath.Join(dir, "poster.jpg")
	for _, content := range []string{"首张", "第二张"} {
		if err := os.WriteFile(src, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := copyPosterExclusive(src, dst); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(dst); err != nil || string(b) != "首张" {
			t.Fatal("图片丢失或被覆盖", err)
		}
	}
}

func TestRealFFmpeg(t *testing.T) {
	ff, e := config.DiscoverFFmpeg("")
	if e != nil || exec.Command(ff, "-version").Run() != nil {
		t.Log("未找到能正常启动的可信 ffmpeg，已单独测试降级")
		return
	}
	t.Log("实际截帧程序", ff)
	dir := t.TempDir()
	path := filepath.Join(dir, "test.mp4")
	cmd := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=10", "-t", "2", "-c:v", "mpeg4", path)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%s %v", b, e)
	}
	v := New(nil, ff).GenerateAssets(context.Background(), store.Task{FinalPath: path, DurationSec: 2}, store.Source{MediaMode: "movie"})
	if !v.Poster || v.Warning != nil {
		t.Fatal(v.Warning)
	}
	for _, n := range []string{"poster.jpg", "fanart.jpg"} {
		f, e := os.Open(filepath.Join(dir, n))
		if e != nil {
			t.Fatal(e)
		}
		im, e := jpeg.Decode(f)
		f.Close()
		if e != nil || im.Bounds().Dx() != 320 {
			t.Fatal(n, e)
		}
	}
}
