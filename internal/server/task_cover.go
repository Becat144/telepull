package server

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// maxTaskCoverBytes 限制单个本地封面文件的最大读取体积，避免异常大文件占用内存或带宽。
const maxTaskCoverBytes = 10 << 20

// 优先使用本地封面和视频截帧，无法读取时使用消息内嵌预览。
func (s *Server) taskCover(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	a, err := s.db.Task(id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, http.StatusNotFound, errors.New("任务不存在"))
			return
		}
		fail(w, http.StatusInternalServerError, err)
		return
	}
	if a.Status != "completed" || strings.TrimSpace(a.FinalPath) == "" || drive.IsRemote(a.FinalPath) {
		serveMessageThumbnail(w, a.TDLMsgJSON)
		return
	}
	src, err := s.db.Source(a.SourceID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		src = store.Source{}
	}

	f, info, contentType, found := openTaskCoverFile(a, src, s.cfg.AllowedRoots)
	if !found {
		f, info, contentType, found = s.extractAndCacheTaskCover(r, a)
	}
	if !found {
		serveMessageThumbnail(w, a.TDLMsgJSON)
		return
	}
	defer f.Close()

	// 覆盖全局 no-store 响应头，允许浏览器短期私有缓存缩略图，减少轮询列表时的重复请求。
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeContent(w, r, filepath.Base(info.Name()), info.ModTime(), f)
}

// taskCoverCandidates 按任务的媒体布局模式生成本地封面候选路径列表（按优先级从高到低排列）。
func taskCoverCandidates(finalPath, mediaMode string) []string {
	clean := filepath.Clean(finalPath)
	stem := strings.TrimSuffix(clean, filepath.Ext(clean))
	dir := filepath.Dir(clean)

	var raw []string
	switch mediaMode {
	case "tvshow":
		raw = []string{
			stem + "-thumb.jpg",
			stem + "-poster.jpg",
			filepath.Join(dir, "poster.jpg"),
			filepath.Join(filepath.Dir(dir), "poster.jpg"),
		}
	case "movie":
		raw = []string{
			filepath.Join(dir, "poster.jpg"),
			stem + "-poster.jpg",
			stem + "-thumb.jpg",
			filepath.Join(dir, "fanart.jpg"),
		}
	default:
		// flat 及其他模式优先读取同名前缀海报与缩略图，再回退目录海报。
		raw = []string{
			stem + "-poster.jpg",
			stem + "-thumb.jpg",
			filepath.Join(dir, "poster.jpg"),
		}
	}

	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// openTaskCoverFile 逐个校验候选封面路径的根目录白名单、符号链接、常规文件属性及图片魔数，防止越权读取与 TOCTOU 竞争。
func openTaskCoverFile(a store.Task, src store.Source, allowedRoots []string) (*os.File, os.FileInfo, string, bool) {
	if len(allowedRoots) == 0 || !filepath.IsAbs(a.FinalPath) {
		return nil, nil, "", false
	}
	mode := a.EffectiveMediaMode(src)
	for _, candidate := range taskCoverCandidates(a.FinalPath, mode) {
		cleanCandidate := filepath.Clean(candidate)
		realPath, err := config.ValidateAllowedPath(cleanCandidate, allowedRoots)
		if err != nil || realPath != cleanCandidate {
			continue
		}
		info, err := os.Lstat(realPath)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxTaskCoverBytes {
			continue
		}
		f, err := os.Open(realPath)
		if err != nil {
			continue
		}
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) {
			_ = f.Close()
			continue
		}
		var header [512]byte
		n, err := f.Read(header[:])
		if err != nil && !errors.Is(err, io.EOF) || n == 0 {
			_ = f.Close()
			continue
		}
		ct := http.DetectContentType(header[:n])
		if ct != "image/jpeg" && ct != "image/png" && ct != "image/webp" {
			_ = f.Close()
			continue
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			_ = f.Close()
			continue
		}
		return f, info, ct, true
	}
	return nil, nil, "", false
}

// extractAndCacheTaskCover 当任务视频未附带旁路海报图片时，按需从本地视频截帧缓存真实封面。
func (s *Server) extractAndCacheTaskCover(r *http.Request, a store.Task) (*os.File, os.FileInfo, string, bool) {
	if s.cfg.PkgVar == "" || len(s.cfg.AllowedRoots) == 0 || !filepath.IsAbs(a.FinalPath) {
		return nil, nil, "", false
	}
	cleanVideo := filepath.Clean(a.FinalPath)
	realVideo, err := config.ValidateAllowedPath(cleanVideo, s.cfg.AllowedRoots)
	if err != nil || realVideo != cleanVideo {
		return nil, nil, "", false
	}
	vInfo, err := os.Lstat(realVideo)
	if err != nil || !vInfo.Mode().IsRegular() || vInfo.Size() <= 0 {
		return nil, nil, "", false
	}
	cache := filepath.Join(s.cfg.PkgVar, "cache", "covers", fmt.Sprintf("task_%d_%d.jpg", a.ID, vInfo.ModTime().Unix()))
	if cInfo, err := os.Lstat(cache); err != nil || !cInfo.Mode().IsRegular() || cInfo.Size() <= 0 {
		if err := config.EnsurePrivateDir(filepath.Dir(cache)); err != nil {
			return nil, nil, "", false
		}
		at := 0.0
		if a.DurationSec > 0 {
			at = a.DurationSec * 0.1
		}
		if err := s.w2cGenerator().Cover(r.Context(), realVideo, cache, at, 320); err != nil {
			return nil, nil, "", false
		}
	}
	f, err := os.Open(cache)
	if err != nil {
		return nil, nil, "", false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxTaskCoverBytes {
		_ = f.Close()
		return nil, nil, "", false
	}
	return f, info, "image/jpeg", true
}
