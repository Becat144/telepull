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

func TestRemoveTaskFilesStructuredAndSizeGuard(t *testing.T) {
	root := t.TempDir()
	src := store.Source{MediaMode: "flat", TargetDir: root}

	// 1. 正常删除视频及伴生文件
	video := filepath.Join(root, "ok.mp4")
	nfo := filepath.Join(root, "ok.nfo")
	poster := filepath.Join(root, "ok-poster.jpg")
	if err := os.WriteFile(video, []byte("123456"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nfo, []byte("<movie/>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(poster, []byte("img"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := RemoveTaskFiles(store.Task{FinalPath: video, VerifiedSize: 6}, src, []string{root})
	if err != nil || !res.VideoRemoved || len(res.Removed) != 3 || len(res.Warnings) != 0 {
		t.Fatalf("正常删除结果异常: res=%+v err=%v", res, err)
	}

	// 2. 文件大小不匹配时应中止删除，保留磁盘文件
	mismatch := filepath.Join(root, "replaced.mp4")
	if err := os.WriteFile(mismatch, []byte("new-larger-content"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err = RemoveTaskFiles(store.Task{FinalPath: mismatch, VerifiedSize: 4}, src, []string{root})
	if err == nil || res.VideoRemoved {
		t.Fatalf("大小不符时应拒绝删除: res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(mismatch); statErr != nil {
		t.Fatalf("拒绝删除后文件仍应存在: %v", statErr)
	}

	// 3. 视频已缺失时仍应清理伴生文件
	missing := filepath.Join(root, "gone.mp4")
	missingNFO := filepath.Join(root, "gone.nfo")
	if err := os.WriteFile(missingNFO, []byte("<movie/>"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err = RemoveTaskFiles(store.Task{FinalPath: missing, VerifiedSize: 10}, src, []string{root})
	if err != nil || res.VideoRemoved || len(res.Removed) != 1 {
		t.Fatalf("视频缺失时伴生清理异常: res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(missingNFO); !os.IsNotExist(statErr) {
		t.Fatalf("伴生 NFO 应已被清理: %v", statErr)
	}
}
