package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/config"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/poller"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/ruleengine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func (s *Server) listIndex(w http.ResponseWriter, r *http.Request) {
	limit, offset := pagination(r)
	items, total, err := s.db.IndexPage(strings.TrimSpace(r.URL.Query().Get("q")), limit, offset)
	if items == nil {
		items = []store.IndexItem{}
	}
	respond(w, M{"items": items, "total": total}, err)
}

func (s *Server) checkMissing(w http.ResponseWriter, r *http.Request) {
	missing := []store.Downloaded{}
	var after int64
	var unavailable int
	roots := s.allowedRoots()
	for {
		rows, err := s.db.IndexAfter(after, 200)
		if err != nil {
			fail(w, 500, err)
			return
		}
		for _, d := range rows {
			if r.Context().Err() != nil {
				return
			}
			after = d.ID
			if drive.IsRemote(d.FinalPath) {
				continue
			}
			// 未授权、卷离线或权限不足时不能认定为文件缺失。
			real, err := config.ValidateAllowedPath(d.FinalPath, roots)
			if err != nil || real != filepath.Clean(d.FinalPath) {
				unavailable++
				continue
			}
			info, err := os.Lstat(real)
			if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
				missing = append(missing, d)
			} else if err != nil {
				unavailable++
			}
		}
		if len(rows) < 200 {
			break
		}
	}
	respond(w, M{"items": missing, "total": len(missing), "unavailable": unavailable}, nil)
}

// 任务记录已清理时，按原对话和消息编号重新导出，避免从归档文件名猜测消息属性。
func (s *Server) indexedTask(ctx context.Context, d store.Downloaded) (store.Task, error) {
	src, err := s.db.SourceByPeer(d.AccountID, d.PeerKey)
	if err != nil || src.Deleted {
		return store.Task{}, errors.New("请先重新添加对应的订阅源")
	}
	a, err := s.db.ArchivedTask(d)
	if err == nil {
		a.ScanJobID = nil
		return a, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return a, err
	}
	if s.sessions == nil {
		return a, engine.ErrOffline
	}
	msgs, err := poller.Window(ctx, s.sessions, engine.Interactive, src, d.MsgID, d.MsgID)
	if err != nil {
		return a, err
	}
	if len(msgs) != 1 || msgs[0].Size <= 0 {
		return a, errors.New("原消息不存在或媒体不可用")
	}
	msg := msgs[0]
	if d.TGFileUniqueID != "" && msg.FileUniqueID() != d.TGFileUniqueID {
		return a, errors.New("原消息的媒体已变化，请重新扫描")
	}
	result := ruleengine.RuleResult{RawMessage: msg.RawMessage, PartIndex: 1, PartTotal: 1}
	return poller.TaskFromResult(src, result, msg.JSON), nil
}

func (s *Server) redownload(w http.ResponseWriter, r *http.Request) {
	id, ok := queueID(w, r)
	if !ok {
		return
	}
	d, err := s.db.Downloaded(id)
	if err != nil {
		fail(w, 404, errors.New("索引不存在"))
		return
	}
	a, err := s.indexedTask(r.Context(), d)
	if err != nil {
		fail(w, 409, err)
		return
	}
	var taskID int64
	err = s.db.Write(r.Context(), func(tx *store.Tx) error {
		cur, e := tx.Downloaded(id)
		if e != nil {
			return e
		}
		if cur != d {
			return store.ErrStale
		}
		taskID, e = tx.EnqueueOrRetryTx(store.EnqueueRequest{Task: a, ForceRedownload: true})
		return e
	})
	if err != nil {
		fail(w, 409, err)
		return
	}
	respond(w, M{"id": taskID}, nil)
}
