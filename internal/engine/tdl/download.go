package tdl

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
)

// pflag 的 StringSlice 按 CSV 解析，目录名可含逗号。
func csvPath(path string) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write([]string{path})
	w.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

func (a *Adapter) batchArgs(req engine.DownloadBatchRequest) ([]string, error) {
	if req.Limit < 1 || req.Threads < 1 || len(req.Items) == 0 || len(req.ManifestFiles) == 0 {
		return nil, errors.New("下载批次参数不完整")
	}
	root := filepath.Join(a.cfg.PkgVar, "tmp")
	dir, err := config.ValidateAllowedPath(req.Dir, []string{root})
	if err != nil || dir == root || dir != filepath.Clean(req.Dir) {
		return nil, errors.New("批次目录必须位于应用临时目录")
	}
	peers := map[int64]string{}
	paths := map[string]bool{}
	for _, item := range req.Items {
		t := item.Task
		_, id, e := engine.ParsePeerKey(t.PeerKey)
		if e != nil || id > 1<<53-1 || t.MsgID <= 0 || t.ID <= 0 || t.FileSize <= 0 || peers[id] != "" && peers[id] != t.PeerKey || paths[item.Path] || item.Path != filepath.Join(dir, fmt.Sprintf("%d_%d", id, t.MsgID)) {
			return nil, errors.New("下载任务标识、路径或大小无效")
		}
		peers[id] = t.PeerKey
		paths[item.Path] = true
		for _, path := range []string{item.Path, item.Path + ".tmp"} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return nil, errors.New("拒绝复用已有的未验证产物")
			}
		}
	}
	args := []string{"dl", "-d", dir, "--template", "{{ .DialogID }}_{{ .MessageID }}", "-l", strconv.Itoa(req.Limit), "-t", strconv.Itoa(req.Threads)}
	if req.CanContinue {
		args = append(args, "--continue")
	} else {
		args = append(args, "--restart")
	}
	// 上游只信任清单内的数字 ID，必须确保实际下载集合恰好是已经校验的任务。
	for _, f := range req.ManifestFiles {
		info, e := os.Lstat(f)
		if e != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 || filepath.Dir(f) != dir {
			return nil, errors.New("下载清单文件无效")
		}
		var doc struct {
			ID       int64
			Messages []struct {
				ID         int64
				Type, File string
			}
		}
		b, e := os.ReadFile(f)
		if e != nil || json.Unmarshal(b, &doc) != nil || len(doc.Messages) == 0 || peers[doc.ID] == "" {
			return nil, errors.New("下载清单对话无效")
		}
		for _, m := range doc.Messages {
			path := filepath.Join(dir, fmt.Sprintf("%d_%d", doc.ID, m.ID))
			if !paths[path] || m.Type != "message" || m.File == "" {
				return nil, errors.New("下载清单与任务不匹配")
			}
			delete(paths, path)
		}
		args = append(args, "-f", csvPath(f))
	}
	if len(paths) != 0 {
		return nil, errors.New("下载清单缺少任务")
	}
	return args, nil
}

// dl -f 忽略对话类型，按频道、用户、普通群的顺序解析数字 ID。先在相同会话
// 用 -c 数字 ID 核对一条原始消息，收藏夹也必须走数字解析，防止与频道串号。
func (a *Adapter) checkDownloadPeers(ctx context.Context, ns string, items []engine.DownloadItem) error {
	rawProxy, release, err := a.acquireProxy(ctx)
	if err != nil {
		return err
	}
	defer release()
	return a.checkDownloadPeersWithProxy(ctx, ns, rawProxy, items)
}

func (a *Adapter) checkDownloadPeersWithProxy(ctx context.Context, ns, rawProxy string, items []engine.DownloadItem) error {
	checked := map[string]bool{}
	for _, item := range items {
		task := item.Task
		if checked[task.PeerKey] {
			continue
		}
		r, err := a.exportMessagesWithProxy(ctx, ns, rawProxy, engine.ExportRequest{PeerKey: task.PeerKey, FromID: task.MsgID, ToID: task.MsgID}, true)
		if err != nil {
			return err
		}
		if len(r.Messages) != 1 || task.TGFileUniqueID != "" && r.Messages[0].FileUniqueID() != task.TGFileUniqueID {
			return errors.New("下载前无法核实消息身份，消息可能已删除或编辑")
		}
		checked[task.PeerKey] = true
	}
	return nil
}

func (a *Adapter) DownloadBatch(ctx context.Context, ns string, req engine.DownloadBatchRequest, progress func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
	result := engine.DownloadBatchResult{TaskErrors: make(map[int64]error)}
	args, err := a.batchArgs(req)
	if err != nil {
		return result, err
	}
	rawProxy, release, err := a.acquireProxy(ctx)
	if err != nil {
		return result, err
	}
	defer release()
	if err = a.checkDownloadPeersWithProxy(ctx, ns, rawProxy, req.Items); err != nil {
		return result, err
	}
	if req.Stream != nil {
		if len(req.Items) != 1 || req.Threads != 1 || req.Limit != 1 || req.CanContinue {
			return result, errors.New("云端传输要求单任务单线程")
		}
		if err = a.stream(ctx, ns, rawProxy, req, args, progress); err != nil {
			return result, err
		}
		result.CompletedTaskIDs = []int64{req.Items[0].Task.ID}
		return result, nil
	}
	failed := map[string]bool{}
	done := make(chan error, 1)
	dlProxy := rawProxy
	if req.DownloadProxy != "" {
		dlProxy = req.DownloadProxy
	}
	go func() { _, e := a.run(ctx, ns, dlProxy, &invocation{failed: failed}, args...); done <- e }()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if progress != nil {
				for _, item := range req.Items {
					if info, e := os.Lstat(item.Path + ".tmp"); e == nil && info.Mode().IsRegular() {
						progress(engine.TaskProgress{TaskID: item.Task.ID, Bytes: min(allocated(info), item.Task.FileSize-1)})
					}
				}
			}
		case err = <-done:
			// v0.20.4 仅在 OnDone 无下载错误且 Close 成功后才执行 .tmp 到最终名的改名。
			// 运行前已拒绝旧文件，因此即使批次被取消也能识别本次已完成的兄弟任务。
			for _, item := range req.Items {
				info, e := os.Lstat(item.Path)
				_, tempErr := os.Lstat(item.Path + ".tmp")
				if !failed[filepath.Base(item.Path)] && e == nil && info.Mode().IsRegular() && errors.Is(tempErr, os.ErrNotExist) && info.Size() == item.Task.FileSize {
					result.CompletedTaskIDs = append(result.CompletedTaskIDs, item.Task.ID)
					if progress != nil {
						progress(engine.TaskProgress{TaskID: item.Task.ID, Bytes: info.Size()})
					}
				} else {
					result.TaskErrors[item.Task.ID] = errors.New("缺少本次下载完成证据或文件大小不符")
				}
			}
			return result, err
		}
	}
}
