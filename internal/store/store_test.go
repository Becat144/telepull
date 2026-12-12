package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jmoiron/sqlx"
)

var ctx = context.Background()

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "测试 #&.db"))
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}

func TestPoolsAndMigration(t *testing.T) {
	s := openTest(t)
	check(t, s.Migrate())
	for db, n := range map[*sqlx.DB]int{s.writer: 1, s.reader: 4} {
		if db.Stats().MaxOpenConnections != n {
			t.Fatal(db.Stats())
		}
		var held []*sql.Conn
		for i := 0; i < n; i++ {
			c, err := db.Conn(ctx)
			check(t, err)
			held = append(held, c)
			for name, want := range map[string]string{"foreign_keys": "1", "journal_mode": "wal", "synchronous": "2", "busy_timeout": "5000", "user_version": fmt.Sprint(len(migrations))} {
				var got string
				check(t, c.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got))
				if got != want {
					t.Fatalf("%s=%s", name, got)
				}
			}
			if n == 4 {
				if _, err := c.ExecContext(ctx, "DELETE FROM app_settings"); err == nil {
					t.Fatal("读池允许写入")
				}
			}
		}
		for _, c := range held {
			check(t, c.Close())
		}
	}
	var tables int
	check(t, s.reader.Get(&tables, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'"))
	if tables != 10 {
		t.Fatal(tables)
	}
	check(t, s.Checkpoint())
}

func source(t *testing.T, s *Store, peer string) Task {
	t.Helper()
	a := Source{AccountID: 1, PeerKey: peer, Enabled: true}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.SaveSource(&a) }))
	return Task{AccountID: 1, SourceID: a.ID, PeerKey: peer, MsgID: 101, TGFileUniqueID: "4:987654321", FileSize: 100}
}

func enqueue(t *testing.T, s *Store, a Task) Task {
	t.Helper()
	id, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: a})
	check(t, err)
	task, err := s.Task(id)
	check(t, err)
	return task
}

func raceRequests(t *testing.T, s *Store, requests []EnqueueRequest) {
	t.Helper()
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan error, len(requests))
	for _, req := range requests {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, err := s.EnqueueOrRetryTx(ctx, req); results <- err }()
	}
	close(start)
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrDuplicate) {
			t.Fatal(err)
		}
	}
	var count int
	check(t, s.reader.Get(&count, "SELECT count(*) FROM download_tasks WHERE status IN ('pending','downloading','paused','moving')"))
	if count != 1 || winners != 1 {
		t.Fatal(count, winners)
	}
}

func TestF01(t *testing.T) {
	s := openTest(t)
	tasks := []Task{source(t, s, "channel:1"), source(t, s, "channel:2")}
	requests := make([]EnqueueRequest, 100)
	for i := range requests {
		requests[i].Task = tasks[i%2]
	}
	raceRequests(t, s, requests)
}

func TestF12(t *testing.T) {
	s := openTest(t)
	a, b := source(t, s, "channel:1"), source(t, s, "chat:1")
	failed := enqueue(t, s, a)
	check(t, s.Write(ctx, func(tx *Tx) error {
		batch := Batch{Status: "running"}
		if err := tx.SaveBatch(&batch); err != nil {
			return err
		}
		f, err := tx.StartTask(failed.ID, batch.ID)
		if err != nil {
			return err
		}
		return tx.Fail(f, "network", "connection reset")
	}))
	retry := EnqueueRequest{RetryID: failed.ID}
	index := Downloaded{AccountID: a.AccountID, PeerKey: a.PeerKey, MsgID: a.MsgID, TGFileUniqueID: a.TGFileUniqueID}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.SaveDownloaded(&index) }))
	for _, req := range []EnqueueRequest{retry, {Task: b}, {Task: a, AllowCrossChannelDup: true}} {
		if _, err := s.EnqueueOrRetryTx(ctx, req); !errors.Is(err, ErrDuplicate) {
			t.Fatal(err)
		}
	}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.DeleteDownloaded(index.ID) }))
	// 先确定性地让跨频道任务抢先成功，避免并发调度恰好只覆盖另一种顺序。
	forward := enqueue(t, s, b)
	if _, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{RetryID: failed.ID, Task: Task{TGFileUniqueID: "伪造"}, ForceRedownload: true}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("失败重试绕过活跃指纹 %v", err)
	}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.Cancel(forward.Fence()) }))
	raceRequests(t, s, []EnqueueRequest{retry, {Task: b}})
	if _, err := s.EnqueueOrRetryTx(ctx, retry); err == nil {
		t.Fatal("重复重试成功")
	}
}

func TestFencesAndPause(t *testing.T) {
	s := openTest(t)
	a := source(t, s, "channel:1")
	first := enqueue(t, s, a)
	a.MsgID++
	a.TGFileUniqueID = ""
	second := enqueue(t, s, a)
	check(t, s.Write(ctx, func(tx *Tx) error {
		for task, why := range map[Task]string{first: "disk_low", second: "user"} {
			if err := tx.Pause(task.Fence(), why); err != nil {
				return err
			}
		}
		return tx.Resume("disk_low")
	}))
	paused, err := s.Task(second.ID)
	check(t, err)
	if paused.Status != "paused" || paused.PauseReason != "user" {
		t.Fatal(paused)
	}
	check(t, s.Write(ctx, func(tx *Tx) error {
		b := Batch{Status: "running"}
		if err := tx.SaveBatch(&b); err != nil {
			return err
		}
		f, err := tx.StartTask(first.ID, b.ID)
		if err != nil {
			return err
		}
		if err := tx.Requeue(f); err != nil {
			return err
		}
		newer, err := tx.StartTask(first.ID, b.ID)
		if err != nil {
			return err
		}
		for _, old := range []Fence{f, {first.ID, newer.AttemptID, b.ID + 1}} {
			if !errors.Is(tx.Progress(old, 99), ErrStale) {
				return fmt.Errorf("旧事件写入成功")
			}
		}
		return tx.Progress(newer, 10)
	}))
	got, err := s.Task(first.ID)
	check(t, err)
	if got.DownloadedBytes != 10 || got.AttemptID != 2 {
		t.Fatal(got)
	}
}

func TestMovingRetryAndForce(t *testing.T) {
	s := openTest(t)
	a := source(t, s, "channel:1")
	job := enqueue(t, s, a)
	check(t, s.Write(ctx, func(tx *Tx) error {
		b := Batch{Status: "running"}
		if err := tx.SaveBatch(&b); err != nil {
			return err
		}
		f, err := tx.StartTask(job.ID, b.ID)
		if err != nil {
			return err
		}
		if err = tx.Verify(f, 100, strings.Repeat("a", 64)); err != nil {
			return err
		}
		if err = tx.SetIntent(f, "target", "tmp", 2026); err != nil {
			return err
		}
		return tx.Fail(f, "io", "无法发布")
	}))
	failed, err := s.Task(job.ID)
	check(t, err)
	if _, err = s.EnqueueOrRetryTx(ctx, EnqueueRequest{RetryID: job.ID, ReuseVerified: true, VerifiedFence: job.Fence()}); !errors.Is(err, ErrStale) {
		t.Fatal("复用旧代次校验结果", err)
	}
	_, err = s.EnqueueOrRetryTx(ctx, EnqueueRequest{RetryID: job.ID, ReuseVerified: true, VerifiedFence: failed.Fence()})
	check(t, err)
	got, err := s.Task(job.ID)
	check(t, err)
	if got.Status != "moving" || got.EpisodeNum != 1 || got.IntendedFinalPath != "target" {
		t.Fatal(got)
	}
	check(t, s.Write(ctx, func(tx *Tx) error {
		if err := tx.Published(got.Fence(), "target"); err != nil {
			return err
		}
		if err := tx.SetAssets(got.Fence(), true, true); err != nil {
			return err
		}
		return tx.Complete(got.Fence())
	}))
	if _, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: a}); !errors.Is(err, ErrDuplicate) {
		t.Fatal(err)
	}
	force := EnqueueRequest{Task: a, ForceRedownload: true}
	_, err = s.EnqueueOrRetryTx(ctx, force)
	check(t, err)
	if _, err = s.EnqueueOrRetryTx(ctx, force); !errors.Is(err, ErrDuplicate) {
		t.Fatal(err)
	}
}

func TestGroupTransactionAndRepositories(t *testing.T) {
	s := openTest(t)
	a := source(t, s, "channel:1")
	g := MediaGroup{SourceID: a.SourceID, PeerKey: a.PeerKey, GroupedID: 123, Origin: "poller", MessagesJSON: "[1]"}
	job := ScanJob{SourceID: a.SourceID, Mode: "all", Status: "running"}
	write := func(tx *Tx) error {
		if err := tx.AdvanceWatermark(a.SourceID, 101); err != nil {
			return err
		}
		if err := tx.SaveGroup(&g); err != nil {
			return err
		}
		if err := tx.SaveScanJob(&job); err != nil {
			return err
		}
		_, err := tx.EnqueueOrRetryTx(EnqueueRequest{Task: a})
		return err
	}
	stop := errors.New("中断")
	err := s.Write(ctx, func(tx *Tx) error {
		if e := write(tx); e != nil {
			return e
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	src, err := s.Source(a.SourceID)
	check(t, err)
	groups, err := s.Groups(a.SourceID)
	check(t, err)
	if src.WatermarkInitialized || len(groups) != 0 {
		t.Fatal(src, groups)
	}
	if g.ID != 0 || job.ID != 0 {
		t.Fatalf("回滚后遗留临时主键 group=%d job=%d", g.ID, job.ID)
	}
	check(t, s.Write(ctx, write))
	check(t, s.Write(ctx, func(tx *Tx) error {
		if err := tx.SaveSetting(Setting{Key: "proxy", Value: "cipher", Encrypted: true}); err != nil {
			return err
		}
		if err := tx.SaveDialog(Dialog{PeerKey: "chat:1", Title: "测试"}); err != nil {
			return err
		}
		if err := tx.Audit(AuditLog{Message: "password=sensitive", DetailJSON: `{"token":"sensitive"}`}); err != nil {
			return err
		}
		return tx.DeleteGroup(g.ID)
	}))
	logs, err := s.AuditLogs(10)
	check(t, err)
	if len(logs) != 1 || strings.Contains(logs[0].Message+logs[0].DetailJSON, "sensitive") {
		t.Fatal(logs)
	}
	entry := logs[0]
	entry.Message = "更新"
	entry.DetailJSON = `{"key":"api_key","value":"sensitive"}`
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.SaveAudit(&entry) }))
	entry, err = s.AuditLog(entry.ID)
	check(t, err)
	if entry.Message != "更新" || strings.Contains(entry.DetailJSON, "sensitive") {
		t.Fatal(entry)
	}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.DeleteAudit(entry.ID) }))
	if _, err := s.AuditLog(entry.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	d, err := s.Dialog("chat:1")
	check(t, err)
	if d.Title != "测试" {
		t.Fatal(d)
	}
	item, err := s.Setting("proxy")
	check(t, err)
	if !item.Encrypted {
		t.Fatal(item)
	}
	scan, err := s.ScanJob(job.ID)
	check(t, err)
	if scan.Status != "running" {
		t.Fatal(scan)
	}
}

func TestPersistentRepositories(t *testing.T) {
	s := openTest(t)
	a := source(t, s, "channel:4")
	first := enqueue(t, s, a)
	batch := Batch{Status: "running", Namespace: "download", TaskIDsJSON: "[1]"}
	job := ScanJob{SourceID: a.SourceID, Mode: "recent_n", Status: "running"}
	g := MediaGroup{SourceID: a.SourceID, PeerKey: a.PeerKey, GroupedID: 4, Origin: "poller", MessagesJSON: "[1]"}
	d := Downloaded{AccountID: 1, PeerKey: a.PeerKey, MsgID: 2, FinalPath: "a"}
	check(t, s.Write(ctx, func(tx *Tx) error {
		if err := tx.SaveGroup(&g); err != nil {
			return err
		}
		if err := tx.SaveBatch(&batch); err != nil {
			return err
		}
		if err := tx.SaveDownloaded(&d); err != nil {
			return err
		}
		if err := tx.SaveScanJob(&job); err != nil {
			return err
		}
		return tx.AdvanceWatermark(a.SourceID, 0)
	}))
	check(t, s.Migrate())
	src, err := s.Source(a.SourceID)
	check(t, err)
	if !src.WatermarkInitialized || src.LastSeenMsgID != 0 {
		t.Fatal(src)
	}
	check(t, s.Write(ctx, func(tx *Tx) error {
		src.Title = "新标题"
		batch.Status = "completed"
		job.CursorMsgID = 40
		g.MessagesJSON = "[1,2]"
		d.FinalPath = "b"
		if err := tx.AdvanceWatermark(a.SourceID, 100); err != nil {
			return err
		}
		if err := tx.SaveSource(&src); err != nil {
			return err
		}
		if err := tx.SaveBatch(&batch); err != nil {
			return err
		}
		if err := tx.SaveScanJob(&job); err != nil {
			return err
		}
		if err := tx.SaveGroup(&g); err != nil {
			return err
		}
		if err := tx.SaveDownloaded(&d); err != nil {
			return err
		}
		return tx.Pause(first.Fence(), "user")
	}))
	sources, err := s.Sources()
	check(t, err)
	if len(sources) != 1 || sources[0].LastSeenMsgID != 100 || sources[0].Title != "新标题" {
		t.Fatal(sources)
	}
	groups, err := s.Groups(a.SourceID)
	check(t, err)
	if len(groups) != 1 || groups[0].MessagesJSON != "[1,2]" {
		t.Fatal(groups)
	}
	jobs, err := s.ScanJobs(a.SourceID)
	check(t, err)
	if len(jobs) != 1 || jobs[0].CursorMsgID != 40 {
		t.Fatal(jobs)
	}
	batches, err := s.Batches("completed")
	check(t, err)
	if len(batches) != 1 || batches[0].TaskIDsJSON != "[1]" {
		t.Fatal(batches)
	}
	found, err := s.FindDownloaded(1, a.PeerKey, 2)
	check(t, err)
	if found.FinalPath != "b" {
		t.Fatal(found)
	}
	check(t, s.Write(ctx, func(tx *Tx) error {
		if err := tx.ResumeTask(first.Fence(), "user"); err != nil {
			return err
		}
		if err := tx.Cancel(first.Fence()); err != nil {
			return err
		}
		if err := tx.DeleteTask(first.ID); err != nil {
			return err
		}
		if err := tx.DeleteGroup(g.ID); err != nil {
			return err
		}
		if err := tx.DeleteBatch(batch.ID); err != nil {
			return err
		}
		if err := tx.DeleteScanJob(job.ID); err != nil {
			return err
		}
		return tx.DeleteSource(a.SourceID)
	}))
	if _, err := s.Task(first.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
}

func TestCounterAndAccountIsolation(t *testing.T) {
	s := openTest(t)
	a := source(t, s, "channel:1")
	enqueue(t, s, a)
	b := source(t, s, "channel:2")
	_, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: b, AllowCrossChannelDup: true})
	check(t, err)
	other := Source{AccountID: 2, PeerKey: a.PeerKey}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.SaveSource(&other) }))
	a.AccountID = 2
	a.SourceID = other.ID
	enqueue(t, s, a)
	tasks, err := s.Tasks("pending", 10)
	check(t, err)
	if len(tasks) != 3 {
		t.Fatal(tasks)
	}
	const n = 20
	results := make(chan int64, n)
	for i := 0; i < n; i++ {
		go func() {
			var number int64
			err := s.Write(ctx, func(tx *Tx) error {
				var err error
				number, err = tx.NextEpisode(other.ID, 2026)
				return err
			})
			if err != nil {
				t.Error(err)
			}
			results <- number
		}()
	}
	seen := map[int64]bool{}
	for i := 0; i < n; i++ {
		num := <-results
		if num < 1 || num > n || seen[num] {
			t.Fatalf("分集号重复或越界 %d", num)
		}
		seen[num] = true
	}
	c, err := s.Counter(other.ID, 2026)
	check(t, err)
	if c.NextEpisode != n+1 {
		t.Fatal(c)
	}
}
