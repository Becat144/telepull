package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
)

const groupSetting = "telegram_group_dedup_v1"

type DownloadGroup struct {
	settings sync.Mutex
	mu       sync.Mutex
	members  map[*Store]bool
	enabled  atomic.Bool
}

// 启动后台任务前加入同一组，各账号仍使用自己的数据库。
func (s *Store) InitDownloadGroup() error {
	g := &DownloadGroup{members: map[*Store]bool{s: true}}
	row, err := s.Setting(groupSetting)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	g.enabled.Store(row.Value == "true")
	s.group = g
	return nil
}

func (s *Store) AddDownloadPeer(peer *Store) {
	g := s.group
	g.mu.Lock()
	defer g.mu.Unlock()
	peer.group = g
	g.members[peer] = true
}

func (s *Store) GroupDedup() bool { return s.group.enabled.Load() }
func (s *Store) SetGroupDedup(ctx context.Context, on bool) error {
	s.group.settings.Lock()
	defer s.group.settings.Unlock()
	err := s.Write(ctx, func(tx *Tx) error {
		return tx.SaveSetting(Setting{Key: groupSetting, Value: strconv.FormatBool(on)})
	})
	if err == nil {
		s.group.enabled.Store(on)
	}
	return err
}

// 从首次检查持锁至事务提交或回滚，避免两个账号同时通过检查。
// 仅使用其他账号的 WAL 只读连接，避免交叉等待写锁。
func (tx *Tx) checkOtherProfiles(uid string) error {
	g := tx.owner.group
	if g == nil || !g.enabled.Load() {
		return nil
	}
	if !tx.groupLocked {
		g.mu.Lock()
		tx.groupLocked = true
	}
	for peer := range g.members {
		if peer == tx.owner {
			continue
		}
		var found bool
		if err := peer.reader.Get(&found, `SELECT EXISTS(SELECT 1 FROM downloaded_index WHERE tg_file_unique_id=?)
 OR EXISTS(SELECT 1 FROM download_tasks WHERE tg_file_unique_id=? AND `+active+`)`, uid, uid); err != nil {
			return err
		}
		if found {
			return ErrDuplicate
		}
	}
	return nil
}
