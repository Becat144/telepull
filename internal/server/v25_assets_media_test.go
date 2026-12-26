package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

type v25AMSubtitleItem struct {
	ID         int64  `json:"id"`
	FileName   string `json:"file_name"`
	Stem       string `json:"stem"`
	Lang       string `json:"lang"`
	Ext        string `json:"ext"`
	MatchBasis string `json:"match_basis"`
	LocalPath  string `json:"local_path"`
	Attached   bool   `json:"attached"`
	Score      int    `json:"score"`
	Basis      string `json:"basis"`
}

type v25AMSubtitleCandidates struct {
	Items []v25AMSubtitleItem `json:"items"`
}

type v25AMDupCard struct {
	ID        int64  `json:"id"`
	Protected bool   `json:"protected"`
	Size      int64  `json:"size"`
	Width     int64  `json:"width"`
	Height    int64  `json:"height"`
	Codec     string `json:"codec"`
}

type v25AMDupGroup struct {
	ID                 string         `json:"id"`
	Kind               string         `json:"kind"`
	Assets             []v25AMDupCard `json:"assets"`
	PreferredAssetID   int64          `json:"preferred_asset_id"`
	RecommendedAssetID int64          `json:"recommended_asset_id"`
	Explanation        string         `json:"explanation"`
	LogicalBytes       int64          `json:"logical_bytes"`
	PhysicalBytes      int64          `json:"physical_bytes"`
	ReclaimableBytes   int64          `json:"reclaimable_bytes"`
	ProtectedCount     int            `json:"protected_count"`
}

type v25AMDupResponse struct {
	Items   []v25AMDupGroup `json:"items"`
	Summary struct {
		LogicalBytes     int64 `json:"logical_bytes"`
		PhysicalBytes    int64 `json:"physical_bytes"`
		ReclaimableBytes int64 `json:"reclaimable_bytes"`
	} `json:"summary"`
}

// v25AMDecodeJSON 将接口原始响应解析为指定结构，失败时立即终止测试。
func v25AMDecodeJSON[T any](t *testing.T, raw string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("解析 JSON 响应失败: %v，响应=%s", err, raw)
	}
	return out
}

// v25AMRawDo 发送原始 HTTP 请求并返回响应与正文，供流媒体与字幕断言使用。
func v25AMRawDo(t *testing.T, client *http.Client, method, target string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatalf("构造请求 %s %s 失败: %v", method, target, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s 请求失败: %v", method, target, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s 读取响应失败: %v", method, target, err)
	}
	return res, body
}

func v25AMRoot(t *testing.T, f *fixture) string {
	t.Helper()
	root := f.cfg.AllowedRoots[0]
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("创建授权根目录失败: %v", err)
	}
	real, err := config.ValidateAllowedPath(root, f.cfg.AllowedRoots)
	if err != nil {
		t.Fatalf("授权根目录不可用: %v", err)
	}
	return real
}

func v25AMRegisterAsset(t *testing.T, f *fixture, root, rel, caption string, accountID, sourceID int64, peerKey string, msgID int64) (store.Asset, string) {
	t.Helper()
	path := filepath.Join(root, rel)
	real, err := config.ValidateAllowedPath(path, f.cfg.AllowedRoots)
	if err != nil {
		t.Fatalf("资产路径不在授权目录内 %s: %v", path, err)
	}
	info, err := os.Lstat(real)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("资产文件不是常规文件 %s: %v", real, err)
	}
	raw, err := os.ReadFile(real)
	if err != nil {
		t.Fatalf("读取资产内容失败 %s: %v", real, err)
	}
	sum := sha256.Sum256(raw)
	identity, err := store.IdentifyFile(real)
	if err != nil {
		t.Fatalf("识别文件身份失败 %s: %v", real, err)
	}
	asset := store.Asset{
		AccountID: accountID, SourceID: sourceID, PeerKey: peerKey, MsgID: msgID,
		Kind: "telegram", RootID: root, RelativePath: rel, FinalPath: real, Caption: caption,
		Device: identity.Device, Inode: identity.Inode, MtimeNS: identity.MtimeNS,
		Size: info.Size(), SHA256: hex.EncodeToString(sum[:]), State: "healthy",
	}
	if err := f.db.UpsertAsset(context.Background(), &asset); err != nil {
		t.Fatalf("写入资产失败: %v", err)
	}
	got, err := f.db.GetAsset(asset.ID)
	if err != nil {
		t.Fatalf("回读资产失败: %v", err)
	}
	return got, real
}

func v25AMWriteAsset(t *testing.T, f *fixture, root, rel string, content []byte, caption string, accountID, sourceID int64, peerKey string, msgID int64) (store.Asset, string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建资产目录失败: %v", err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("写入资产文件失败: %v", err)
	}
	return v25AMRegisterAsset(t, f, root, rel, caption, accountID, sourceID, peerKey, msgID)
}

func v25AMSeedProbe(t *testing.T, f *fixture, asset store.Asset, width, height int64, codec string, bitRate int64) {
	t.Helper()
	probe := store.MediaProbe{
		AssetID: asset.ID, FileVersion: asset.FileVersion, ProbeVersion: 1,
		Format: "matroska", VideoCodec: codec,
		AudioCodecsJSON: `["aac"]`, SubtitleStreamsJSON: `[]`, StreamsJSON: `[]`,
		Width: width, Height: height, FPS: "24/1",
		DurationMS: 3600000, BitRate: bitRate, Status: "ok",
	}
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		return tx.SaveMediaProbe(probe)
	}); err != nil {
		t.Fatalf("写入媒体探测失败: %v", err)
	}
}

// TestV25AssetsMedia_LibraryStreamSubtitlesAndCodecDecision 覆盖 #25、#31-#36 的资产库、
// Range 流媒体、字幕关联与 VTT 输出，以及编码复核任务决策。
func TestV25AssetsMedia_LibraryStreamSubtitlesAndCodecDecision(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	f.mu.Lock()
	f.stopWorkers()
	f.mu.Unlock()

	accountID := f.extAccountID()
	if accountID <= 0 {
		t.Fatalf("测试账号编号无效: %d", accountID)
	}
	root := v25AMRoot(t, f)

	var src store.Source
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		src = store.Source{
			AccountID: accountID, PeerKey: "channel:700", PeerType: "channel",
			RawPeerID: 700, TDLChatArg: "700", Title: "资产媒体测试频道",
			Enabled: true, PollIntervalSec: 300, TargetDir: root,
			MediaMode: "flat", FilterRulesJSON: "{}",
		}
		return tx.SaveSource(&src)
	}); err != nil {
		t.Fatalf("创建测试来源失败: %v", err)
	}

	videoBytes := make([]byte, 4096)
	for i := range videoBytes {
		videoBytes[i] = byte((i*31 + 7) % 251)
	}
	asset, videoPath := v25AMWriteAsset(t, f, root, "galaxy.mp4", videoBytes, "银河系漫游指南 4K", accountID, src.ID, src.PeerKey, 7001)
	if asset.Size != int64(len(videoBytes)) || asset.FileVersion < 1 {
		t.Fatalf("资产入库结果异常: %+v", asset)
	}

	// #32/#33 资产列表、详情、收藏/保护/标签/备注与筛选
	list := f.reqJSON("GET", "assets", nil, 200)
	if list["total"] != float64(1) {
		t.Fatalf("期望资产列表 1 条，实际: %+v", list)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("资产列表条目数异常: %+v", list)
	}
	first, _ := items[0].(M)
	if first == nil || int64(first["id"].(float64)) != asset.ID || first["file_name"] != "galaxy.mp4" {
		t.Fatalf("资产列表条目不符合预期: %+v", first)
	}

	detail := f.reqJSON("GET", fmt.Sprintf("assets/%d", asset.ID), nil, 200)
	if detail["id"] != float64(asset.ID) || detail["size"] != float64(len(videoBytes)) || detail["file_name"] != "galaxy.mp4" {
		t.Fatalf("资产详情字段异常: %+v", detail)
	}

	f.reqJSON("PATCH", fmt.Sprintf("assets/%d", asset.ID), M{}, 400)
	patched := f.reqJSON("PATCH", fmt.Sprintf("assets/%d", asset.ID), M{
		"favorite": true, "protected": true,
		"tags": []any{"4K", " 收藏级 ", "4K", ""}, "note": "  首刷收藏  ",
	}, 200)
	if patched["favorite"] != true || patched["protected"] != true || patched["note"] != "首刷收藏" {
		t.Fatalf("资产标记更新异常: %+v", patched)
	}
	patchedTags, _ := patched["tags"].([]any)
	if len(patchedTags) != 2 || patchedTags[0] != "4K" || patchedTags[1] != "收藏级" {
		t.Fatalf("标签清洗结果异常: %+v", patched["tags"])
	}

	noteOnly := f.reqJSON("PATCH", fmt.Sprintf("assets/%d", asset.ID), M{"note": "更新备注"}, 200)
	if noteOnly["note"] != "更新备注" || noteOnly["favorite"] != true || noteOnly["protected"] != true {
		t.Fatalf("仅更新备注不应丢失其他标记: %+v", noteOnly)
	}
	noteTags, _ := noteOnly["tags"].([]any)
	if len(noteTags) != 2 || noteTags[1] != "收藏级" {
		t.Fatalf("仅更新备注不应丢失标签: %+v", noteOnly["tags"])
	}

	checkTotal := func(query string, want float64) {
		t.Helper()
		got := f.reqJSON("GET", "assets?"+query, nil, 200)
		if got["total"] != want {
			t.Fatalf("资产筛选 %s 期望 %v 条，实际: %+v", query, want, got)
		}
	}
	checkTotal("favorite=true", 1)
	checkTotal("favorite=false", 0)
	checkTotal("q=galaxy", 1)
	checkTotal("q="+url.QueryEscape("收藏级"), 1)
	checkTotal("q="+url.QueryEscape("更新备注"), 1)
	checkTotal("tag="+url.QueryEscape("收藏级"), 1)
	checkTotal("q="+url.QueryEscape("不存在"), 0)
	f.reqJSON("GET", "assets?favorite=maybe", nil, 400)

	// #31 在线流媒体：未登录 401、Range 206、越界 416、跨账号 404
	noAuth := &http.Client{Timeout: 5 * time.Second}
	streamURL := f.base + fmt.Sprintf("/api/assets/%d/stream", asset.ID)
	res, _ := v25AMRawDo(t, noAuth, "GET", streamURL, nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录访问播放接口应返回 401，实际 %d", res.StatusCode)
	}

	res, headBody := v25AMRawDo(t, f.client, "GET", streamURL, map[string]string{"Range": "bytes=0-99"})
	if res.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range 请求应返回 206，实际 %d，正文=%s", res.StatusCode, headBody)
	}
	if res.Header.Get("Accept-Ranges") != "bytes" || res.Header.Get("Content-Range") != "bytes 0-99/4096" {
		t.Fatalf("Range 响应头异常: %+v", res.Header)
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "video/mp4") {
		t.Fatalf("视频 Content-Type 异常: %q", ct)
	}
	if !bytes.Equal(headBody, videoBytes[:100]) {
		t.Fatalf("Range 响应内容与源文件不一致")
	}

	res, _ = v25AMRawDo(t, f.client, "GET", streamURL, map[string]string{"Range": "bytes=99999-100000"})
	if res.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range 应返回 416，实际 %d", res.StatusCode)
	}
	if got := res.Header.Get("Content-Range"); got != "bytes */4096" {
		t.Fatalf("416 Content-Range 异常: %q", got)
	}

	intruder, _ := v25AMWriteAsset(t, f, root, "intruder.mp4", videoBytes, "其他账号资产", 99999, 0, "", 0)
	foreignURL := f.base + fmt.Sprintf("/api/assets/%d/stream", intruder.ID)
	res, _ = v25AMRawDo(t, f.client, "GET", foreignURL, nil)
	if res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusForbidden {
		t.Fatalf("跨账号资产播放应拒绝，实际 %d", res.StatusCode)
	}
	f.reqJSON("GET", fmt.Sprintf("assets/%d", intruder.ID), nil, 404)
	if got := f.reqJSON("GET", "assets", nil, 200); got["total"] != float64(1) {
		t.Fatalf("跨账号资产不应出现在当前账号列表: %+v", got)
	}

	// #36 字幕自动关联：有效 UTF-8 伴生字幕可列出并转 VTT，伪装二进制字幕被拒绝
	subPath := filepath.Join(filepath.Dir(videoPath), "galaxy.zh.srt")
	srt := "1\n00:00:01,000 --> 00:00:03,500\n你好，银河系\n\n2\n00:01:02,250 --> 00:01:05,000\n第二句\n"
	if err := os.WriteFile(subPath, []byte(srt), 0o644); err != nil {
		t.Fatalf("写入中文字幕失败: %v", err)
	}
	badSubPath := filepath.Join(filepath.Dir(videoPath), "galaxy.bad.srt")
	if err := os.WriteFile(badSubPath, []byte("1\n00:00:01,000 --> 00:00:02,000\n\x00\x01\x02binary\n"), 0o644); err != nil {
		t.Fatalf("写入伪装二进制字幕失败: %v", err)
	}

	candsRaw := f.request("GET", fmt.Sprintf("assets/%d/subtitle-candidates", asset.ID), "", 200)
	if strings.Contains(candsRaw, "galaxy.bad.srt") {
		t.Fatalf("伪装二进制字幕不应出现在候选列表: %s", candsRaw)
	}
	cands := v25AMDecodeJSON[v25AMSubtitleCandidates](t, candsRaw)
	if len(cands.Items) != 1 {
		t.Fatalf("期望仅识别 1 个有效伴生字幕，实际: %+v", cands.Items)
	}
	sub := cands.Items[0]
	if sub.FileName != "galaxy.zh.srt" || sub.Lang != "zh" || sub.Ext != "srt" || sub.MatchBasis != "companion" || !sub.Attached || sub.LocalPath == "" {
		t.Fatalf("伴生字幕候选字段异常: %+v", sub)
	}

	subDetail := f.reqJSON("GET", fmt.Sprintf("assets/%d", asset.ID), nil, 200)
	detailSubs, _ := subDetail["subtitles"].([]any)
	if len(detailSubs) != 1 {
		t.Fatalf("资产详情应附带 1 个有效字幕，实际: %+v", subDetail["subtitles"])
	}

	vttURL := f.base + fmt.Sprintf("/api/assets/%d/subtitle-candidates?format=vtt&sub_id=%d", asset.ID, sub.ID)
	res, vttBody := v25AMRawDo(t, f.client, "GET", vttURL, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("字幕转 VTT 失败: %d %s", res.StatusCode, vttBody)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/vtt") {
		t.Fatalf("VTT Content-Type 异常: %q", ct)
	}
	vtt := string(vttBody)
	for _, needle := range []string{"WEBVTT", "00:00:01.000 --> 00:00:03.500", "00:01:02.250 --> 00:01:05.000", "你好，银河系"} {
		if !strings.Contains(vtt, needle) {
			t.Fatalf("VTT 输出缺少 %q: %s", needle, vtt)
		}
	}
	if strings.Contains(vtt, "00:00:01,000") {
		t.Fatalf("VTT 时间戳仍为逗号格式: %s", vtt)
	}

	vttByFileURL := f.base + fmt.Sprintf("/api/assets/%d/subtitle-candidates?format=vtt&file=galaxy.zh.srt", asset.ID)
	res, vttBody = v25AMRawDo(t, f.client, "GET", vttByFileURL, nil)
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(string(vttBody), "WEBVTT") {
		t.Fatalf("按文件名转换字幕失败: %d %s", res.StatusCode, vttBody)
	}

	badVTTURL := f.base + fmt.Sprintf("/api/assets/%d/subtitle-candidates?format=vtt&file=galaxy.bad.srt", asset.ID)
	res, _ = v25AMRawDo(t, f.client, "GET", badVTTURL, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("伪装二进制字幕应返回 400，实际 %d", res.StatusCode)
	}

	traversalURL := f.base + fmt.Sprintf("/api/assets/%d/subtitle-candidates?format=vtt&file=%s", asset.ID, url.QueryEscape("../galaxy.zh.srt"))
	res, _ = v25AMRawDo(t, f.client, "GET", traversalURL, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("字幕路径穿越应返回 400，实际 %d", res.StatusCode)
	}

	// #25 编码复核决策：delete 取消任务，publish 恢复任务并保留发布决定
	var discardTaskID, publishTaskID int64
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		seed := func(msgID int64, name string) (int64, error) {
			id, err := tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: store.Task{
				AccountID: accountID, SourceID: src.ID, PeerKey: src.PeerKey, MsgID: msgID,
				FileName: name, FileSize: 2048, ResolvedTargetDir: root,
			}})
			if err != nil {
				return 0, err
			}
			current, err := tx.Task(id)
			if err != nil {
				return 0, err
			}
			if err := tx.Pause(current.Fence(), "codec_review"); err != nil {
				return 0, err
			}
			return id, nil
		}
		var err error
		if discardTaskID, err = seed(7101, "codec_discard.mkv"); err != nil {
			return err
		}
		if publishTaskID, err = seed(7102, "codec_publish.mkv"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("种子编码复核任务失败: %v", err)
	}

	paused, err := f.db.Task(discardTaskID)
	if err != nil || paused.Status != "paused" || paused.PauseReason != "codec_review" {
		t.Fatalf("任务未进入编码复核暂停状态: %+v (err=%v)", paused, err)
	}

	f.reqJSON("POST", fmt.Sprintf("tasks/%d/codec-decision", discardTaskID), M{"action": "bogus"}, 400)
	f.reqJSON("POST", "tasks/999999/codec-decision", M{"action": "publish"}, 404)

	discard := f.reqJSON("POST", fmt.Sprintf("tasks/%d/codec-decision", discardTaskID), M{"action": "delete"}, 200)
	if discard["ok"] != true || discard["action"] != "discard" {
		t.Fatalf("delete 决策响应异常: %+v", discard)
	}
	cancelled, err := f.db.Task(discardTaskID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("delete 后任务状态应为 cancelled: %+v (err=%v)", cancelled, err)
	}
	f.reqJSON("POST", fmt.Sprintf("tasks/%d/codec-decision", discardTaskID), M{"action": "publish"}, 409)

	publish := f.reqJSON("POST", fmt.Sprintf("tasks/%d/codec-decision", publishTaskID), M{"action": "publish"}, 200)
	if publish["ok"] != true || publish["action"] != "publish" {
		t.Fatalf("publish 决策响应异常: %+v", publish)
	}
	resumed, err := f.db.Task(publishTaskID)
	if err != nil || resumed.Status != "pending" {
		t.Fatalf("publish 后任务应恢复为 pending: %+v (err=%v)", resumed, err)
	}
	decision, err := f.db.Setting(fmt.Sprintf("codec_decision:%d", publishTaskID))
	if err != nil || decision.Value != "publish" {
		t.Fatalf("publish 决策未持久化: %+v (err=%v)", decision, err)
	}
}

// TestV25AssetsMedia_DedupPolicyAndDuplicatesInodeAccounting 覆盖 #21、#22、#23、#27 的
// 去重策略读写、精确重复与硬链接物理容量统计、高清推荐以及受保护资产清理幂等性。
func TestV25AssetsMedia_DedupPolicyAndDuplicatesInodeAccounting(t *testing.T) {
	f := newFixture(t, "development")
	f.setup()
	f.mu.Lock()
	f.stopWorkers()
	f.mu.Unlock()

	accountID := f.extAccountID()
	root := v25AMRoot(t, f)

	// #21 去重策略读写与非法值拦截
	policy := f.reqJSON("GET", "dedup/policy", nil, 200)
	if policy["mode"] != "notify_only" {
		t.Fatalf("默认去重策略应为 notify_only: %+v", policy)
	}
	saved := f.reqJSON("PUT", "dedup/policy", M{"mode": "hardlink", "cross_account_summary": true}, 200)
	if saved["mode"] != "hardlink" || saved["cross_account_summary"] != true {
		t.Fatalf("保存 hardlink 策略失败: %+v", saved)
	}
	if got := f.reqJSON("GET", "dedup/policy", nil, 200); got["mode"] != "hardlink" || got["cross_account_summary"] != true {
		t.Fatalf("读取 hardlink 策略不一致: %+v", got)
	}
	f.reqJSON("PUT", "dedup/policy", M{"mode": "unsupported"}, 400)
	if got := f.reqJSON("GET", "dedup/policy", nil, 200); got["mode"] != "hardlink" {
		t.Fatalf("非法策略不应覆盖已保存策略: %+v", got)
	}
	back := f.reqJSON("PUT", "dedup/policy", M{"mode": "notify_only"}, 200)
	if back["mode"] != "notify_only" || back["cross_account_summary"] != false {
		t.Fatalf("切回 notify_only 失败: %+v", back)
	}

	// 构造同内容的两份独立文件，并在支持时追加第三份硬链接副本
	content := make([]byte, 2048)
	for i := range content {
		content[i] = byte((i*17 + 3) % 251)
	}
	assetA, pathA := v25AMWriteAsset(t, f, root, filepath.Join("dedup", "movie_1080p_hevc.mkv"), content, "1080P HEVC", accountID, 0, "", 0)
	assetB, pathB := v25AMWriteAsset(t, f, root, filepath.Join("dedup", "movie_720p_h264.mp4"), content, "720P H264", accountID, 0, "", 0)
	v25AMSeedProbe(t, f, assetA, 1920, 1080, "hevc", 9000000)
	v25AMSeedProbe(t, f, assetB, 1280, 720, "h264", 4000000)
	if assetA.SHA256 == "" || assetA.SHA256 != assetB.SHA256 || assetA.Size != assetB.Size {
		t.Fatalf("种子文件摘要或大小不一致: A=%+v B=%+v", assetA, assetB)
	}

	var assetC store.Asset
	var pathC string
	hasC := false
	pathC = filepath.Join(filepath.Dir(pathB), "movie_720p_copy.mp4")
	if err := os.Link(pathB, pathC); err == nil {
		hasC = true
		assetC, pathC = v25AMRegisterAsset(t, f, root, filepath.Join("dedup", "movie_720p_copy.mp4"), "720P H264 副本", accountID, 0, "", 0)
		v25AMSeedProbe(t, f, assetC, 1280, 720, "h264", 4000000)
		if assetC.Device != assetB.Device || assetC.Inode != assetB.Inode {
			t.Fatalf("硬链接副本应共享设备与 inode: B=%+v C=%+v", assetB, assetC)
		}
	} else {
		t.Logf("当前文件系统不支持硬链接，跳过第三份副本断言: %v", err)
	}

	queryGroups := func() v25AMDupResponse {
		t.Helper()
		return v25AMDecodeJSON[v25AMDupResponse](t, f.request("GET", "duplicates/groups", "", 200))
	}
	findGroup := func(resp v25AMDupResponse, kind, id string) *v25AMDupGroup {
		t.Helper()
		for i := range resp.Items {
			g := &resp.Items[i]
			if g.Kind != kind {
				continue
			}
			if id == "" || g.ID == id {
				return g
			}
		}
		return nil
	}

	size := int64(len(content))
	members := 2
	if hasC {
		members = 3
	}
	exactID := fmt.Sprintf("exact:%d:%s", size, assetA.SHA256)

	resp := queryGroups()
	if resp.Summary.LogicalBytes != int64(members)*size || resp.Summary.PhysicalBytes != 2*size || resp.Summary.ReclaimableBytes != size {
		t.Fatalf("去重汇总容量统计异常: %+v，期望 logical=%d physical=%d reclaimable=%d",
			resp.Summary, int64(members)*size, 2*size, size)
	}
	exact := findGroup(resp, "exact", exactID)
	if exact == nil {
		t.Fatalf("未找到期望的精确重复分组 %s: %+v", exactID, resp.Items)
	}
	if len(exact.Assets) != members || exact.LogicalBytes != int64(members)*size ||
		exact.PhysicalBytes != 2*size || exact.ReclaimableBytes != size {
		t.Fatalf("精确重复分组统计异常: %+v", exact)
	}
	if exact.PreferredAssetID != assetA.ID || exact.RecommendedAssetID != assetA.ID {
		t.Fatalf("应推荐 1920x1080 HEVC 资产，实际 preferred=%d recommended=%d", exact.PreferredAssetID, exact.RecommendedAssetID)
	}
	if !strings.Contains(exact.Explanation, "1920") || !strings.Contains(exact.Explanation, "1080") {
		t.Fatalf("推荐说明缺少分辨率依据: %q", exact.Explanation)
	}
	if exact.ProtectedCount != 0 {
		t.Fatalf("未标记保护时 protected_count 应为 0: %+v", exact)
	}
	for _, card := range exact.Assets {
		switch card.ID {
		case assetA.ID:
			if card.Width != 1920 || card.Height != 1080 || card.Codec != "hevc" {
				t.Fatalf("1080P 资产卡片探测信息异常: %+v", card)
			}
		case assetB.ID:
			if card.Width != 1280 || card.Height != 720 || card.Codec != "h264" {
				t.Fatalf("720P 资产卡片探测信息异常: %+v", card)
			}
		}
	}
	if hasC {
		hardlinkID := fmt.Sprintf("hardlink:%d:%d", assetB.Device, assetB.Inode)
		hard := findGroup(resp, "hardlink", hardlinkID)
		if hard == nil {
			t.Fatalf("未找到硬链接分组 %s: %+v", hardlinkID, resp.Items)
		}
		if len(hard.Assets) != 2 || hard.LogicalBytes != 2*size || hard.PhysicalBytes != size || hard.ReclaimableBytes != 0 {
			t.Fatalf("硬链接分组容量统计异常: %+v", hard)
		}
	}

	// 标记推荐保留件为受保护，验证保护状态与回收配额联动
	f.reqJSON("PATCH", fmt.Sprintf("assets/%d", assetA.ID), M{"protected": true}, 200)
	respProtected := queryGroups()
	exactProtected := findGroup(respProtected, "exact", exactID)
	if exactProtected == nil || exactProtected.ProtectedCount != 1 || exactProtected.PreferredAssetID != assetA.ID || exactProtected.ReclaimableBytes != size {
		t.Fatalf("标记保护后分组统计异常: %+v", exactProtected)
	}
	for _, card := range exactProtected.Assets {
		if card.ID == assetA.ID && !card.Protected {
			t.Fatalf("资产 A 的 protected 标记未生效: %+v", card)
		}
	}

	targets := []int64{assetB.ID}
	if hasC {
		targets = append(targets, assetC.ID)
	}

	// 尝试回收受保护资产必须被拒绝
	protectedPlan := f.reqJSON("POST", "duplicates/plans", M{"actions": []any{M{
		"group_id": exactID, "action": "trash", "keep_asset_id": assetB.ID, "target_asset_ids": []int64{assetA.ID},
	}}}, 400)
	if msg, _ := protectedPlan["error"].(string); !strings.Contains(msg, "受保护") {
		t.Fatalf("回收受保护资产应明确报错，实际: %+v", protectedPlan)
	}

	planResp := f.reqJSON("POST", "duplicates/plans", M{"actions": []any{M{
		"group_id": exactID, "action": "trash", "keep_asset_id": assetA.ID, "target_asset_ids": targets,
	}}}, 200)
	planID, _ := planResp["plan_id"].(string)
	revision, _ := planResp["revision"].(float64)
	if planID == "" || revision <= 0 {
		t.Fatalf("重复清理计划响应异常: %+v", planResp)
	}
	if planResp["logical_bytes"] != float64(int64(len(targets))*size) {
		t.Fatalf("计划逻辑回收容量异常: %+v", planResp)
	}
	if planResp["immediate_free_bytes"] != float64(size) || planResp["eventual_free_bytes"] != float64(size) {
		t.Fatalf("计划物理释放容量应按 inode 去重计为一份: %+v", planResp)
	}
	planItems, _ := planResp["items"].([]any)
	if len(planItems) != len(targets) {
		t.Fatalf("计划条目数量异常: %+v", planResp["items"])
	}

	receiptBody := M{"request_id": "v25am-duplicate-cleanup-1", "revision": int64(revision)}
	receipt := f.reqJSON("POST", fmt.Sprintf("duplicates/plans/%s/commit", planID), receiptBody, 200)
	if receipt["processed"] != float64(len(targets)) || receipt["trashed"] != float64(len(targets)) ||
		receipt["hardlinked"] != float64(0) || receipt["ignored"] != float64(0) {
		t.Fatalf("清理提交回执异常: %+v", receipt)
	}
	if errs, _ := receipt["errors"].([]any); len(errs) != 0 {
		t.Fatalf("清理提交不应产生错误项: %+v", errs)
	}

	preserved, err := f.db.GetAsset(assetA.ID)
	if err != nil || preserved.State != "healthy" || !preserved.Protected {
		t.Fatalf("受保护资产应保持健康且受保护: %+v (err=%v)", preserved, err)
	}
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("受保护资产文件不应被移动: %v", err)
	}
	for _, id := range targets {
		trashed, err := f.db.GetAsset(id)
		if err != nil || trashed.State != "trashed" {
			t.Fatalf("冗余资产 %d 应已移入回收站: %+v (err=%v)", id, trashed, err)
		}
		if _, err := os.Stat(trashed.FinalPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("冗余资产 %d 原路径仍存在或 stat 异常: %v", id, err)
		}
	}
	trashDir := filepath.Join(root, ".tgdl_trash")
	trashEntries, err := os.ReadDir(trashDir)
	if err != nil {
		t.Fatalf("读取回收站目录失败: %v", err)
	}
	if len(trashEntries) != len(targets) {
		t.Fatalf("回收站应有 %d 份文件，实际 %d", len(targets), len(trashEntries))
	}

	replay := f.reqJSON("POST", fmt.Sprintf("duplicates/plans/%s/commit", planID), receiptBody, 200)
	if !reflect.DeepEqual(receipt, replay) {
		t.Fatalf("同请求号重放应返回相同回执: first=%+v replay=%+v", receipt, replay)
	}
	trashEntriesAfter, err := os.ReadDir(trashDir)
	if err != nil || len(trashEntriesAfter) != len(trashEntries) {
		t.Fatalf("幂等重放不应产生新的回收站文件: before=%d after=%d err=%v", len(trashEntries), len(trashEntriesAfter), err)
	}
	afterResp := queryGroups()
	if afterResp.Summary.LogicalBytes != size || afterResp.Summary.PhysicalBytes != size || afterResp.Summary.ReclaimableBytes != 0 {
		t.Fatalf("清理后汇总统计未收敛: %+v", afterResp.Summary)
	}
	if got := findGroup(afterResp, "exact", exactID); got != nil {
		t.Fatalf("清理后不应再出现重复分组: %+v", got)
	}
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("幂等重放后受保护资产仍应存在: %v", err)
	}
}
