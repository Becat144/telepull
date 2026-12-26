package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// Wave 2C：资产索引、哈希/画面去重、高清推荐、重复管理、在线预览、
// ffprobe 详情、封面墙、九宫格、自动转码与字幕配对。

// ---------- 播放租约与回收站协调（供 Wave 2D 使用） ----------

var w2cStreams = struct {
	mu        sync.Mutex
	leases    map[int64]int
	perServer map[*Server]int
}{leases: map[int64]int{}, perServer: map[*Server]int{}}

// IsAssetStreaming 报告资产是否有活跃播放租约；清理与回收流程必须跳过。
func IsAssetStreaming(assetID int64) bool {
	w2cStreams.mu.Lock()
	defer w2cStreams.mu.Unlock()
	return w2cStreams.leases[assetID] > 0
}

// trashAssetHook 允许 Wave 2D 接管回收实现；为空时使用安全回退。
var trashAssetHook func(ctx context.Context, s *Server, assetID int64, reason string) error

// MoveAssetToTrash 将资产文件移入回收站并登记 trash_entries 与 retention_exclusions。
func MoveAssetToTrash(ctx context.Context, s *Server, assetID int64, reason string) error {
	if trashAssetHook != nil {
		return trashAssetHook(ctx, s, assetID, reason)
	}
	return w2cMoveAssetToTrash(ctx, s, assetID, reason)
}

func w2cMoveAssetToTrash(ctx context.Context, s *Server, assetID int64, reason string) error {
	a, err := s.db.GetAsset(assetID)
	if err != nil {
		return err
	}
	if a.Protected {
		return errors.New("受保护资产不能移入回收站")
	}
	if a.State == "trashed" {
		return nil
	}
	if IsAssetStreaming(assetID) {
		return errors.New("资产正在播放，请稍后再回收")
	}
	if drive.IsRemote(a.FinalPath) {
		return errors.New("云端资产不支持本地回收")
	}
	real, err := config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots)
	if err != nil {
		return err
	}
	if real != filepath.Clean(a.FinalPath) {
		return errors.New("拒绝回收包含符号链接的路径")
	}
	if other, err := s.db.AssetByAnyPath(real); err == nil && other.ID != a.ID {
		return errors.New("同路径存在其他资产引用，拒绝回收")
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	info, err := os.Lstat(real)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("回收目标不是常规文件")
	}
	root := w2cAssetRoot(s, a)
	trashDir, grace := w2cTrashConfig(s, root)
	if err := config.EnsureSharedDir(trashDir, root); err != nil {
		return err
	}
	if err := guardTrashDir(trashDir, root); err != nil {
		return err
	}
	dst := filepath.Join(trashDir, fmt.Sprintf("%d_%s", a.ID, filepath.Base(real)))
	if _, err := os.Lstat(dst); err == nil {
		dst = filepath.Join(trashDir, fmt.Sprintf("%d_%d_%s", a.ID, time.Now().UnixNano(), filepath.Base(real)))
	}
	if err := os.Rename(real, dst); err != nil {
		if !errors.Is(err, syscall.EXDEV) {
			return err
		}
		if err := w2cCopyVerified(real, dst, a.Size); err != nil {
			return err
		}
		if err := os.Remove(real); err != nil {
			_ = os.Remove(dst)
			return err
		}
	}
	entry := store.TrashEntry{
		AccountID: a.AccountID, AssetID: a.ID, PeerKey: a.PeerKey, MsgID: a.MsgID,
		OriginalPath: real, TrashPath: dst, Size: a.Size, Reason: reason,
		PurgeAfter: time.Now().Add(time.Duration(grace) * 24 * time.Hour).Unix(),
		State:      "trashed",
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertTrashEntry(&entry); err != nil {
			return err
		}
		if err := tx.MarkAssetState(a.ID, "trashed", "", 0, 0, 0, 0); err != nil {
			return err
		}
		if a.PeerKey != "" && a.MsgID > 0 {
			return tx.UpsertRetentionExclusion(store.RetentionExclusion{AccountID: a.AccountID, PeerKey: a.PeerKey, MsgID: a.MsgID, Reason: reason})
		}
		return nil
	})
}

func guardTrashDir(dir, root string) error {
	real, err := config.ValidateAllowedPath(dir, []string{root})
	if err != nil {
		return err
	}
	if filepath.Clean(dir) != real {
		return errors.New("回收站目录不能包含符号链接")
	}
	return nil
}

func w2cAssetRoot(s *Server, a store.Asset) string {
	if a.RootID != "" {
		if real, err := config.ValidateAllowedPath(a.RootID, s.cfg.AllowedRoots); err == nil {
			return real
		}
	}
	for _, root := range s.cfg.AllowedRoots {
		if real, err := config.ValidateAllowedPath(a.FinalPath, []string{root}); err == nil {
			_ = real
			return root
		}
	}
	return ""
}

func w2cTrashConfig(s *Server, root string) (string, int) {
	dir, grace := filepath.Join(root, ".tgdl_trash"), 7
	if row, err := s.db.Setting("retention_policy_v1"); err == nil {
		var p struct {
			TrashDir       string `json:"trash_dir"`
			PurgeGraceDays int    `json:"purge_grace_days"`
		}
		if json.Unmarshal([]byte(row.Value), &p) == nil {
			if p.PurgeGraceDays > 0 {
				grace = p.PurgeGraceDays
			}
			if p.TrashDir != "" {
				if real, err := config.ValidateAllowedPath(p.TrashDir, s.cfg.AllowedRoots); err == nil {
					dir = real
				}
			}
		}
	}
	return dir, grace
}

func w2cCopyVerified(src, dst string, size int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, in)
	if err == nil && size > 0 && n != size {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return config.EnsureSharedFile(dst)
}

// ---------- 通用小工具 ----------

func w2cLoadPolicy(s *Server, key string, dst any) {
	if row, err := s.db.Setting(key); err == nil {
		_ = json.Unmarshal([]byte(row.Value), dst)
	}
}

func w2cSavePolicy(ctx context.Context, s *Server, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.SaveSetting(store.Setting{Key: key, Value: string(raw)})
	})
}

func w2cAssetID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		fail(w, 400, errors.New("资产编号无效"))
		return 0, false
	}
	return id, true
}

// w2cOwnedAsset 读取资产并校验账号归属。
func (s *Server) w2cOwnedAsset(w http.ResponseWriter, r *http.Request) (store.Asset, bool) {
	id, ok := w2cAssetID(w, r)
	if !ok {
		return store.Asset{}, false
	}
	a, err := s.db.GetAsset(id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && a.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("资产不存在"))
		return store.Asset{}, false
	}
	if err != nil {
		fail(w, 400, err)
		return store.Asset{}, false
	}
	return a, true
}

// w2cOpenAssetFile 重新校验授权根、符号链接与常规文件后安全打开。
func (s *Server) w2cOpenAssetFile(a store.Asset) (*os.File, os.FileInfo, error) {
	if strings.TrimSpace(a.FinalPath) == "" || drive.IsRemote(a.FinalPath) || !filepath.IsAbs(a.FinalPath) {
		return nil, nil, errors.New("资产没有可读取的本地文件")
	}
	real, err := config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots)
	if err != nil {
		return nil, nil, err
	}
	if real != filepath.Clean(a.FinalPath) {
		return nil, nil, errors.New("拒绝读取包含符号链接的资产路径")
	}
	info, err := os.Lstat(real)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("资产不是常规文件")
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = f.Close()
		return nil, nil, errors.New("资产文件在校验期间发生变化")
	}
	return f, opened, nil
}

func w2cVideoContentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".mov":
		return "video/quicktime"
	case ".ts":
		return "video/mp2t"
	case ".avi":
		return "video/x-msvideo"
	}
	return "application/octet-stream"
}

func w2cHashFile(path string, size int64) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || size > 0 && info.Size() != size {
		return "", errors.New("文件类型或大小与索引不符")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Server) w2cGenerator() *media.Generator {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.dl != nil && s.dl.Assets != nil {
		return s.dl.Assets
	}
	return media.New(s.db, s.settings.FFmpegPath)
}

func (s *Server) w2cProber() *media.Prober {
	s.mu.RLock()
	custom := s.settings.FFmpegPath
	s.mu.RUnlock()
	return media.NewProber(custom)
}

// ---------- #21 去重策略 & #25 编码复核决策 ----------

type w2cDedupPolicy struct {
	Mode                string `json:"mode"`
	CrossAccountSummary bool   `json:"cross_account_summary"`
}

func (s *Server) w2cDedupPolicy(w http.ResponseWriter, r *http.Request) {
	p := w2cDedupPolicy{Mode: "notify_only"}
	if r.Method == http.MethodPut {
		if err := decode(r, &p); err != nil {
			fail(w, 400, err)
			return
		}
		if p.Mode != "notify_only" && p.Mode != "hardlink" {
			fail(w, 400, errors.New("去重策略仅支持 notify_only 或 hardlink"))
			return
		}
		if err := w2cSavePolicy(r.Context(), s, "dedup_policy_v1", p); err != nil {
			fail(w, 400, err)
			return
		}
	} else {
		w2cLoadPolicy(s, "dedup_policy_v1", &p)
		if p.Mode != "hardlink" {
			p.Mode = "notify_only"
		}
	}
	respond(w, p, nil)
}

func (s *Server) w2cCodecDecision(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := decode(r, &body); err != nil {
		fail(w, 400, err)
		return
	}
	if body.Action == "delete" {
		body.Action = "discard"
	}
	if body.Action != "publish" && body.Action != "discard" {
		fail(w, 400, errors.New("复核决策仅支持 publish 或 discard"))
		return
	}
	a, err := s.db.Task(id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && a.AccountID != s.extAccountID() {
		fail(w, 404, errors.New("任务不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	if a.Status != "paused" || a.PauseReason != "codec_review" {
		fail(w, 409, errors.New("任务不在编码复核等待状态"))
		return
	}
	ctx := r.Context()
	if body.Action == "discard" {
		_ = s.dl.ClearCodecDecision(ctx, id)
		if err := s.dl.CancelTask(ctx, id); err != nil {
			fail(w, 400, err)
			return
		}
		if a.StagingPath != "" {
			if real, verr := config.ValidateAllowedPath(a.StagingPath, s.cfg.AllowedRoots); verr == nil && real == filepath.Clean(a.StagingPath) {
				_ = os.Remove(real)
			}
		}
		respond(w, M{"ok": true, "action": "discard"}, nil)
		return
	}
	if err := s.dl.SetCodecDecisionPublish(ctx, id); err != nil {
		fail(w, 400, err)
		return
	}
	err = s.dl.ResumeTask(ctx, id, "codec_review")
	if err != nil || a.DownloadVerifiedAt != nil {
		_ = s.dl.ClearCodecDecision(context.WithoutCancel(ctx), id)
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true, "action": "publish"}, nil)
}

// ---------- #31 在线预览 ----------

const w2cMaxStreamsPerServer = 4

func (s *Server) w2cAssetStream(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	if a.State == "trashed" {
		fail(w, 404, errors.New("资产已回收"))
		return
	}
	w2cStreams.mu.Lock()
	if w2cStreams.perServer[s] >= w2cMaxStreamsPerServer {
		w2cStreams.mu.Unlock()
		fail(w, 429, errors.New("并发播放数已达上限"))
		return
	}
	w2cStreams.perServer[s]++
	w2cStreams.leases[a.ID]++
	w2cStreams.mu.Unlock()
	defer func() {
		w2cStreams.mu.Lock()
		w2cStreams.perServer[s]--
		w2cStreams.leases[a.ID]--
		if w2cStreams.leases[a.ID] <= 0 {
			delete(w2cStreams.leases, a.ID)
		}
		w2cStreams.mu.Unlock()
	}()
	f, info, err := s.w2cOpenAssetFile(a)
	if err != nil {
		fail(w, 404, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", w2cVideoContentType(a.FinalPath))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=0")
	etag := fmt.Sprintf(`"v%d-%s"`, a.FileVersion, a.SHA256)
	if a.SHA256 == "" {
		etag = fmt.Sprintf(`"v%d-%d-%d"`, a.FileVersion, a.Size, a.MtimeNS)
	}
	w.Header().Set("ETag", etag)
	http.ServeContent(w, r, filepath.Base(a.FinalPath), info.ModTime(), f)
}

// ---------- #32/#33 资产列表、详情与探测 ----------

type w2cAssetCard struct {
	ID             int64    `json:"id"`
	AccountID      int64    `json:"account_id"`
	SourceID       int64    `json:"source_id"`
	SourceTitle    string   `json:"source_title"`
	PeerKey        string   `json:"peer_key,omitempty"`
	MsgID          int64    `json:"msg_id,omitempty"`
	Kind           string   `json:"kind"`
	State          string   `json:"state"`
	FileName       string   `json:"file_name"`
	Caption        string   `json:"caption"`
	FinalPath      string   `json:"final_path"`
	Path           string   `json:"path"`
	Size           int64    `json:"size"`
	FileSize       int64    `json:"file_size"`
	SHA256         string   `json:"sha256,omitempty"`
	Device         int64    `json:"device,omitempty"`
	Inode          int64    `json:"inode,omitempty"`
	DurationSec    float64  `json:"duration_sec"`
	Width          int64    `json:"width"`
	Height         int64    `json:"height"`
	Codec          string   `json:"codec,omitempty"`
	BitRate        int64    `json:"bit_rate,omitempty"`
	AudioLanguages []string `json:"audio_languages,omitempty"`
	HasSubtitle    bool     `json:"has_subtitle,omitempty"`
	Protected      bool     `json:"protected"`
	Favorite       bool     `json:"favorite"`
	Tags           []string `json:"tags"`
	Note           string   `json:"note"`
	HasCover       bool     `json:"has_cover"`
	CreatedAt      int64    `json:"created_at"`
}

func (s *Server) w2cAssetCardView(a store.Asset) w2cAssetCard {
	meta := s.db.AssetMeta(a.ID)
	v := w2cAssetCard{
		ID: a.ID, AccountID: a.AccountID, SourceID: a.SourceID, PeerKey: a.PeerKey, MsgID: a.MsgID,
		Kind: a.Kind, State: a.State, FileName: filepath.Base(a.FinalPath), Caption: a.Caption,
		FinalPath: a.FinalPath, Path: a.FinalPath, Size: a.Size, FileSize: a.Size,
		SHA256: a.SHA256, Device: a.Device, Inode: a.Inode,
		Protected: a.Protected, Favorite: a.Favorite, Tags: meta.Tags, Note: meta.Note, CreatedAt: a.CreatedAt,
	}
	if a.SourceID > 0 {
		if src, err := s.db.Source(a.SourceID); err == nil {
			v.SourceTitle = src.Title
		}
	}
	if p, err := s.db.MediaProbeFor(a.ID); err == nil && p.FileVersion == a.FileVersion {
		v.DurationSec = float64(p.DurationMS) / 1000
		v.Width, v.Height = p.Width, p.Height
		v.Codec = p.VideoCodec
		v.BitRate = p.BitRate
		var streams []media.ProbeStream
		if json.Unmarshal([]byte(p.StreamsJSON), &streams) == nil {
			seenLang := map[string]bool{}
			for _, st := range streams {
				if st.CodecType == "audio" && st.Language != "" {
					l := strings.ToLower(st.Language)
					if !seenLang[l] {
						seenLang[l] = true
						v.AudioLanguages = append(v.AudioLanguages, l)
					}
				}
				if st.CodecType == "subtitle" {
					v.HasSubtitle = true
				}
			}
		}
		var subStreams []string
		if !v.HasSubtitle && json.Unmarshal([]byte(p.SubtitleStreamsJSON), &subStreams) == nil && len(subStreams) > 0 {
			v.HasSubtitle = true
		}
	} else if t, err := s.db.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID); err == nil {
		v.DurationSec, v.Width, v.Height = t.DurationSec, t.Width, t.Height
		v.Codec = ruleengine.NormalizeCodec(t.CodecHint)
	}
	v.HasCover = s.w2cCoverFile(a, "") != ""
	return v
}

func w2cParseOptBool(raw string) (*bool, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	switch raw {
	case "":
		return nil, nil
	case "1", "true":
		v := true
		return &v, nil
	case "0", "false":
		v := false
		return &v, nil
	default:
		return nil, errors.New("布尔筛选参数无效")
	}
}

func (s *Server) w2cListAssets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	view := q.Get("view")
	switch view {
	case "", "grid", "list", "compact":
	default:
		fail(w, 400, errors.New("视图仅支持 grid、list 或 compact"))
		return
	}
	kind := q.Get("kind")
	switch kind {
	case "", "all", "telegram", "external", "derivative":
	default:
		fail(w, 400, errors.New("资产类型无效"))
		return
	}
	fav, err := w2cParseOptBool(q.Get("favorite"))
	if err != nil {
		fail(w, 400, err)
		return
	}
	prot, err := w2cParseOptBool(q.Get("protected"))
	if err != nil {
		fail(w, 400, err)
		return
	}
	f := store.AssetPageFilter{
		AccountID: s.extAccountID(), Query: strings.TrimSpace(q.Get("q")),
		Tag: strings.TrimSpace(q.Get("tag")), Favorite: fav, Protected: prot,
		Kind: kind, State: strings.TrimSpace(q.Get("state")),
	}
	if raw := q.Get("source_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 0 {
			fail(w, 400, errors.New("来源编号无效"))
			return
		}
		f.SourceID = id
	}
	for key, dest := range map[string]*int64{"created_from": &f.CreatedFrom, "min_size": &f.MinSize, "max_size": &f.MaxSize} {
		if raw := q.Get(key); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 0 {
				fail(w, 400, errors.New("入库时间或文件大小无效"))
				return
			}
			*dest = value
		}
	}
	if f.MaxSize > 0 && f.MaxSize <= f.MinSize {
		fail(w, 400, errors.New("文件大小范围无效"))
		return
	}
	f.Limit, f.Offset = pagination(r)
	if f.Limit > 120 {
		f.Limit = 120
	}
	if raw := q.Get("cursor"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			fail(w, 400, errors.New("游标无效"))
			return
		}
		f.CursorID, f.Offset = id, 0
	}
	items, total, err := s.db.AssetPage(f)
	if err != nil {
		fail(w, 400, err)
		return
	}
	cards := make([]w2cAssetCard, 0, len(items))
	next := ""
	for _, a := range items {
		cards = append(cards, s.w2cAssetCardView(a))
		next = strconv.FormatInt(a.ID, 10)
	}
	if len(items) < f.Limit {
		next = ""
	}
	respond(w, M{"items": cards, "total": total, "next_cursor": next}, nil)
}

type w2cProbeView struct {
	AssetID         int64               `json:"asset_id"`
	FileVersion     int64               `json:"file_version"`
	Status          string              `json:"status"`
	Format          string              `json:"format"`
	VideoCodec      string              `json:"video_codec"`
	AudioCodecs     []string            `json:"audio_codecs"`
	SubtitleStreams []string            `json:"subtitle_streams"`
	Width           int64               `json:"width"`
	Height          int64               `json:"height"`
	FPS             string              `json:"fps"`
	DurationMS      int64               `json:"duration_ms"`
	BitRate         int64               `json:"bit_rate"`
	Streams         []media.ProbeStream `json:"streams"`
	CheckedAt       int64               `json:"checked_at"`
	Basic           bool                `json:"basic"`
}

func w2cProbeViewFrom(p store.MediaProbe) w2cProbeView {
	v := w2cProbeView{
		AssetID: p.AssetID, FileVersion: p.FileVersion, Status: p.Status, Format: p.Format,
		VideoCodec: p.VideoCodec, Width: p.Width, Height: p.Height, FPS: p.FPS,
		DurationMS: p.DurationMS, BitRate: p.BitRate, CheckedAt: p.CheckedAt,
		AudioCodecs: []string{}, SubtitleStreams: []string{}, Streams: []media.ProbeStream{},
	}
	_ = json.Unmarshal([]byte(p.AudioCodecsJSON), &v.AudioCodecs)
	_ = json.Unmarshal([]byte(p.SubtitleStreamsJSON), &v.SubtitleStreams)
	_ = json.Unmarshal([]byte(p.StreamsJSON), &v.Streams)
	return v
}

// w2cBasicProbe 无 ffprobe 时回退任务声明信息。
func (s *Server) w2cBasicProbe(a store.Asset, status string) w2cProbeView {
	v := w2cProbeView{AssetID: a.ID, FileVersion: a.FileVersion, Status: status, Basic: true,
		AudioCodecs: []string{}, SubtitleStreams: []string{}, Streams: []media.ProbeStream{}, CheckedAt: time.Now().Unix()}
	if t, err := s.db.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID); err == nil {
		v.DurationMS = int64(t.DurationSec * 1000)
		v.Width, v.Height = t.Width, t.Height
		v.VideoCodec = ruleengine.NormalizeCodec(t.CodecHint)
		v.Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(a.FinalPath)), ".")
	}
	return v
}

func (s *Server) w2cAssetDetail(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	respond(w, s.w2cAssetDetailView(a), nil)
}

func (s *Server) w2cAssetDetailView(a store.Asset) M {
	card := s.w2cAssetCardView(a)
	out := M{
		"id": card.ID, "account_id": card.AccountID, "source_id": card.SourceID,
		"source_title": card.SourceTitle, "peer_key": a.PeerKey, "msg_id": a.MsgID,
		"kind": card.Kind, "state": card.State, "file_name": card.FileName,
		"caption": card.Caption, "final_path": card.FinalPath, "path": card.Path,
		"size": card.Size, "file_size": card.FileSize, "sha256": a.SHA256,
		"duration_sec": card.DurationSec, "width": card.Width, "height": card.Height,
		"codec": card.Codec, "protected": card.Protected, "favorite": card.Favorite,
		"tags": card.Tags, "note": card.Note, "has_cover": card.HasCover,
		"created_at": card.CreatedAt,
		"asset": a, "card": card, "streaming": IsAssetStreaming(a.ID),
	}
	if a.SourceID > 0 {
		if src, err := s.db.Source(a.SourceID); err == nil {
			out["source"] = M{"id": src.ID, "title": src.Title, "username": src.Username, "peer_key": src.PeerKey}
		}
	}
	if a.Kind == "telegram" && a.PeerKey != "" && a.MsgID > 0 {
		out["telegram_link"] = w2cTelegramLink(s, a)
	}
	if p, err := s.db.MediaProbeFor(a.ID); err == nil {
		pv := w2cProbeViewFrom(p)
		pv.Basic = p.Status != "ok" || p.FileVersion != a.FileVersion
		out["probe"] = pv
	} else {
		out["probe"] = s.w2cBasicProbe(a, "unprobed")
	}
	derivs, _ := s.db.AssetDerivatives(a.ID)
	if derivs == nil {
		derivs = []store.AssetDerivative{}
	}
	out["derivatives"] = derivs
	subs, _ := s.db.PairedSubtitles(a.ID)
	seenPaths := map[string]bool{}
	for _, sc := range subs {
		if sc.LocalPath != "" {
			seenPaths[filepath.Clean(sc.LocalPath)] = true
		}
	}
	for _, comp := range s.w2cDiscoverCompanionSubtitles(a) {
		if !seenPaths[filepath.Clean(comp.LocalPath)] {
			subs = append(subs, comp)
			seenPaths[filepath.Clean(comp.LocalPath)] = true
		}
	}
	if subs == nil {
		subs = []store.SubtitleCandidate{}
	}
	out["subtitles"] = subs
	return out
}

func w2cTelegramLink(s *Server, a store.Asset) string {
	kind, raw, err := engine.ParsePeerKey(a.PeerKey)
	if err != nil {
		return ""
	}
	if a.SourceID > 0 {
		if src, err := s.db.Source(a.SourceID); err == nil && src.Username != "" {
			return fmt.Sprintf("https://t.me/%s/%d", src.Username, a.MsgID)
		}
	}
	if kind == "channel" || kind == "chat" {
		return fmt.Sprintf("https://t.me/c/%d/%d", raw, a.MsgID)
	}
	return ""
}

func (s *Server) w2cPatchAsset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	if a.State == "trashed" {
		fail(w, 404, errors.New("资产已回收"))
		return
	}
	var body struct {
		Protected *bool     `json:"protected"`
		Favorite  *bool     `json:"favorite"`
		Tags      *[]string `json:"tags"`
		Note      *string   `json:"note"`
	}
	if err := decode(r, &body); err != nil {
		fail(w, 400, err)
		return
	}
	if body.Protected == nil && body.Favorite == nil && body.Tags == nil && body.Note == nil {
		fail(w, 400, errors.New("缺少可更新字段"))
		return
	}
	meta := s.db.AssetMeta(a.ID)
	if body.Tags != nil {
		clean := make([]string, 0, len(*body.Tags))
		seen := map[string]bool{}
		for _, raw := range *body.Tags {
			t := strings.TrimSpace(raw)
			if t == "" || len(t) > 64 || seen[t] {
				continue
			}
			seen[t] = true
			clean = append(clean, t)
		}
		meta.Tags = clean
	}
	if body.Note != nil {
		note := strings.TrimSpace(*body.Note)
		if len(note) > 2000 {
			fail(w, 400, errors.New("备注长度超出上限"))
			return
		}
		meta.Note = note
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		if body.Protected != nil || body.Favorite != nil {
			if err := tx.SetAssetFlags(a.ID, body.Protected, body.Favorite); err != nil {
				return err
			}
		}
		if body.Tags != nil || body.Note != nil {
			if err := tx.SaveAssetMeta(a.ID, meta); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		fail(w, 400, err)
		return
	}
	a, err := s.db.GetAsset(a.ID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, s.w2cAssetDetailView(a), nil)
}

func (s *Server) w2cAssetProbe(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	if a.State == "trashed" {
		fail(w, 404, errors.New("资产已回收"))
		return
	}
	f, info, err := s.w2cOpenAssetFile(a)
	if err != nil {
		fail(w, 404, err)
		return
	}
	path := f.Name()
	_ = f.Close()
	prober := s.w2cProber()
	if !prober.Available() {
		v := s.w2cBasicProbe(a, "ffprobe_missing")
		_ = s.w2cPersistProbe(a, v)
		respond(w, v, nil)
		return
	}
	res, err := prober.ProbeFile(r.Context(), path)
	if err != nil {
		v := s.w2cBasicProbe(a, "probe_failed")
		_ = s.w2cPersistProbe(a, v)
		respond(w, v, nil)
		return
	}
	streamsJSON, _ := json.Marshal(res.Streams)
	audioJSON, _ := json.Marshal(res.AudioCodecs)
	subJSON, _ := json.Marshal(res.SubtitleStreams)
	p := store.MediaProbe{
		AssetID: a.ID, FileVersion: a.FileVersion, ProbeVersion: 1, Format: res.Format,
		VideoCodec: res.VideoCodec, AudioCodecsJSON: string(audioJSON), SubtitleStreamsJSON: string(subJSON),
		Width: int64(res.Width), Height: int64(res.Height), FPS: res.FPS, StreamsJSON: string(streamsJSON),
		DurationMS: res.DurationMS, BitRate: res.BitRate, Status: "ok",
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.SaveMediaProbe(p) }); err != nil {
		fail(w, 400, err)
		return
	}
	_ = info
	respond(w, w2cProbeViewFrom(p), nil)
}

func (s *Server) w2cPersistProbe(a store.Asset, v w2cProbeView) error {
	streamsJSON, _ := json.Marshal(v.Streams)
	audioJSON, _ := json.Marshal(v.AudioCodecs)
	subJSON, _ := json.Marshal(v.SubtitleStreams)
	return s.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveMediaProbe(store.MediaProbe{
			AssetID: a.ID, FileVersion: a.FileVersion, ProbeVersion: 1, Format: v.Format,
			VideoCodec: v.VideoCodec, AudioCodecsJSON: string(audioJSON), SubtitleStreamsJSON: string(subJSON),
			Width: v.Width, Height: v.Height, FPS: v.FPS, StreamsJSON: string(streamsJSON),
			DurationMS: v.DurationMS, BitRate: v.BitRate, Status: v.Status,
		})
	})
}

// ---------- #33 封面 ----------

// w2cCoverFile 返回已有海报或缓存封面路径；empty 表示需要生成或不可用。
func (s *Server) w2cCoverFile(a store.Asset, size string) string {
	if drive.IsRemote(a.FinalPath) || a.FinalPath == "" {
		return ""
	}
	clean := filepath.Clean(a.FinalPath)
	stem := strings.TrimSuffix(clean, filepath.Ext(clean))
	dir := filepath.Dir(clean)
	candidates := []string{stem + "-thumb.jpg", stem + "-poster.jpg", filepath.Join(dir, "poster.jpg")}
	for _, c := range candidates {
		if real, err := config.ValidateAllowedPath(c, s.cfg.AllowedRoots); err == nil && real == filepath.Clean(c) {
			if info, err := os.Lstat(real); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxTaskCoverBytes {
				return real
			}
		}
	}
	return ""
}

func (s *Server) w2cCoverCachePath(a store.Asset, size string) string {
	width := 320
	if size == "small" {
		width = 160
	}
	return filepath.Join(s.cfg.PkgVar, "cache", "covers", fmt.Sprintf("%d_v%d_%d.jpg", a.ID, a.FileVersion, width))
}

func (s *Server) w2cAssetCover(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	size := r.URL.Query().Get("size")
	switch size {
	case "", "small", "medium":
	default:
		fail(w, 400, errors.New("封面尺寸仅支持 small 或 medium"))
		return
	}
	if size == "" {
		size = "medium"
	}
	if a.State == "trashed" {
		fail(w, 404, errors.New("资产已回收"))
		return
	}
	cache := s.w2cCoverCachePath(a, size)
	path := ""
	if info, err := os.Lstat(cache); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		path = cache
	} else if existing := s.w2cCoverFile(a, size); existing != "" {
		path = existing
	} else {
		f, info, err := s.w2cOpenAssetFile(a)
		if err != nil {
			s.assetMessageThumbnail(w, a)
			return
		}
		video := f.Name()
		_ = f.Close()
		at := 0.0
		if sec, _ := s.db.AssetDurationSec(a); sec > 0 {
			at = sec * 0.1
		}
		width := 320
		if size == "small" {
			width = 160
		}
		if err := config.EnsurePrivateDir(filepath.Dir(cache)); err != nil {
			fail(w, 400, err)
			return
		}
		if err := s.w2cGenerator().Cover(r.Context(), video, cache, at, width); err != nil {
			s.assetMessageThumbnail(w, a)
			return
		}
		_ = info
		path = cache
	}
	f, err := os.Open(path)
	if err != nil {
		s.assetMessageThumbnail(w, a)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		s.assetMessageThumbnail(w, a)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), f)
}

// ---------- #34 九宫格多帧预览 ----------

func (s *Server) w2cStoryboardPath(a store.Asset) string {
	return filepath.Join(s.cfg.PkgVar, "cache", "storyboards", fmt.Sprintf("%d_v%d.jpg", a.ID, a.FileVersion))
}

func (s *Server) w2cStoryboardView(a store.Asset, d store.AssetDerivative) M {
	status := d.Status
	url := ""
	if status == "ready" {
		url = fmt.Sprintf("/api/assets/%d/storyboard/image", a.ID)
	}
	frames := []media.StoryboardFrame{}
	var meta struct {
		Frames []media.StoryboardFrame `json:"frames"`
	}
	if json.Unmarshal([]byte(d.MetadataJSON), &meta) == nil && meta.Frames != nil {
		frames = meta.Frames
	}
	return M{"status": status, "image_url": url, "frames": frames, "derivative_id": d.ID}
}

func (s *Server) w2cGetStoryboard(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	d, err := s.db.AssetDerivative(a.ID, "storyboard", a.FileVersion, "grid3x3")
	if errors.Is(err, sql.ErrNoRows) {
		respond(w, M{"status": "absent", "image_url": "", "frames": []media.StoryboardFrame{}}, nil)
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, s.w2cStoryboardView(a, d), nil)
}

var w2cStoryboardMu sync.Mutex

func (s *Server) w2cPostStoryboard(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	if a.State == "trashed" {
		fail(w, 404, errors.New("资产已回收"))
		return
	}
	d, err := s.db.AssetDerivative(a.ID, "storyboard", a.FileVersion, "grid3x3")
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, 400, err)
		return
	}
	if err == nil && d.Status == "ready" {
		if _, statErr := os.Lstat(s.w2cStoryboardPath(a)); statErr == nil {
			respond(w, s.w2cStoryboardView(a, d), nil)
			return
		}
	}
	if err == nil && d.Status == "running" {
		fail(w, 409, errors.New("九宫格正在生成中"))
		return
	}
	w2cStoryboardMu.Lock()
	defer w2cStoryboardMu.Unlock()
	d = store.AssetDerivative{AssetID: a.ID, Kind: "storyboard", SourceVersion: a.FileVersion, Preset: "grid3x3", Status: "running"}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.SaveAssetDerivative(&d) }); err != nil {
		fail(w, 400, err)
		return
	}
	f, _, err := s.w2cOpenAssetFile(a)
	if err != nil {
		s.w2cFailDerivative(d.ID, err)
		fail(w, 404, err)
		return
	}
	video := f.Name()
	_ = f.Close()
	duration, _ := s.db.AssetDurationSec(a)
	if duration <= 0 {
		if prober := s.w2cProber(); prober.Available() {
			if res, perr := prober.ProbeFile(r.Context(), video); perr == nil && res.DurationMS > 0 {
				duration = float64(res.DurationMS) / 1000
			}
		}
	}
	if duration <= 0 {
		s.w2cFailDerivative(d.ID, errors.New("时长未知"))
		fail(w, 400, errors.New("视频时长未知，无法生成多帧预览"))
		return
	}
	out := s.w2cStoryboardPath(a)
	if err := config.EnsurePrivateDir(filepath.Dir(out)); err != nil {
		s.w2cFailDerivative(d.ID, err)
		fail(w, 400, err)
		return
	}
	frames, err := s.w2cGenerator().Storyboard(r.Context(), video, out, duration, 320, 180)
	if err != nil {
		s.w2cFailDerivative(d.ID, err)
		fail(w, 400, err)
		return
	}
	meta, _ := json.Marshal(M{"frames": frames, "duration_sec": duration})
	d.Status, d.RelativePath, d.MetadataJSON = "ready", out, string(meta)
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.SaveAssetDerivative(&d) }); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, s.w2cStoryboardView(a, d), nil)
}

func (s *Server) w2cFailDerivative(id int64, cause error) {
	meta, _ := json.Marshal(M{"error": cause.Error()})
	_ = s.db.Write(context.Background(), func(tx *store.Tx) error {
		d, err := tx.AssetDerivativeByID(id)
		if err != nil {
			return err
		}
		d.Status, d.MetadataJSON = "failed", string(meta)
		return tx.SaveAssetDerivative(&d)
	})
}

func (s *Server) w2cStoryboardImage(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	d, err := s.db.AssetDerivative(a.ID, "storyboard", a.FileVersion, "grid3x3")
	if err != nil || d.Status != "ready" {
		fail(w, 404, errors.New("九宫格尚未生成"))
		return
	}
	path := s.w2cStoryboardPath(a)
	real, err := config.ValidateAllowedPath(path, []string{filepath.Join(s.cfg.PkgVar, "cache")})
	if err != nil || real != filepath.Clean(path) {
		fail(w, 404, errors.New("九宫格缓存不可用"))
		return
	}
	f, err := os.Open(real)
	if err != nil {
		fail(w, 404, errors.New("九宫格缓存不可用"))
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		fail(w, 404, errors.New("九宫格缓存不可用"))
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeContent(w, r, filepath.Base(real), info.ModTime(), f)
}

// ---------- #22 画面相似度扫描 ----------

type w2cFingerprintRow struct {
	asset  store.Asset
	frames []store.Fingerprint
	bucket int64
}

func (s *Server) w2cSimilarityScan(w http.ResponseWriter, r *http.Request) {
	account := s.extAccountID()
	job := store.Job{AccountID: account, Kind: "similarity_scan", DedupeKey: "scan", State: "running"}
	err := s.db.CreateJob(r.Context(), &job)
	if errors.Is(err, store.ErrJobConflict) {
		fail(w, 409, errors.New("相似度扫描已在进行中"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	go s.w2cRunSimilarityScan(ctx, job.ID, account)
	respond(w, M{"job_id": job.ID, "scanned_assets": 0, "pairs_found": 0, "ffmpeg_available": s.w2cGenerator().Available()}, nil)
}

func (s *Server) w2cRunSimilarityScan(ctx context.Context, jobID string, account int64) {
	gen := s.w2cGenerator()
	ffmpegOK := gen.Available()
	result := M{"scanned_assets": 0, "pairs_found": 0, "ffmpeg_available": ffmpegOK}
	if !ffmpegOK {
		_ = s.db.CompleteJob(ctx, jobID, result)
		return
	}
	assets, err := s.db.HealthyAssets(account, 2000)
	if err != nil {
		_ = s.db.FailJob(ctx, jobID, "list_assets", err.Error())
		return
	}
	// 先压缩精确重复项：同摘要组只保留一个代表参与画面比较。
	seenSHA := map[string]bool{}
	rows := make([]w2cFingerprintRow, 0, len(assets))
	for i, a := range assets {
		if a.SHA256 != "" {
			key := fmt.Sprintf("%d:%s", a.Size, a.SHA256)
			if seenSHA[key] {
				continue
			}
			seenSHA[key] = true
		}
		if drive.IsRemote(a.FinalPath) {
			continue
		}
		duration, _ := s.db.AssetDurationSec(a)
		if duration <= 0 {
			continue
		}
		frames, err := s.db.Fingerprints(a.ID, a.FileVersion)
		if err != nil || len(frames) == 0 {
			f, _, openErr := s.w2cOpenAssetFile(a)
			if openErr != nil {
				continue
			}
			video := f.Name()
			_ = f.Close()
			hashes, fpErr := gen.Fingerprint(ctx, video, duration)
			if fpErr != nil {
				continue
			}
			frames = make([]store.Fingerprint, 0, len(hashes))
			for _, h := range hashes {
				quality := h.Quality
				if !h.Valid {
					quality = -1
				}
				frames = append(frames, store.Fingerprint{AssetID: a.ID, Version: a.FileVersion, FrameNo: int64(h.FrameNo), Hash: int64(h.Hash), Quality: quality})
			}
			if err := s.db.Write(ctx, func(tx *store.Tx) error { return tx.SaveFingerprints(a.ID, a.FileVersion, frames) }); err != nil {
				continue
			}
		}
		rows = append(rows, w2cFingerprintRow{asset: a, frames: frames, bucket: int64(duration / 5)})
		_ = s.db.UpdateJobProgress(ctx, jobID, int64((i+1)*50/max(1, len(assets))), "")
	}
	pairs := 0
	for i := 0; i < len(rows); i++ {
		for j := i + 1; j < len(rows); j++ {
			if rows[i].bucket > rows[j].bucket+1 {
				break
			}
			if rows[j].bucket < rows[i].bucket-1 {
				continue
			}
			matched, score := w2cCompareFingerprints(rows[i].frames, rows[j].frames)
			if matched < 6 {
				continue
			}
			pair := store.SimilarPair{LeftID: rows[i].asset.ID, RightID: rows[j].asset.ID, Score: score,
				Version: rows[i].asset.FileVersion*100000 + rows[j].asset.FileVersion}
			if err := s.db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSimilarPair(&pair) }); err == nil {
				pairs++
			}
		}
	}
	result = M{"scanned_assets": len(rows), "pairs_found": pairs, "ffmpeg_available": true}
	_ = s.db.CompleteJob(ctx, jobID, result)
}

// w2cCompareFingerprints 统计有效帧中汉明距离 <= 8 的匹配数与平均分。
func w2cCompareFingerprints(left, right []store.Fingerprint) (int, float64) {
	byFrame := map[int64]store.Fingerprint{}
	for _, f := range right {
		byFrame[f.FrameNo] = f
	}
	matched := 0
	total := 0.0
	for _, f := range left {
		if f.Quality < 0 {
			continue
		}
		g, ok := byFrame[f.FrameNo]
		if !ok || g.Quality < 0 {
			continue
		}
		dist := media.HammingDistance(uint64(f.Hash), uint64(g.Hash))
		if dist <= 8 {
			matched++
			total += 1 - float64(dist)/64
		}
	}
	if matched == 0 {
		return 0, 0
	}
	return matched, total / float64(matched)
}

// ---------- #23 高清版本推荐 ----------

type w2cQualityPolicy struct {
	PreferredHeight      int      `json:"preferred_height"`
	PreferredCodecs      []string `json:"preferred_codecs"`
	RequiredLanguages    []string `json:"required_languages"`
	RequireSubtitle      bool     `json:"require_subtitle"`
	AutoRecycleConfirmed bool     `json:"auto_recycle_confirmed"`
}

func w2cDefaultQualityPolicy() w2cQualityPolicy {
	return w2cQualityPolicy{PreferredHeight: 1080, PreferredCodecs: []string{"h264", "hevc", "av1"}, RequiredLanguages: []string{}}
}

func (s *Server) w2cQualityPolicy(w http.ResponseWriter, r *http.Request) {
	p := w2cDefaultQualityPolicy()
	if r.Method == http.MethodPut {
		if err := decode(r, &p); err != nil {
			fail(w, 400, err)
			return
		}
		if p.PreferredHeight < 0 || p.PreferredHeight > 8192 {
			fail(w, 400, errors.New("首选高度超出范围"))
			return
		}
		for i, codec := range p.PreferredCodecs {
			p.PreferredCodecs[i] = ruleengine.NormalizeCodec(codec)
		}
		if err := w2cSavePolicy(r.Context(), s, "quality_policy_v1", p); err != nil {
			fail(w, 400, err)
			return
		}
	} else {
		w2cLoadPolicy(s, "quality_policy_v1", &p)
	}
	if p.PreferredCodecs == nil {
		p.PreferredCodecs = []string{}
	}
	if p.RequiredLanguages == nil {
		p.RequiredLanguages = []string{}
	}
	respond(w, p, nil)
}

// w2cQualityCandidate 是参与推荐的单个版本及其证据。
type w2cQualityCandidate struct {
	asset       store.Asset
	probe       store.MediaProbe
	probed      bool
	durationSec float64
	pixels      int64
	codecRank   int
	langs       map[string]bool
	subtitles   int
	excluded    string
}

func (s *Server) w2cQualityCandidateFor(a store.Asset, p w2cQualityPolicy) w2cQualityCandidate {
	c := w2cQualityCandidate{asset: a, codecRank: len(p.PreferredCodecs) + 1, langs: map[string]bool{}}
	c.durationSec, _ = s.db.AssetDurationSec(a)
	if a.State != "healthy" {
		c.excluded = "资产不健康"
		return c
	}
	if drive.IsRemote(a.FinalPath) || a.FinalPath == "" {
		c.excluded = "云端资产无法本地复核"
		return c
	}
	if pr, err := s.db.MediaProbeFor(a.ID); err == nil && pr.Status == "ok" && pr.FileVersion == a.FileVersion {
		c.probe, c.probed = pr, true
		c.pixels = pr.Width * pr.Height
		for i, want := range p.PreferredCodecs {
			if ruleengine.NormalizeCodec(pr.VideoCodec) == ruleengine.NormalizeCodec(want) {
				c.codecRank = i
				break
			}
		}
		var streams []media.ProbeStream
		_ = json.Unmarshal([]byte(pr.StreamsJSON), &streams)
		for _, st := range streams {
			switch st.CodecType {
			case "audio":
				if st.Language != "" {
					c.langs[strings.ToLower(st.Language)] = true
				}
			case "subtitle":
				c.subtitles++
			}
		}
		if pr.DurationMS > 0 {
			c.durationSec = float64(pr.DurationMS) / 1000
		}
	} else {
		c.excluded = "探测信息不完整，按元数据推荐"
		c.pixels = 0
		if t, err := s.db.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID); err == nil {
			c.pixels = t.Width * t.Height
		}
	}
	return c
}

// w2cSameCut 判断两个版本时长是否一致（误差 <= 2 秒或 5%）。
func w2cSameCut(a, b float64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	return diff <= 2 || diff <= 0.05*max(a, b)
}

// w2cLangsCover 判断保留件是否覆盖其他候选的独有音轨语言与字幕。
func w2cLangsCover(keep w2cQualityCandidate, others []w2cQualityCandidate) bool {
	for _, o := range others {
		for lang := range o.langs {
			if !keep.langs[lang] {
				return false
			}
		}
		if o.subtitles > keep.subtitles {
			return false
		}
	}
	return true
}

func (s *Server) w2cEvaluateRecommendation(assets []store.Asset, checkSameCut bool) (int64, string, []int64) {
	p := w2cDefaultQualityPolicy()
	w2cLoadPolicy(s, "quality_policy_v1", &p)
	cands := make([]w2cQualityCandidate, 0, len(assets))
	candidates := make([]int64, 0, len(assets))
	for _, a := range assets {
		c := s.w2cQualityCandidateFor(a, p)
		cands = append(cands, c)
		candidates = append(candidates, a.ID)
	}
	if len(cands) == 0 {
		return 0, "", candidates
	}
	if checkSameCut {
		for i := range cands {
			for j := range cands {
				if i != j && cands[i].durationSec > 0 && cands[j].durationSec > 0 && !w2cSameCut(cands[i].durationSec, cands[j].durationSec) {
					cands[i].excluded = "时长显著不同，疑似不同剪辑"
				}
			}
		}
	}
	eligible := make([]w2cQualityCandidate, 0, len(cands))
	for _, c := range cands {
		if c.excluded == "" {
			eligible = append(eligible, c)
		}
	}
	// 对精确重复组，若未做 ffprobe 但存在元数据分辨率，也允许参与推荐。
	if len(eligible) == 0 && !checkSameCut {
		for _, c := range cands {
			if c.pixels > 0 || c.asset.State == "healthy" {
				cp := c
				cp.excluded = ""
				eligible = append(eligible, cp)
			}
		}
	}
	rank := func(a, b w2cQualityCandidate) bool {
		if a.probed != b.probed {
			return a.probed
		}
		if p.PreferredHeight > 0 && (a.probed && b.probed) {
			ah, bh := a.probe.Height, b.probe.Height
			aDist, bDist := w2cAbs64(ah-int64(p.PreferredHeight)), w2cAbs64(bh-int64(p.PreferredHeight))
			if aDist != bDist {
				return aDist < bDist
			}
		}
		if a.pixels != b.pixels {
			return a.pixels > b.pixels
		}
		if a.codecRank != b.codecRank {
			return a.codecRank < b.codecRank
		}
		if len(a.langs) != len(b.langs) {
			return len(a.langs) > len(b.langs)
		}
		if a.subtitles != b.subtitles {
			return a.subtitles > b.subtitles
		}
		if a.probe.BitRate != b.probe.BitRate {
			return a.probe.BitRate > b.probe.BitRate
		}
		if a.asset.Protected != b.asset.Protected {
			return a.asset.Protected
		}
		return a.asset.ID < b.asset.ID
	}
	preferred := int64(0)
	explanation := ""
	if len(eligible) > 0 {
		best := eligible[0]
		for _, c := range eligible[1:] {
			if rank(c, best) {
				best = c
			}
		}
		others := make([]w2cQualityCandidate, 0, len(eligible))
		for _, c := range eligible {
			if c.asset.ID != best.asset.ID {
				others = append(others, c)
			}
		}
		requiredOK := true
		for _, lang := range p.RequiredLanguages {
			if !best.langs[strings.ToLower(lang)] {
				requiredOK = false
			}
		}
		if p.RequireSubtitle && best.subtitles == 0 {
			requiredOK = false
		}
		switch {
		case !requiredOK:
			explanation = "首选版本缺少所需音轨语言或字幕，保留并列候选"
		case !w2cLangsCover(best, others):
			explanation = "其他版本存在独有音轨或字幕，保留并列候选"
		case !best.probed:
			explanation = "按元数据推荐：缺少完整探测信息"
			preferred = best.asset.ID
		default:
			preferred = best.asset.ID
			explanation = fmt.Sprintf("推荐 %d×%d %s 版本（实测像素与编码偏好优先）", best.probe.Width, best.probe.Height, best.probe.VideoCodec)
		}
	} else {
		explanation = "候选均不可比较：" + cands[0].excluded
	}
	for _, c := range cands {
		if c.asset.Protected {
			explanation += "；受保护版本不参与自动回收"
			break
		}
	}
	return preferred, explanation, candidates
}

func (s *Server) w2cRecommend(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(r.PathValue("id"))
	if rawID == "" {
		fail(w, 400, errors.New("分组编号无效"))
		return
	}
	account := s.extAccountID()
	if strings.HasPrefix(rawID, "exact:") || strings.HasPrefix(rawID, "hardlink:") {
		groups, _, err := s.w2cDuplicateGroups("all")
		if err != nil {
			fail(w, 400, err)
			return
		}
		for _, g := range groups {
			if g.ID != rawID {
				continue
			}
			ids := make([]int64, 0, len(g.Assets))
			for _, card := range g.Assets {
				ids = append(ids, card.ID)
			}
			members, err := s.db.AssetsByIDs(ids)
			if err != nil {
				fail(w, 400, err)
				return
			}
			preferred, explanation, candidates := s.w2cEvaluateRecommendation(members, false)
			respond(w, M{"group_id": g.ID, "preferred_asset_id": preferred, "recommended_asset_id": preferred, "explanation": explanation, "candidates": candidates}, nil)
			return
		}
		fail(w, 404, errors.New("重复分组不存在"))
		return
	}
	pairStr := strings.TrimPrefix(rawID, "similar:")
	id, err := strconv.ParseInt(pairStr, 10, 64)
	if err != nil || id < 1 {
		fail(w, 400, errors.New("资产或相似对编号无效"))
		return
	}
	pair, err := s.db.SimilarPair(id)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, errors.New("相似对不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	assets, err := s.db.AssetsByIDs([]int64{pair.LeftID, pair.RightID})
	if err != nil {
		fail(w, 400, err)
		return
	}
	for _, a := range assets {
		if a.AccountID != account {
			fail(w, 404, errors.New("相似对不存在"))
			return
		}
	}
	if len(assets) < 2 {
		fail(w, 404, errors.New("相似对资产缺失"))
		return
	}
	groupID := fmt.Sprintf("similar:%d", pair.ID)
	preferred, explanation, candidates := s.w2cEvaluateRecommendation(assets, true)
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.SetSimilarPairDecision(pair.ID, "recommended", preferred, 1, explanation)
	}); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"group_id": groupID, "preferred_asset_id": preferred, "recommended_asset_id": preferred, "explanation": explanation, "candidates": candidates}, nil)
}

func w2cAbs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// ---------- #27 重复文件管理 ----------

type w2cDuplicateGroup struct {
	ID                 string         `json:"id"`
	GroupID            string         `json:"group_id"`
	Kind               string         `json:"kind"`
	Assets             []w2cAssetCard `json:"assets"`
	Score              float64        `json:"score,omitempty"`
	Decision           string         `json:"decision,omitempty"`
	PreferredAssetID   int64          `json:"preferred_asset_id,omitempty"`
	RecommendedAssetID int64          `json:"recommended_asset_id,omitempty"`
	Explanation        string         `json:"explanation,omitempty"`
	LogicalBytes       int64          `json:"logical_bytes"`
	PhysicalBytes      int64          `json:"physical_bytes"`
	ReclaimableBytes   int64          `json:"reclaimable_bytes"`
	ProtectedCount     int            `json:"protected_count"`
	PairID             int64          `json:"pair_id,omitempty"`
	ids                map[int64]bool
}

// w2cInodeKey 组合卷与 inode 作为物理身份键；缺失身份时退回按路径独立计数。
func w2cInodeKey(a store.Asset) string {
	if a.Device != 0 && a.Inode != 0 {
		return fmt.Sprintf("%d:%d", a.Device, a.Inode)
	}
	return "path:" + a.FinalPath
}

func w2cGroupStats(assets []store.Asset, all []store.Asset, preferredID int64) (logical, physical, reclaimable int64) {
	inGroup := map[string]int{}
	seen := map[string]int64{}
	keepAsset := assets[0]
	foundKeep := false
	for _, a := range assets {
		if preferredID > 0 && a.ID == preferredID {
			keepAsset = a
			foundKeep = true
		}
		logical += a.Size
		key := w2cInodeKey(a)
		inGroup[key]++
		if _, ok := seen[key]; !ok {
			seen[key] = a.Size
			physical += a.Size
		}
	}
	if !foundKeep {
		for _, a := range assets {
			if a.Protected {
				keepAsset = a
				break
			}
		}
	}
	// 同一物理 inode 的多条硬链接只占一份物理容量：
	// 保留件所在的物理 inode 不会被释放（0 字节）；其余物理 inode 仅在其全部健康链接均位于组内且无受保护引用时，才计入 1 份物理大小。
	global := map[string]int{}
	protectedInodes := map[string]bool{}
	for _, a := range all {
		k := w2cInodeKey(a)
		global[k]++
		if a.Protected {
			protectedInodes[k] = true
		}
	}
	keepKey := w2cInodeKey(keepAsset)
	for key, n := range inGroup {
		if key == keepKey || global[key] != n || protectedInodes[key] {
			continue
		}
		reclaimable += seen[key]
	}
	return
}

func (s *Server) w2cDuplicateGroups(kind string) ([]w2cDuplicateGroup, M, error) {
	account := s.extAccountID()
	assets, err := s.db.HealthyAssets(account, 5000)
	if err != nil {
		return nil, nil, err
	}
	byID := map[int64]store.Asset{}
	for _, a := range assets {
		byID[a.ID] = a
	}
	groups := []w2cDuplicateGroup{}
	add := func(g w2cDuplicateGroup, members []store.Asset) {
		g.GroupID = g.ID
		g.Assets = make([]w2cAssetCard, 0, len(members))
		g.ids = map[int64]bool{}
		for _, a := range members {
			g.Assets = append(g.Assets, s.w2cAssetCardView(a))
			g.ids[a.ID] = true
			if a.Protected {
				g.ProtectedCount++
			}
		}
		if g.PreferredAssetID == 0 && g.Kind != "hardlink" {
			pref, expl, _ := s.w2cEvaluateRecommendation(members, g.Kind == "similar")
			if pref > 0 {
				g.PreferredAssetID = pref
				if g.Explanation == "" {
					g.Explanation = expl
				}
			}
		}
		g.RecommendedAssetID = g.PreferredAssetID
		g.LogicalBytes, g.PhysicalBytes, g.ReclaimableBytes = w2cGroupStats(members, assets, g.PreferredAssetID)
		groups = append(groups, g)
	}
	if kind == "all" || kind == "exact" {
		exact := map[string][]store.Asset{}
		order := []string{}
		for _, a := range assets {
			if a.SHA256 == "" || a.Size <= 0 {
				continue
			}
			key := fmt.Sprintf("%d:%s", a.Size, a.SHA256)
			if len(exact[key]) == 0 {
				order = append(order, key)
			}
			exact[key] = append(exact[key], a)
		}
		for _, key := range order {
			if len(exact[key]) > 1 {
				add(w2cDuplicateGroup{ID: "exact:" + key, Kind: "exact"}, exact[key])
			}
		}
	}
	if kind == "all" || kind == "hardlink" {
		links := map[string][]store.Asset{}
		order := []string{}
		for _, a := range assets {
			if a.Device == 0 || a.Inode == 0 {
				continue
			}
			key := w2cInodeKey(a)
			if len(links[key]) == 0 {
				order = append(order, key)
			}
			links[key] = append(links[key], a)
		}
		for _, key := range order {
			if len(links[key]) > 1 {
				add(w2cDuplicateGroup{ID: "hardlink:" + key, Kind: "hardlink"}, links[key])
			}
		}
	}
	if kind == "all" || kind == "similar" {
		pairs, err := s.db.SimilarPairs(account)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range pairs {
			if p.Decision == "ignored" || p.Decision == "different" {
				continue
			}
			left, okL := byID[p.LeftID]
			right, okR := byID[p.RightID]
			if !okL || !okR {
				continue
			}
			add(w2cDuplicateGroup{ID: fmt.Sprintf("similar:%d", p.ID), Kind: "similar", Score: p.Score,
				Decision: p.Decision, PreferredAssetID: p.PreferredAssetID, Explanation: p.Explanation, PairID: p.ID},
				[]store.Asset{left, right})
		}
	}
	summaryLogical, summaryPhysical := int64(0), int64(0)
	physSeen := map[string]int64{}
	for _, a := range assets {
		summaryLogical += a.Size
		key := w2cInodeKey(a)
		if _, ok := physSeen[key]; !ok {
			physSeen[key] = a.Size
			summaryPhysical += a.Size
		}
	}
	reclaimable := int64(0)
	for _, g := range groups {
		if g.Kind != "hardlink" {
			reclaimable += g.ReclaimableBytes
		}
	}
	return groups, M{"logical_bytes": summaryLogical, "physical_bytes": summaryPhysical, "reclaimable_bytes": reclaimable}, nil
}

func (s *Server) w2cListDuplicateGroups(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	switch kind {
	case "", "all", "exact", "similar", "hardlink":
	default:
		fail(w, 400, errors.New("分组类型仅支持 all、exact、similar 或 hardlink"))
		return
	}
	if kind == "" {
		kind = "all"
	}
	groups, summary, err := s.w2cDuplicateGroups(kind)
	if err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"items": groups, "summary": summary}, nil)
}

// w2cDupAction 是计划中的单个分组处置动作。
type w2cDupAction struct {
	GroupID        string  `json:"group_id"`
	Action         string  `json:"action"`
	KeepAssetID    int64   `json:"keep_asset_id,omitempty"`
	TargetAssetIDs []int64 `json:"target_asset_ids,omitempty"`
}

// w2cDupPlanItem 是冻结到计划里的单资产处置条目。
type w2cDupPlanItem struct {
	GroupID     string `json:"group_id"`
	GroupKind   string `json:"group_kind"`
	Action      string `json:"action"`
	AssetID     int64  `json:"asset_id"`
	FileVersion int64  `json:"file_version"`
	SHA256      string `json:"sha256"`
	Device      int64  `json:"device"`
	Inode       int64  `json:"inode"`
	Size        int64  `json:"size"`
	FinalPath   string `json:"final_path"`
	Protected   bool   `json:"protected"`
	KeepAssetID int64  `json:"keep_asset_id,omitempty"`
	PairID      int64  `json:"pair_id,omitempty"`
}

func (s *Server) w2cCreateDuplicatePlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Actions []w2cDupAction `json:"actions"`
	}
	if err := decode(r, &body); err != nil {
		fail(w, 400, err)
		return
	}
	if len(body.Actions) == 0 || len(body.Actions) > 200 {
		fail(w, 400, errors.New("动作数量需在 1 到 200 之间"))
		return
	}
	groups, _, err := s.w2cDuplicateGroups("all")
	if err != nil {
		fail(w, 400, err)
		return
	}
	byGroup := map[string]w2cDuplicateGroup{}
	for _, g := range groups {
		byGroup[g.ID] = g
	}
	account := s.extAccountID()
	assets, err := s.db.HealthyAssets(account, 5000)
	if err != nil {
		fail(w, 400, err)
		return
	}
	byID := map[int64]store.Asset{}
	for _, a := range assets {
		byID[a.ID] = a
	}
	// plannedTrash 记录本次计划要回收的物理身份计数，用于立即/最终释放估算。
	plannedTrash := map[int64]bool{}
	items := []w2cDupPlanItem{}
	logical := int64(0)
	seenAction := map[string]bool{}
	for _, act := range body.Actions {
		g, ok := byGroup[act.GroupID]
		if !ok {
			fail(w, 400, fmt.Errorf("分组 %s 不存在或已变化", act.GroupID))
			return
		}
		switch act.Action {
		case "ignore", "keep_all", "hardlink", "trash":
		default:
			fail(w, 400, errors.New("动作仅支持 ignore、keep_all、hardlink 或 trash"))
			return
		}
		if seenAction[act.GroupID] {
			fail(w, 400, errors.New("同一分组只能有一个动作"))
			return
		}
		seenAction[act.GroupID] = true
		if act.Action == "ignore" || act.Action == "keep_all" {
			if act.Action == "ignore" && g.Kind != "similar" {
				fail(w, 400, errors.New("只有相似分组支持忽略"))
				return
			}
			items = append(items, w2cDupPlanItem{GroupID: act.GroupID, GroupKind: g.Kind, Action: act.Action, PairID: g.PairID})
			continue
		}
		keepID := act.KeepAssetID
		if keepID == 0 {
			if g.PreferredAssetID > 0 && g.ids[g.PreferredAssetID] {
				keepID = g.PreferredAssetID
			} else {
				// 默认保留受保护或最早入库的一份健康副本。
				for _, card := range g.Assets {
					a := byID[card.ID]
					if a.Protected {
						keepID = a.ID
						break
					}
				}
				if keepID == 0 {
					keepID = g.Assets[0].ID
				}
			}
		}
		if !g.ids[keepID] {
			fail(w, 400, errors.New("保留件必须属于该分组"))
			return
		}
		keep := byID[keepID]
		if keep.State != "healthy" {
			fail(w, 400, errors.New("保留件必须健康"))
			return
		}
		targets := map[int64]bool{}
		if len(act.TargetAssetIDs) > 0 {
			for _, id := range act.TargetAssetIDs {
				if !g.ids[id] || id == keepID {
					fail(w, 400, errors.New("处置目标必须属于该分组且不含保留件"))
					return
				}
				targets[id] = true
			}
		} else {
			for _, card := range g.Assets {
				if card.ID != keepID {
					targets[card.ID] = true
				}
			}
		}
		if len(targets) == 0 {
			fail(w, 400, errors.New("没有可处置的目标"))
			return
		}
		if len(targets) >= len(g.Assets) {
			fail(w, 400, errors.New("至少保留一份健康副本"))
			return
		}
		if act.Action == "trash" {
			// 全组硬链接同一物理身份时回收不释放空间，但仍要求保留一份路径。
			for id := range targets {
				a := byID[id]
				if a.Protected {
					fail(w, 400, errors.New("受保护资产不能回收"))
					return
				}
				if g.Kind == "similar" && g.Decision != "recommended" && g.Decision != "confirmed" {
					fail(w, 400, errors.New("相似分组需先确认推荐版本再回收"))
					return
				}
				if plannedTrash[id] {
					fail(w, 400, errors.New("同一资产出现在多个回收动作中"))
					return
				}
				plannedTrash[id] = true
				logical += a.Size
				items = append(items, w2cDupPlanItem{GroupID: act.GroupID, GroupKind: g.Kind, Action: "trash",
					AssetID: id, FileVersion: a.FileVersion, SHA256: a.SHA256, Device: a.Device, Inode: a.Inode,
					Size: a.Size, FinalPath: a.FinalPath, Protected: a.Protected, KeepAssetID: keepID, PairID: g.PairID})
			}
			continue
		}
		// hardlink：仅同内容组允许，且保留件与目标必须同卷。
		if g.Kind == "similar" {
			fail(w, 400, errors.New("疑似相似分组不支持硬链接合并"))
			return
		}
		for id := range targets {
			a := byID[id]
			if a.Protected {
				fail(w, 400, errors.New("受保护资产不能改写为硬链接"))
				return
			}
			if a.SHA256 == "" || a.SHA256 != keep.SHA256 || a.Size != keep.Size {
				fail(w, 400, errors.New("硬链接合并要求内容摘要一致"))
				return
			}
			if plannedTrash[id] {
				fail(w, 400, errors.New("同一资产出现在多个处置动作中"))
				return
			}
			plannedTrash[id] = true
			logical += a.Size
			items = append(items, w2cDupPlanItem{GroupID: act.GroupID, GroupKind: g.Kind, Action: "hardlink",
				AssetID: id, FileVersion: a.FileVersion, SHA256: a.SHA256, Device: a.Device, Inode: a.Inode,
				Size: a.Size, FinalPath: a.FinalPath, Protected: a.Protected, KeepAssetID: keepID, PairID: g.PairID})
		}
	}
	// 立即释放：仅回收动作、且物理身份的全部现存链接都被回收时才计入；
	// 硬链接合并会保留目标路径并新增链接，本次不释放物理空间。
	inodeLinks := map[string][]int64{}
	inodeSize := map[string]int64{}
	for _, a := range assets {
		key := w2cInodeKey(a)
		inodeLinks[key] = append(inodeLinks[key], a.ID)
		inodeSize[key] = a.Size
	}
	trashOnly := map[int64]bool{}
	for _, it := range items {
		if it.Action == "trash" {
			trashOnly[it.AssetID] = true
		}
	}
	immediate, eventual := int64(0), int64(0)
	counted := map[string]bool{}
	for _, it := range items {
		if it.Action != "trash" {
			continue
		}
		a := byID[it.AssetID]
		key := w2cInodeKey(a)
		allTrashed := true
		for _, id := range inodeLinks[key] {
			if !trashOnly[id] {
				allTrashed = false
				break
			}
		}
		if allTrashed && !counted[key] {
			counted[key] = true
			immediate += inodeSize[key]
			if !w2cSameIdentity(byID[it.KeepAssetID], a) {
				eventual += inodeSize[key]
			}
		}
	}
	reqHash, err := store.HashRequest(body)
	if err != nil {
		fail(w, 400, err)
		return
	}
	payload, _ := json.Marshal(M{"logical_bytes": logical, "immediate_free_bytes": immediate, "eventual_free_bytes": eventual})
	plan := store.Plan{AccountID: account, Kind: "duplicates", RequestHash: reqHash, PayloadJSON: string(payload)}
	planItems := make([]store.PlanItem, 0, len(items))
	for i, it := range items {
		raw, _ := json.Marshal(it)
		planItems = append(planItems, store.PlanItem{
			ItemKey: fmt.Sprintf("%03d:%s:%d", i, it.Action, it.AssetID), Version: strconv.FormatInt(it.FileVersion, 10),
			Decision: it.Action, Selected: true, PayloadJSON: string(raw),
		})
	}
	if err := s.db.CreatePlan(r.Context(), &plan, planItems); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"plan_id": plan.ID, "revision": plan.Revision, "logical_bytes": logical,
		"immediate_free_bytes": immediate, "eventual_free_bytes": eventual, "items": items}, nil)
}

func w2cSameIdentity(a, b store.Asset) bool {
	return a.Device != 0 && a.Inode != 0 && a.Device == b.Device && a.Inode == b.Inode
}

// w2cHardlinkReplace 用保留件的临时硬链接原子替换目标路径，保持目标路径可访问。
func (s *Server) w2cHardlinkReplace(ctx context.Context, keep, target store.Asset) error {
	if IsAssetStreaming(target.ID) {
		return errors.New("目标资产正在播放，请稍后再合并")
	}
	if keep.SHA256 == "" || keep.SHA256 != target.SHA256 || keep.Size != target.Size {
		return errors.New("硬链接合并要求内容摘要一致")
	}
	kf, _, err := s.w2cOpenAssetFile(keep)
	if err != nil {
		return err
	}
	keepPath := kf.Name()
	_ = kf.Close()
	tf, _, err := s.w2cOpenAssetFile(target)
	if err != nil {
		return err
	}
	targetPath := tf.Name()
	_ = tf.Close()
	if other, err := s.db.AssetByAnyPath(targetPath); err == nil && other.ID != target.ID {
		return errors.New("同路径存在其他资产引用，拒绝合并")
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// 执行前重新复核保留件内容仍与冻结摘要一致。
	if sha, err := w2cHashFile(keepPath, keep.Size); err != nil || sha != keep.SHA256 {
		return errors.New("保留件复核失败，已中止合并")
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".tgdl-link-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpName)
	defer os.Remove(tmpName)
	if err := os.Link(keepPath, tmpName); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return errors.New("保留件与目标不在同一卷，无法硬链接")
		}
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	_ = config.EnsureSharedFile(targetPath)
	identity, err := store.IdentifyFile(targetPath)
	if err != nil {
		return err
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		return tx.RefreshAssetIdentity(target.ID, identity.Device, identity.Inode, identity.MtimeNS)
	})
}

func (s *Server) w2cCommitDuplicatePlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	var body struct {
		RequestID string `json:"request_id"`
		Revision  int64  `json:"revision"`
	}
	if err := decode(r, &body); err != nil {
		fail(w, 400, err)
		return
	}
	if strings.TrimSpace(body.RequestID) == "" {
		fail(w, 400, errors.New("缺少请求号"))
		return
	}
	account := s.extAccountID()
	reqHash := hashRequestOrPanic(body)
	// 文件操作不能嵌套在写事务内，先查回执幂等重放。
	if prev, err := s.db.PlanCommitReceipt(account, "duplicates", body.RequestID); err == nil {
		if prev.RequestHash != reqHash {
			fail(w, 409, store.ErrPlanConflict)
			return
		}
		respondRaw(w, json.RawMessage(prev.ResponseJSON))
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		fail(w, 400, err)
		return
	}
	plan, err := s.db.GetPlan(planID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 410, store.ErrPlanExpired)
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	if plan.AccountID != account || plan.Kind != "duplicates" {
		fail(w, 404, errors.New("计划不存在"))
		return
	}
	if plan.ExpiresAt <= time.Now().Unix() {
		fail(w, 410, store.ErrPlanExpired)
		return
	}
	if body.Revision != 0 && plan.Revision != body.Revision {
		fail(w, 409, store.ErrPlanRevision)
		return
	}
	items, err := s.db.ListPlanItems(planID)
	if err != nil {
		fail(w, 400, err)
		return
	}
	ctx := r.Context()
	type itemResult struct {
		Key    string `json:"id"`
		Action string `json:"action"`
		Result string `json:"result"`
		Reason string `json:"reason,omitempty"`
	}
	results := []itemResult{}
	processed, trashed, hardlinked, ignored := 0, 0, 0, 0
	errs := []M{}
	// 先整体复核冻结身份与保留件健康，任何一条不满足即拒绝整个计划。
	type prepared struct {
		key  string
		item w2cDupPlanItem
	}
	preparedItems := []prepared{}
	for _, pi := range items {
		var it w2cDupPlanItem
		if err := json.Unmarshal([]byte(pi.PayloadJSON), &it); err != nil {
			fail(w, 409, errors.New("计划数据损坏，请重新生成"))
			return
		}
		if it.Action == "ignore" || it.Action == "keep_all" {
			preparedItems = append(preparedItems, prepared{pi.ItemKey, it})
			continue
		}
		a, err := s.db.GetAsset(it.AssetID)
		if err != nil || a.AccountID != account || a.State != "healthy" ||
			a.FileVersion != it.FileVersion || a.SHA256 != it.SHA256 || a.Size != it.Size ||
			filepath.Clean(a.FinalPath) != filepath.Clean(it.FinalPath) ||
			(a.Device != 0 && it.Device != 0 && (a.Device != it.Device || a.Inode != it.Inode)) {
			fail(w, 409, fmt.Errorf("资产 %d 已变化，请重新生成预览", it.AssetID))
			return
		}
		if a.Protected != it.Protected || a.Protected {
			fail(w, 409, fmt.Errorf("资产 %d 保护状态已变化或受保护", it.AssetID))
			return
		}
		if it.KeepAssetID > 0 {
			keep, err := s.db.GetAsset(it.KeepAssetID)
			if err != nil || keep.AccountID != account || keep.State != "healthy" {
				fail(w, 409, fmt.Errorf("保留件 %d 不再健康，已中止", it.KeepAssetID))
				return
			}
		}
		preparedItems = append(preparedItems, prepared{pi.ItemKey, it})
	}
	for _, pr := range preparedItems {
		it := pr.item
		res := itemResult{Key: pr.key, Action: it.Action, Result: "ok"}
		var opErr error
		switch it.Action {
		case "ignore":
			if it.PairID > 0 {
				opErr = s.db.Write(ctx, func(tx *store.Tx) error {
					return tx.SetSimilarPairDecision(it.PairID, "ignored", 0, 0, "用户判定这两部不同")
				})
			}
			ignored++
		case "keep_all":
			if it.PairID > 0 {
				opErr = s.db.Write(ctx, func(tx *store.Tx) error {
					return tx.SetSimilarPairDecision(it.PairID, "kept", 0, 0, "用户选择保留全部")
				})
			}
		case "trash":
			opErr = MoveAssetToTrash(ctx, s, it.AssetID, "duplicate:"+it.GroupID)
			if opErr == nil {
				trashed++
			}
		case "hardlink":
			keep, err := s.db.GetAsset(it.KeepAssetID)
			if err != nil {
				opErr = err
			} else {
				target, err := s.db.GetAsset(it.AssetID)
				if err != nil {
					opErr = err
				} else if w2cSameIdentity(keep, target) {
					opErr = nil
				} else {
					opErr = s.w2cHardlinkReplace(ctx, keep, target)
				}
			}
			if opErr == nil {
				hardlinked++
			}
		}
		processed++
		if opErr != nil {
			res.Result, res.Reason = "failed", opErr.Error()
			errs = append(errs, M{"id": pr.key, "asset_id": it.AssetID, "error": opErr.Error()})
		}
		results = append(results, res)
	}
	receipt, err := s.db.CommitPlanIdempotent(ctx, store.PlanCommitRequest{
		AccountID: account, Kind: "duplicates", RequestID: body.RequestID, RequestHash: reqHash,
		PlanID: planID, Revision: body.Revision,
	}, func(tx *store.Tx) (any, error) {
		for _, res := range results {
			if err := tx.UpdatePlanItemResult(planID, res.Key, res.Result, 0, res.Reason); err != nil {
				return nil, err
			}
		}
		return M{"processed": processed, "trashed": trashed, "hardlinked": hardlinked, "ignored": ignored, "errors": errs}, nil
	})
	if errors.Is(err, store.ErrPlanExpired) {
		fail(w, 410, err)
		return
	}
	if errors.Is(err, store.ErrPlanConflict) || errors.Is(err, store.ErrPlanRevision) {
		fail(w, 409, err)
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	respondRaw(w, receipt)
}

// ---------- #35 自动转码 ----------

type w2cTranscodePolicy struct {
	Enabled         bool   `json:"enabled"`
	Preset          string `json:"preset"`
	ScheduleOnly    bool   `json:"schedule_only"`
	AllowSwFallback bool   `json:"allow_sw_fallback"`
	KeepOriginal    bool   `json:"keep_original"`
}

func w2cDefaultTranscodePolicy() w2cTranscodePolicy {
	return w2cTranscodePolicy{Enabled: false, Preset: "h264_compat", KeepOriginal: true}
}

func (s *Server) w2cTranscodePolicy(w http.ResponseWriter, r *http.Request) {
	p := w2cDefaultTranscodePolicy()
	if r.Method == http.MethodPut {
		if err := decode(r, &p); err != nil {
			fail(w, 400, err)
			return
		}
		if !media.ValidTranscodePreset(p.Preset) {
			fail(w, 400, errors.New("转码预设仅支持 remux、h264_compat 或 hevc_save"))
			return
		}
		if err := w2cSavePolicy(r.Context(), s, "transcode_policy_v1", p); err != nil {
			fail(w, 400, err)
			return
		}
	} else {
		w2cLoadPolicy(s, "transcode_policy_v1", &p)
		if !media.ValidTranscodePreset(p.Preset) {
			p.Preset = "h264_compat"
		}
	}
	respond(w, p, nil)
}

// w2cTranscodeMu 保证全服务同一时刻只有一个转码进程。
var w2cTranscodeMu sync.Mutex

func (s *Server) w2cPostTranscode(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	var body struct {
		Preset string `json:"preset"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &body); err != nil {
			fail(w, 400, err)
			return
		}
	}
	if body.Preset == "" {
		p := w2cDefaultTranscodePolicy()
		w2cLoadPolicy(s, "transcode_policy_v1", &p)
		body.Preset = p.Preset
	}
	if !media.ValidTranscodePreset(body.Preset) {
		fail(w, 400, errors.New("转码预设仅支持 remux、h264_compat 或 hevc_save"))
		return
	}
	if a.State != "healthy" || drive.IsRemote(a.FinalPath) {
		fail(w, 400, errors.New("仅支持健康的本地资产"))
		return
	}
	if isDeriv, err := s.db.IsDerivativeOutput(a.ID); err == nil && isDeriv {
		fail(w, 400, errors.New("转码产物不再参与转码"))
		return
	}
	d, err := s.db.AssetDerivative(a.ID, "transcode", a.FileVersion, body.Preset)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, 400, err)
		return
	}
	if err == nil && d.Status == "ready" {
		respond(w, M{"job_id": "", "derivative_id": d.ID, "status": d.Status}, nil)
		return
	}
	if err == nil && (d.Status == "pending" || d.Status == "running") {
		fail(w, 409, errors.New("同源版本与预设的转码已在队列中"))
		return
	}
	gen := s.w2cGenerator()
	if !gen.Available() {
		fail(w, 400, media.ErrNoFFmpeg)
		return
	}
	job := store.Job{AccountID: a.AccountID, Kind: "transcode", DedupeKey: fmt.Sprintf("%d:%d:%s", a.ID, a.FileVersion, body.Preset), State: "running"}
	if err := s.db.CreateJob(r.Context(), &job); err != nil {
		if errors.Is(err, store.ErrJobConflict) {
			fail(w, 409, errors.New("同源版本与预设的转码已在队列中"))
			return
		}
		fail(w, 400, err)
		return
	}
	d = store.AssetDerivative{AssetID: a.ID, Kind: "transcode", SourceVersion: a.FileVersion, Preset: body.Preset, Status: "pending"}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error { return tx.SaveAssetDerivative(&d) }); err != nil {
		_ = s.db.FailJob(context.WithoutCancel(r.Context()), job.ID, "create_derivative", err.Error())
		fail(w, 400, err)
		return
	}
	go s.w2cRunTranscode(context.WithoutCancel(r.Context()), job.ID, a.ID, d.ID, body.Preset)
	respond(w, M{"job_id": job.ID, "derivative_id": d.ID, "status": d.Status}, nil)
}

func (s *Server) w2cRunTranscode(ctx context.Context, jobID string, assetID, derivativeID int64, preset string) {
	w2cTranscodeMu.Lock()
	defer w2cTranscodeMu.Unlock()
	failJob := func(code string, cause error) {
		s.w2cFailDerivative(derivativeID, cause)
		_ = s.db.FailJob(ctx, jobID, code, cause.Error())
	}
	a, err := s.db.GetAsset(assetID)
	if err != nil {
		failJob("asset", err)
		return
	}
	if err := s.db.Write(ctx, func(tx *store.Tx) error { return tx.SetDerivativeStatus(derivativeID, "pending", "running") }); err != nil {
		failJob("start", err)
		return
	}
	f, _, err := s.w2cOpenAssetFile(a)
	if err != nil {
		failJob("open", err)
		return
	}
	src := f.Name()
	_ = f.Close()
	dir := filepath.Dir(src)
	// 空间预检：目标卷剩余空间需大于源文件体积并留 256MiB 余量。
	if _, free, _, capErr := capacity(dir); capErr == nil && free > 0 && a.Size > 0 && free < uint64(a.Size)+(256<<20) {
		failJob("space", errors.New("目标卷剩余空间不足，已取消转码"))
		return
	}
	stem := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	out := filepath.Join(dir, stem+".tgdl_"+preset+media.TranscodeExt(preset))
	if _, err := os.Lstat(out); err == nil {
		failJob("exists", errors.New("输出路径已存在，拒绝覆盖"))
		return
	}
	tmp, err := os.CreateTemp(dir, ".tgdl-transcode-*"+media.TranscodeExt(preset))
	if err != nil {
		failJob("temp", err)
		return
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpName)
	gen := s.w2cGenerator()
	report, err := gen.Transcode(ctx, src, tmpName, preset, s.w2cProber())
	if err != nil {
		failJob("transcode", err)
		return
	}
	if err := os.Rename(tmpName, out); err != nil {
		failJob("publish", err)
		return
	}
	_ = config.EnsureSharedFile(out)
	info, err := os.Lstat(out)
	if err != nil || !info.Mode().IsRegular() {
		failJob("verify", errors.New("转码产物不可读"))
		return
	}
	sha, err := w2cHashFile(out, info.Size())
	if err != nil {
		failJob("hash", err)
		return
	}
	identity, idErr := store.IdentifyFile(out)
	root := w2cAssetRoot(s, a)
	rel := out
	if root != "" {
		if r, relErr := filepath.Rel(root, out); relErr == nil {
			rel = filepath.ToSlash(r)
		}
	}
	output := store.Asset{
		AccountID: a.AccountID, SourceID: a.SourceID, PeerKey: a.PeerKey, MsgID: a.MsgID,
		Kind: "derivative", RootID: root, RelativePath: rel, FinalPath: out,
		Caption: a.Caption, Size: info.Size(), SHA256: sha, State: "healthy",
	}
	if idErr == nil {
		output.Device, output.Inode, output.MtimeNS = identity.Device, identity.Inode, identity.MtimeNS
	}
	meta, _ := json.Marshal(M{"preset": preset, "report": report, "source_asset_id": a.ID, "source_version": a.FileVersion})
	if err := s.db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.UpsertAsset(&output); err != nil {
			return err
		}
		d, err := tx.AssetDerivativeByID(derivativeID)
		if err != nil {
			return err
		}
		d.Status, d.RelativePath, d.OutputAssetID, d.MetadataJSON = "ready", rel, output.ID, string(meta)
		return tx.SaveAssetDerivative(&d)
	}); err != nil {
		_ = os.Remove(out)
		failJob("index", err)
		return
	}
	_ = s.db.CompleteJob(ctx, jobID, M{"derivative_id": derivativeID, "output_asset_id": output.ID, "output_path": out, "report": report})
}

func (s *Server) w2cListTranscodes(w http.ResponseWriter, r *http.Request) {
	items, err := s.db.Transcodes(s.extAccountID(), 100)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if items == nil {
		items = []store.TranscodeView{}
	}
	respond(w, M{"items": items}, nil)
}

// ---------- #36 字幕自动关联 ----------

// w2cSubtitleRank 按回复、同组、规范化文件名/季集给候选打分。
func w2cSubtitleRank(a store.Asset, t store.Task, c store.SubtitleCandidate) (int, string) {
	if c.ReplyTo > 0 && c.ReplyTo == a.MsgID {
		return 100, "reply_to"
	}
	if c.GroupedID > 0 && t.GroupedID > 0 && c.GroupedID == t.GroupedID {
		return 80, "grouped_id"
	}
	videoStem := w2cNormStem(strings.TrimSuffix(filepath.Base(a.FinalPath), filepath.Ext(a.FinalPath)))
	candStem := w2cNormStem(c.Stem)
	if candStem != "" && videoStem != "" {
		if candStem == videoStem {
			return 60, "stem"
		}
		if strings.Contains(videoStem, candStem) || strings.Contains(candStem, videoStem) {
			return 40, "stem_partial"
		}
	}
	if t.EpisodeNum > 0 && c.MsgID > 0 {
		diff := c.MsgID - a.MsgID
		if diff < 0 {
			diff = -diff
		}
		if diff <= 3 {
			return 20, "nearby"
		}
	}
	return 0, ""
}

// w2cNormStem 规范化文件名词干：小写、分隔符归一、压缩空白。
func w2cNormStem(stem string) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range strings.ToLower(stem) {
		if r == '.' || r == '_' || r == '-' || r == ' ' || r == '[' || r == ']' || r == '(' || r == ')' {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			lastSpace = true
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// w2cDiscoverCompanionSubtitles 扫描视频同目录下的有效 UTF-8 伴生字幕文件，自动过滤伪装二进制文件。
func (s *Server) w2cDiscoverCompanionSubtitles(a store.Asset) []store.SubtitleCandidate {
	if a.State == "trashed" || strings.TrimSpace(a.FinalPath) == "" || drive.IsRemote(a.FinalPath) {
		return nil
	}
	videoReal, err := config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots)
	if err != nil || videoReal != filepath.Clean(a.FinalPath) {
		return nil
	}
	dir := filepath.Dir(videoReal)
	videoBase := filepath.Base(videoReal)
	videoStem := strings.TrimSuffix(videoBase, filepath.Ext(videoBase))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []store.SubtitleCandidate
	for idx, ent := range entries {
		if !ent.Type().IsRegular() || ent.Name() == videoBase {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(ent.Name()), "."))
		switch ext {
		case "srt", "vtt", "ass", "ssa", "sub":
		default:
			continue
		}
		nameNoExt := strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
		lang := ""
		if nameNoExt == videoStem {
			lang = "und"
		} else if strings.HasPrefix(nameNoExt, videoStem+".") {
			suffix := strings.TrimPrefix(nameNoExt, videoStem+".")
			if !w2cValidSubtitleLang(suffix) {
				continue
			}
			lang = suffix
		} else {
			continue
		}
		candPath := filepath.Join(dir, ent.Name())
		candReal, err := config.ValidateAllowedPath(candPath, s.cfg.AllowedRoots)
		if err != nil || candReal != filepath.Clean(candPath) {
			continue
		}
		if err := w2cValidSubtitleText(candReal); err != nil {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		out = append(out, store.SubtitleCandidate{
			ID: int64(1000000 + idx + 1), AccountID: a.AccountID, SourceID: a.SourceID,
			PeerKey: a.PeerKey, FileName: ent.Name(), Stem: videoStem, Ext: ext,
			Lang: lang, Size: info.Size(), PairedAssetID: a.ID, MatchBasis: "companion",
			LocalPath: candReal,
		})
	}
	return out
}

// w2cSRTToVTT 校验字幕文本安全性后将 SRT/VTT 统一转换为 WebVTT 输出。
func w2cSRTToVTT(path string) (string, error) {
	if err := w2cValidSubtitleText(path); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := strings.TrimPrefix(string(raw), "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "WEBVTT") {
		return trimmed + "\n", nil
	}
	lines := strings.Split(text, "\n")
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, line := range lines {
		if strings.Contains(line, "-->") {
			left, right, ok := strings.Cut(line, "-->")
			if ok {
				line = w2cConvertSRTTimestamp(strings.TrimSpace(left)) + " --> " + w2cConvertSRTTimestamp(strings.TrimSpace(right))
			}
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func w2cConvertSRTTimestamp(part string) string {
	token, rest, hasRest := strings.Cut(part, " ")
	if strings.Count(token, ":") >= 1 && strings.Contains(token, ",") {
		token = strings.Replace(token, ",", ".", 1)
	}
	if hasRest {
		return token + " " + rest
	}
	return token
}

func (s *Server) w2cSubtitleCandidates(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	cands, err := s.db.SubtitleCandidatesFor(a.AccountID, a.PeerKey)
	if err != nil {
		fail(w, 400, err)
		return
	}
	t, _ := s.db.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID)
	type view struct {
		store.SubtitleCandidate
		Score    int    `json:"score"`
		Basis    string `json:"basis"`
		Attached bool   `json:"attached"`
	}
	items := []view{}
	seenPaths := map[string]bool{}
	for _, c := range cands {
		if c.PairedAssetID != 0 && c.PairedAssetID != a.ID {
			continue
		}
		if c.LocalPath != "" {
			if err := w2cValidSubtitleText(c.LocalPath); err != nil {
				continue
			}
			seenPaths[filepath.Clean(c.LocalPath)] = true
		}
		score, basis := w2cSubtitleRank(a, t, c)
		items = append(items, view{SubtitleCandidate: c, Score: score, Basis: basis, Attached: c.PairedAssetID == a.ID})
	}
	for _, comp := range s.w2cDiscoverCompanionSubtitles(a) {
		if seenPaths[filepath.Clean(comp.LocalPath)] {
			continue
		}
		seenPaths[filepath.Clean(comp.LocalPath)] = true
		items = append(items, view{SubtitleCandidate: comp, Score: 100, Basis: "companion", Attached: true})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Score != items[j].Score {
			return items[i].Score > items[j].Score
		}
		return items[i].MsgID < items[j].MsgID
	})
	if strings.EqualFold(r.URL.Query().Get("format"), "vtt") {
		targetPath := ""
		if fileParam := strings.TrimSpace(r.URL.Query().Get("file")); fileParam != "" {
			if filepath.Base(fileParam) != fileParam || drive.IsRemote(a.FinalPath) {
				fail(w, 400, errors.New("字幕文件名无效"))
				return
			}
			videoReal, err := config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots)
			if err != nil || videoReal != filepath.Clean(a.FinalPath) {
				fail(w, 404, errors.New("视频文件不可用"))
				return
			}
			cand := filepath.Join(filepath.Dir(videoReal), fileParam)
			candReal, err := config.ValidateAllowedPath(cand, s.cfg.AllowedRoots)
			if err != nil || candReal != filepath.Clean(cand) {
				fail(w, 400, errors.New("字幕路径不可用"))
				return
			}
			targetPath = candReal
		} else if subIDRaw := strings.TrimSpace(r.URL.Query().Get("sub_id")); subIDRaw != "" {
			subID, err := strconv.ParseInt(subIDRaw, 10, 64)
			if err != nil {
				fail(w, 400, errors.New("字幕编号无效"))
				return
			}
			for _, it := range items {
				if it.ID == subID && it.LocalPath != "" {
					targetPath = it.LocalPath
					break
				}
			}
			if targetPath == "" {
				fail(w, 404, errors.New("未找到指定的本地字幕"))
				return
			}
		} else {
			for _, it := range items {
				if it.LocalPath != "" {
					targetPath = it.LocalPath
					break
				}
			}
			if targetPath == "" {
				fail(w, 404, errors.New("未找到可转换的本地字幕"))
				return
			}
		}
		vtt, err := w2cSRTToVTT(targetPath)
		if err != nil {
			fail(w, 400, err)
			return
		}
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, vtt)
		return
	}
	respond(w, M{"items": items}, nil)
}

// w2cValidSubtitleText 拒绝伪装成字幕的二进制或可执行文件。
func w2cValidSubtitleText(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("字幕不是常规文件")
	}
	if info.Size() <= 0 || info.Size() > 8<<20 {
		return errors.New("字幕文件大小超出限制")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return err
	}
	buf = buf[:n]
	if len(buf) >= 2 && (buf[0] == 'M' && buf[1] == 'Z') {
		return errors.New("字幕文件是伪装的可执行文件")
	}
	if len(buf) >= 4 && buf[0] == 0x7f && buf[1] == 'E' && buf[2] == 'L' && buf[3] == 'F' {
		return errors.New("字幕文件是伪装的二进制程序")
	}
	if bytes.IndexByte(buf, 0) >= 0 {
		return errors.New("字幕文件包含二进制内容")
	}
	if !utf8.Valid(buf) {
		// 允许常见带 BOM 的 UTF-16 字幕之外的编码需转换，首版仅接受 UTF-8/ASCII 文本。
		return errors.New("字幕不是有效的 UTF-8 文本")
	}
	return nil
}

func w2cValidSubtitleLang(lang string) bool {
	if lang == "" {
		return true
	}
	if len(lang) > 35 {
		return false
	}
	for _, r := range lang {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func (s *Server) w2cPairSubtitle(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	if a.State != "healthy" || drive.IsRemote(a.FinalPath) {
		fail(w, 400, errors.New("仅支持健康的本地资产"))
		return
	}
	var body struct {
		CandidateID int64  `json:"candidate_id"`
		Lang        string `json:"lang"`
	}
	if err := decode(r, &body); err != nil {
		fail(w, 400, err)
		return
	}
	if body.CandidateID < 1 {
		fail(w, 400, errors.New("缺少候选编号"))
		return
	}
	if !w2cValidSubtitleLang(body.Lang) {
		fail(w, 400, errors.New("语言标签无效"))
		return
	}
	c, err := s.db.SubtitleCandidate(body.CandidateID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && c.AccountID != a.AccountID {
		fail(w, 404, errors.New("字幕候选不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	if c.PairedAssetID != 0 && c.PairedAssetID != a.ID {
		fail(w, 409, errors.New("候选已配对到其他资产"))
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(c.Ext, "."))
	switch ext {
	case "srt", "ass", "ssa", "vtt", "sub":
	default:
		fail(w, 400, errors.New("字幕格式仅支持 srt、ass、ssa、vtt 或 sub"))
		return
	}
	if strings.TrimSpace(c.LocalPath) == "" {
		fail(w, 409, errors.New("候选尚未下载到本地，暂只支持展示"))
		return
	}
	srcReal, err := config.ValidateAllowedPath(c.LocalPath, s.cfg.AllowedRoots)
	if err != nil || srcReal != filepath.Clean(c.LocalPath) {
		fail(w, 400, errors.New("字幕源路径不可用"))
		return
	}
	if err := w2cValidSubtitleText(srcReal); err != nil {
		fail(w, 400, err)
		return
	}
	videoReal, err := config.ValidateAllowedPath(a.FinalPath, s.cfg.AllowedRoots)
	if err != nil || videoReal != filepath.Clean(a.FinalPath) {
		fail(w, 400, errors.New("视频路径不可用"))
		return
	}
	lang := body.Lang
	if lang == "" {
		lang = c.Lang
	}
	if lang == "" {
		lang = "und"
	}
	if !w2cValidSubtitleLang(lang) {
		fail(w, 400, errors.New("语言标签无效"))
		return
	}
	stem := strings.TrimSuffix(videoReal, filepath.Ext(videoReal))
	dst := stem + "." + lang + "." + ext
	if _, err := os.Lstat(dst); err == nil {
		fail(w, 409, errors.New("目标字幕已存在，禁止覆盖用户字幕"))
		return
	}
	if err := w2cCopyVerified(srcReal, dst, 0); err != nil {
		fail(w, 400, err)
		return
	}
	t, _ := s.db.TaskByMessage(a.AccountID, a.PeerKey, a.MsgID)
	_, basis := w2cSubtitleRank(a, t, c)
	if basis == "" {
		basis = "manual"
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.PairSubtitle(c.ID, a.ID, basis, dst)
	}); err != nil {
		_ = os.Remove(dst)
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true, "local_path": dst}, nil)
}

func (s *Server) w2cUnpairSubtitle(w http.ResponseWriter, r *http.Request) {
	a, ok := s.w2cOwnedAsset(w, r)
	if !ok {
		return
	}
	subID, err := strconv.ParseInt(r.PathValue("subId"), 10, 64)
	if err != nil || subID < 1 {
		fail(w, 400, errors.New("字幕编号无效"))
		return
	}
	c, err := s.db.SubtitleCandidate(subID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (c.AccountID != a.AccountID || c.PairedAssetID != a.ID) {
		fail(w, 404, errors.New("配对字幕不存在"))
		return
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	if err := s.db.Write(r.Context(), func(tx *store.Tx) error {
		return tx.UnpairSubtitle(c.ID, a.ID)
	}); err != nil {
		fail(w, 400, err)
		return
	}
	respond(w, M{"ok": true}, nil)
}
