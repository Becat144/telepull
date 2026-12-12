package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

// 验收清单只包含显式指定、已核对身份的消息，使用固定文件名，避免落盘聊天正文。
func prepareBatch(ctx context.Context, a engine.TelegramEngine, dir string, samples []string) (engine.DownloadBatchRequest, error) {
	req := engine.DownloadBatchRequest{Dir: dir, Limit: 2, Threads: 2}
	if len(samples) == 0 || len(samples) > 4 {
		return req, errors.New("请指定一至四条下载样本")
	}
	seen := map[int64]bool{}
	var total int64
	for i, s := range samples {
		peer, value, _ := strings.Cut(s, "/")
		_, raw, err := engine.ParsePeerKey(peer)
		id, e := strconv.ParseInt(value, 10, 32)
		if err != nil || e != nil || id <= 0 || seen[raw] {
			return req, errors.New("下载样本格式无效或对话数字 ID 重复")
		}
		seen[raw] = true
		export, err := a.ExportMessages(ctx, "control", engine.ExportRequest{PeerKey: peer, FromID: id, ToID: id})
		if err != nil {
			return req, err
		}
		if export.DialogID != raw || len(export.Messages) != 1 || export.Messages[0].MsgID != id {
			return req, errors.New("下载样本身份不符或消息已删除")
		}
		m := export.Messages[0]
		if !m.Video || m.Size <= 0 || m.Size > 128<<20-total || m.FileUniqueID() == "" {
			return req, errors.New("下载样本需为可识别的视频，合计不超过 128 MiB")
		}
		total += m.Size
		path := filepath.Join(dir, fmt.Sprintf("sample-%d.json", i))
		body := fmt.Sprintf(`{"id":%d,"messages":[{"id":%d,"type":"message","file":"sample.mp4"}]}`, raw, id)
		if err = os.WriteFile(path, []byte(body), 0600); err != nil {
			return req, err
		}
		req.ManifestFiles = append(req.ManifestFiles, path)
		task := store.Task{ID: int64(i + 1), MsgID: id, PeerKey: peer, FileSize: m.Size, TGFileUniqueID: m.FileUniqueID()}
		req.Items = append(req.Items, engine.DownloadItem{Task: task, Path: filepath.Join(dir, fmt.Sprintf("%d_%d", raw, id))})
	}
	return req, nil
}

func (r *verifyReport) probeBatch(ctx context.Context, a engine.TelegramEngine, req engine.DownloadBatchRequest) {
	var samples, largest, allocated int64
	result, err := a.DownloadBatch(ctx, "control", req, func(p engine.TaskProgress) {
		if p.TaskID <= 0 || p.TaskID > int64(len(req.Items)) {
			return
		}
		path := req.Items[p.TaskID-1].Path + ".tmp"
		if info, e := os.Lstat(path); e == nil {
			samples++
			largest = max(largest, info.Size())
			allocated = max(allocated, p.Bytes)
		}
	})
	completed := map[int64]bool{}
	for _, id := range result.CompletedTaskIDs {
		completed[id] = true
	}
	good, left := 0, 0
	var proof []string
	for _, item := range req.Items {
		if _, e := os.Lstat(item.Path + ".tmp"); !os.IsNotExist(e) {
			left++
			continue
		}
		if !completed[item.Task.ID] || result.TaskErrors[item.Task.ID] != nil {
			continue
		}
		info, e := os.Lstat(item.Path)
		if e != nil || !info.Mode().IsRegular() || info.Size() != item.Task.FileSize {
			continue
		}
		f, e := os.Open(item.Path)
		if e != nil {
			continue
		}
		h := sha256.New()
		n, e := io.Copy(h, f)
		f.Close()
		if e == nil && n == item.Task.FileSize {
			good++
			proof = append(proof, fmt.Sprintf("#%d %d 字节 SHA256 %x", item.Task.ID, n, h.Sum(nil)))
		}
	}
	if err == nil && good != len(req.Items) {
		err = errors.New("缺少逐项完成证据或产物校验失败")
	}
	r.record(2, fmt.Sprintf("tdl dl 清单 %d，独立完成产物 %d", len(req.ManifestFiles), good), err)
	r.record(4, fmt.Sprintf("临时文件采样 %d 次，最大逻辑长度 %d，最大进度字节 %d，残留 %d", samples, largest, allocated, left), nil)
	r.record(12, fmt.Sprintf("完成 %d，失败 %d。%s", good, len(req.Items)-good, strings.Join(proof, "，")), err)
}
