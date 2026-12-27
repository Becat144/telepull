// Package media 为已经发布的视频生成可独立重试的影视元数据。
package media

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type Generator struct {
	db        *store.Store
	ffmpeg    string
	discovery error
}

func New(db *store.Store, custom string) *Generator {
	path, e := config.DiscoverFFmpeg(custom)
	return &Generator{db, path, e}
}

type Result struct {
	NFO, Poster bool
	Warning     error
}

type uniqueID struct {
	Type    string `xml:"type,attr"`
	Default bool   `xml:"default,attr"`
	Value   string `xml:",chardata"`
}

type nfo struct {
	XMLName   xml.Name
	Title     string   `xml:"title"`
	Plot      string   `xml:"plot"`
	Outline   string   `xml:"outline"`
	Year      int      `xml:"year"`
	Premiered string   `xml:"premiered,omitempty"`
	Aired     string   `xml:"aired,omitempty"`
	Studio    string   `xml:"studio"`
	Runtime   int      `xml:"runtime"`
	Genres    []string `xml:"genre,omitempty"`
	Tags      []string `xml:"tag"`
	ID        uniqueID `xml:"uniqueid"`
	Season    int64    `xml:"season,omitempty"`
	Episode   int64    `xml:"episode,omitempty"`
}

func isSyncUnsupported(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EBADF)
}

func atomic(path string, write func(*os.File) error) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".tg-asset-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if e = write(f); e == nil {
		if syncErr := f.Sync(); !isSyncUnsupported(syncErr) {
			e = syncErr
		}
	}
	if e = errors.Join(e, f.Close()); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	_ = config.EnsureSharedFile(path)
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	syncErr := dir.Sync()
	if isSyncUnsupported(syncErr) {
		syncErr = nil
	}
	return errors.Join(syncErr, dir.Close())
}

func writeXML(path string, v nfo) error {
	return atomic(path, func(f *os.File) error {
		if _, e := f.WriteString(xml.Header); e != nil {
			return e
		}
		enc := xml.NewEncoder(f)
		enc.Indent("", "  ")
		return enc.Encode(v)
	})
}

// SaveChannelPoster 将已解码的图片统一转为 JPEG，沿用媒体文件的原子替换流程。
func SaveChannelPoster(dir string, img image.Image) error {
	return atomic(filepath.Join(dir, "poster.jpg"), func(f *os.File) error {
		return jpeg.Encode(f, img, &jpeg.Options{Quality: 90})
	})
}

func (g *Generator) frame(ctx context.Context, video, out string, at float64) error {
	if g.discovery != nil {
		return g.discovery
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return atomic(out, func(f *os.File) error {
		cmd := exec.CommandContext(ctx, g.ffmpeg, "-nostdin", "-v", "error", "-ss", fmt.Sprintf("%.3f", at), "-i", video, "-frames:v", "1", "-q:v", "2", "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")
		childproc.Configure(cmd)
		cmd.Stdout = f
		if e := childproc.Run(cmd); e != nil {
			return fmt.Errorf("截帧失败 %w", e)
		}
		if _, e := f.Seek(0, 0); e != nil {
			return e
		}
		_, e := jpeg.DecodeConfig(f)
		return e
	})
}

// 不支持硬链接的共享目录使用排他创建，已有总海报始终保留。
func copyPosterExclusive(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		if syncErr := out.Sync(); !isSyncUnsupported(syncErr) {
			err = syncErr
		}
	}
	if err = errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(dst)
		return err
	}
	_ = config.EnsureSharedFile(dst)
	return nil
}

func taskGenresAndTags(a store.Task, raw ruleengine.RawMessage) (genres, tags []string) {
	if a.NFOGenresJSON != "" {
		_ = json.Unmarshal([]byte(a.NFOGenresJSON), &genres)
	}
	if len(genres) == 0 && a.ResolvedCategory != "" {
		genres = []string{a.ResolvedCategory}
	}
	seen := make(map[string]bool)
	addTag := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		k := strings.ToLower(t)
		if !seen[k] {
			seen[k] = true
			tags = append(tags, t)
		}
	}
	for _, t := range raw.Hashtags() {
		addTag(t)
	}
	for _, blob := range []string{a.MatchedTagsJSON, a.ExtraTagsJSON} {
		if blob == "" {
			continue
		}
		var list []string
		if json.Unmarshal([]byte(blob), &list) == nil {
			for _, t := range list {
				addTag(t)
			}
		}
	}
	return genres, tags
}

// WriteNFO 仅原子写入或刷新视频及剧集根目录的 NFO 元数据，保留已有封面图片。
func WriteNFO(a store.Task, s store.Source) error {
	path := a.FinalPath
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	dir := filepath.Dir(path)
	mode := a.EffectiveMediaMode(s)
	raw := ruleengine.RawMessage{MsgID: a.MsgID, Caption: a.Caption, FileName: a.FileName}
	date := time.Unix(a.MsgDate, 0).UTC()
	genres, tags := taskGenresAndTags(a, raw)
	v := nfo{XMLName: xml.Name{Local: "movie"}, Title: raw.DisplayTitle(), Plot: a.Caption, Outline: raw.Title(), Year: date.Year(), Premiered: date.Format(time.DateOnly), Studio: s.Title, Runtime: int(math.Ceil(a.DurationSec / 60)), Genres: genres, Tags: tags, ID: uniqueID{"telegram", true, fmt.Sprintf("%s:%d", a.PeerKey, a.MsgID)}}
	if a.PartTotal > 1 {
		v.Title += fmt.Sprintf(" (P%02d/%02d)", a.PartIndex, a.PartTotal)
	}
	var meta error
	switch mode {
	case "tvshow":
		if a.SeasonYear <= 0 || a.EpisodeNum <= 0 {
			return errors.New("剧集缺少分集号")
		}
		root := filepath.Dir(dir)
		show := nfo{XMLName: xml.Name{Local: "tvshow"}, Title: s.Title, Studio: s.Title, Genres: genres, ID: uniqueID{"telegram", true, a.PeerKey}}
		meta = writeXML(filepath.Join(root, "tvshow.nfo"), show)
		v.XMLName.Local = "episodedetails"
		v.Season = a.SeasonYear
		v.Episode = a.EpisodeNum
		v.Aired = v.Premiered
		v.Premiered = ""
	case "movie", "flat":
	default:
		return errors.New("未知媒体布局")
	}
	return errors.Join(meta, writeXML(stem+".nfo", v))
}

func (g *Generator) GenerateAssets(ctx context.Context, a store.Task, s store.Source) Result {
	path := a.FinalPath
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	dir := filepath.Dir(path)
	mode := a.EffectiveMediaMode(s)
	meta := WriteNFO(a, s)
	var cover error
	poster := stem + "-poster.jpg"
	switch mode {
	case "tvshow":
		if a.SeasonYear <= 0 || a.EpisodeNum <= 0 {
			return Result{Warning: errors.New("剧集缺少分集号")}
		}
		poster = stem + "-thumb.jpg"
	case "movie":
		poster = filepath.Join(dir, "poster.jpg")
	case "flat":
	default:
		return Result{Warning: errors.New("未知媒体布局")}
	}
	cover = g.frame(ctx, path, poster, a.DurationSec*.1)
	if mode == "movie" {
		cover = errors.Join(cover, g.frame(ctx, path, filepath.Join(dir, "fanart.jpg"), a.DurationSec*.35))
	}
	if mode == "tvshow" && cover == nil {
		// 频道封面只创建一次，保留管理员后来更换的图片。
		rootPoster := filepath.Join(filepath.Dir(dir), "poster.jpg")
		if e := os.Link(poster, rootPoster); e != nil && !errors.Is(e, os.ErrExist) {
			cover = copyPosterExclusive(poster, rootPoster)
		}
	}
	return Result{meta == nil, cover == nil, errors.Join(meta, cover)}
}

func (g *Generator) RegenerateAssets(ctx context.Context, taskID int64) error {
	a, e := g.db.Task(taskID)
	if e != nil {
		return e
	}
	if a.Status != "completed" {
		return store.ErrStale
	}
	s, e := g.db.Source(a.SourceID)
	if e != nil {
		return e
	}
	roots := []string{s.TargetDir}
	if a.ResolvedTargetDir != "" && !slices.Contains(roots, a.ResolvedTargetDir) {
		roots = append(roots, a.ResolvedTargetDir)
	}
	path, e := config.ValidateAllowedPath(a.FinalPath, roots)
	if e != nil {
		return e
	}
	if path != filepath.Clean(a.FinalPath) {
		return errors.New("归档视频路径不能包含符号链接")
	}
	info, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() || info.Size() != a.VerifiedSize {
		return errors.New("归档视频校验失败")
	}
	v := g.GenerateAssets(ctx, a, s)
	warnStr := ""
	if v.Warning != nil {
		warnStr = v.Warning.Error()
	}
	return errors.Join(v.Warning, g.db.Write(ctx, func(tx *store.Tx) error { return tx.SetAssetsWithWarning(a.Fence(), v.NFO, v.Poster, warnStr) }))
}

// RemoveResult 记录单条任务物理文件清理的逐项结果与非致命警告。
type RemoveResult struct {
	VideoRemoved bool     `json:"video_removed"`
	Removed      []string `json:"removed,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// RemoveTaskFiles 在白名单与大小校验通过后安全移除单条任务对应的视频及同名伴生元数据，绝不递归删除目录。
func RemoveTaskFiles(a store.Task, s store.Source, allowedRoots []string) (RemoveResult, error) {
	var res RemoveResult
	if strings.TrimSpace(a.FinalPath) == "" {
		return res, nil
	}
	real, err := config.ValidateAllowedPath(a.FinalPath, allowedRoots)
	if err != nil {
		return res, err
	}
	if real != filepath.Clean(a.FinalPath) {
		return res, errors.New("拒绝删除包含符号链接的归档路径")
	}
	info, statErr := os.Lstat(real)
	if statErr == nil {
		if !info.Mode().IsRegular() {
			return res, errors.New("归档目标不是常规文件，已中止删除")
		}
		if a.VerifiedSize > 0 && info.Size() != a.VerifiedSize {
			return res, errors.New("归档文件大小与记录不符，可能已被新文件替换，已中止删除本地文件")
		}
		if err := os.Remove(real); err != nil && !errors.Is(err, os.ErrNotExist) {
			return res, err
		} else if err == nil {
			res.VideoRemoved = true
			res.Removed = append(res.Removed, real)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return res, statErr
	}
	stem := strings.TrimSuffix(real, filepath.Ext(real))
	for _, asset := range []string{stem + ".nfo", stem + "-poster.jpg", stem + "-thumb.jpg"} {
		if err := os.Remove(asset); err == nil {
			res.Removed = append(res.Removed, asset)
		} else if !errors.Is(err, os.ErrNotExist) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("伴生文件清理失败(%s): %v", filepath.Base(asset), err))
		}
	}
	if a.EffectiveMediaMode(s) == "movie" {
		dir := filepath.Dir(real)
		for _, name := range []string{"poster.jpg", "fanart.jpg"} {
			target := filepath.Join(dir, name)
			if err := os.Remove(target); err == nil {
				res.Removed = append(res.Removed, target)
			} else if !errors.Is(err, os.ErrNotExist) {
				res.Warnings = append(res.Warnings, fmt.Sprintf("伴生文件清理失败(%s): %v", name, err))
			}
		}
		_ = os.Remove(dir)
	}
	return res, nil
}
