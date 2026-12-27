// Package store 管理 SQLite 连接池、迁移及任务事务。
package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	"github.com/jmoiron/sqlx"
	_ "modernc.org/sqlite"
)

type Store struct {
	group *DownloadGroup
	queries
	writer, reader *sqlx.DB
}

type Tx struct {
	owner       *Store
	groupLocked bool
	queries
	db          *sqlx.Tx
	originalIDs map[*int64]int64
}

func Open(path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path = filepath.ToSlash(path)
	if path[0] != '/' {
		path = "/" + path
	}
	open := func(mode string, n int) (*sqlx.DB, error) {
		q := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)", "synchronous(FULL)"}}
		if mode == "rwc" {
			q.Set("_txlock", "immediate")
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
		db, err := sqlx.Open("sqlite", u.String())
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(n)
		db.SetMaxIdleConns(n)
		if err = db.Ping(); err != nil {
			db.Close()
			return nil, err
		}
		return db, nil
	}
	s := new(Store)
	if s.writer, err = open("rwc", 1); err != nil {
		return nil, err
	}
	if err = s.Migrate(); err != nil {
		s.writer.Close()
		return nil, err
	}
	if s.reader, err = open("ro", 4); err != nil {
		s.writer.Close()
		return nil, err
	}
	s.queries = queries{s.reader}
	return s, nil
}

// OpenReadOnly 以只读方式打开已存在的数据库，供离线/停用账号引用关系检查使用。
func OpenReadOnly(path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path = filepath.ToSlash(path)
	if path[0] != '/' {
		path = "/" + path
	}
	q := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(5000)"}}
	u := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
	db, err := sqlx.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{reader: db}
	s.queries = queries{db}
	return s, nil
}

// Write 通过写池的 _txlock=immediate 获取写锁。回调内只用 tx，避免嵌套写入和长时间 I/O。
func (s *Store) Write(ctx context.Context, fn func(*Tx) error) error {
	db, err := s.writer.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	tx := &Tx{owner: s, queries: queries{db}, db: db, originalIDs: make(map[*int64]int64)}
	committed := false
	defer func() {
		if tx.groupLocked {
			defer s.group.mu.Unlock()
		}
		if !committed {
			db.Rollback()
			// 回滚时同步恢复调用方对象，避免重试误更新复用该主键的其他行。
			for id, old := range tx.originalIDs {
				*id = old
			}
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	err = db.Commit()
	committed = err == nil
	return err
}

func (s *Store) Checkpoint() error {
	var busy, log, done int
	if err := s.writer.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &done); err != nil {
		return err
	}
	if busy != 0 {
		return fmt.Errorf("WAL 检查点被占用，已处理 %d/%d 页", done, log)
	}
	return nil
}

func (s *Store) Close() error {
	if g := s.group; g != nil {
		g.mu.Lock()
		delete(g.members, s)
		g.mu.Unlock()
	}
	var errs []error
	if s.reader != nil {
		errs = append(errs, s.reader.Close())
	}
	if s.writer != nil {
		errs = append(errs, s.writer.Close())
	}
	return errors.Join(errs...)
}
