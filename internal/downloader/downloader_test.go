package downloader

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/media"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

var ctx = context.Background()
var crash = errors.New("模拟断电")

func TestProbePublish(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "poster.jpg"), []byte("保留"), 0600))
	method, err := ProbePublish(dir)
	must(t, err)
	if method != "RENAME_NOREPLACE" && method != "link+unlink" {
		t.Fatal(method)
	}
	files, err := os.ReadDir(dir)
	must(t, err)
	if len(files) != 1 || files[0].Name() != "poster.jpg" {
		t.Fatal(files)
	}
}

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

type fixture struct {
	*Downloader
	m         *mock.Engine
	dir, path string
	t         *testing.T
}

func setup(t *testing.T, n int) *fixture {
	root := t.TempDir()
	path := filepath.Join(root, "data.db")
	db, e := store.Open(path)
	must(t, e)
	m := mock.New()
	s, e := engine.NewSessions(ctx, m, false)
	must(t, e)
	dir := filepath.Join(root, "library")
	must(t, os.Mkdir(dir, 0700))
	d := New(db, s, root, []string{dir})
	d.Reserve = 1 << 20
	d.Assets = media.New(db, filepath.Join(root, "absent"))
	f := &fixture{d, m, dir, path, t}
	t.Cleanup(func() { must(t, f.DB.Close()) })
	a := store.Source{PeerKey: "channel:1", Title: "频道", AccountID: 42, TargetDir: dir, MediaMode: "tvshow", Enabled: true}
	must(t, db.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&a) }))
	for i := int64(1); i <= int64(n); i++ {
		_, e = db.EnqueueOrRetryTx(ctx, store.EnqueueRequest{Task: store.Task{SourceID: a.ID, PeerKey: a.PeerKey, AccountID: 42, MsgID: i, FileName: "file.mp4", Caption: "视频", FileSize: 1024, MsgDate: 1767225600}})
		must(t, e)
	}
	return f
}

func (f *fixture) task(id int64) store.Task { a, e := f.DB.Task(id); must(f.t, e); return a }

func (f *fixture) restart() {
	must(f.t, f.DB.Close())
	db, e := store.Open(f.path)
	must(f.t, e)
	d := New(db, f.Sessions, filepath.Dir(f.path), []string{f.dir})
	d.Reserve = 1 << 20
	d.Assets = media.New(db, filepath.Join(f.dir, "missing"))
	f.Downloader = d
	must(f.t, d.RecoverOnStartup(ctx))
}

func (f *fixture) completed(id int64) store.Task {
	a := f.task(id)
	v, e := f.DB.FindDownloaded(42, a.PeerKey, a.MsgID)
	must(f.t, e)
	if a.Status != "completed" || a.PublishState != "committed" || v.FinalPath != a.FinalPath || !a.NFOGenerated || len(v.FileSHA256) != 64 || a.EpisodeNum < 1 {
		f.t.Fatal(a, v)
	}
	b, e := os.ReadFile(a.FinalPath)
	must(f.t, e)
	if !bytes.Equal(b, bytes.Repeat([]byte{byte(id)}, 1024)) {
		f.t.Fatal("文件内容错误")
	}
	return a
}

func (f *fixture) unindexed() {
	_, e := f.DB.FindDownloaded(42, "channel:1", 1)
	if !errors.Is(e, sql.ErrNoRows) {
		f.t.Fatal(e)
	}
}

func TestF02PowerLoss(t *testing.T) {
	f := setup(t, 1)
	f.Hooks.BeforeCommit = func(store.Task) error { return crash }
	if !errors.Is(f.RunOnce(ctx), crash) {
		t.Fatal("未注入断电")
	}
	f.unindexed()
	a := f.task(1)
	if a.PublishState != "assets_done" {
		t.Fatal(a)
	}
	nfo := strings.TrimSuffix(a.FinalPath, ".mp4") + ".nfo"
	must(t, os.Remove(nfo))
	f.restart()
	a = f.completed(1)
	if a.EpisodeNum != 1 {
		t.Fatal(a)
	}
	_, e := os.Stat(nfo)
	must(t, e)
	must(t, os.Remove(nfo))
	if e = f.Assets.RegenerateAssets(ctx, 1); e == nil {
		t.Fatal("应报告封面不可用")
	}
	_, e = os.Stat(nfo)
	must(t, e)
}

func TestF03CrossVolumeFull(t *testing.T) {
	f := setup(t, 1)
	f.Hooks.Publish = func(string, string) error { return syscall.EXDEV }
	called := false
	f.Hooks.Copy = func(w io.Writer, r io.Reader) (int64, error) {
		called = true
		n, _ := io.CopyN(w, r, 100)
		return n, syscall.ENOSPC
	}
	if !errors.Is(f.RunOnce(ctx), syscall.ENOSPC) || !called {
		t.Fatal("未触发跨卷复制")
	}
	a := f.task(1)
	if a.Status != "paused" || a.PauseReason != "disk_low" {
		t.Fatal(a)
	}
	for _, p := range []string{a.StagingPath, a.IntendedFinalPath} {
		if _, e := os.Stat(p); !errors.Is(e, os.ErrNotExist) {
			t.Fatal(p, e)
		}
	}
	f.unindexed()
	f.Hooks = Hooks{}
	must(t, f.ResumeTask(ctx, 1, "disk_low"))
	f.completed(1)
}

func TestF04PauseSiblings(t *testing.T) {
	f := setup(t, 4)
	f.m.DownloadHook = func(c context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		if len(r.Items) != 4 {
			t.Fatal(r)
		}
		must(t, os.WriteFile(r.Items[0].Path, bytes.Repeat([]byte{1}, 1024), 0600))
		must(t, f.PauseTask(ctx, 2, true))
		if c.Err() == nil {
			t.Fatal("未中断批次")
		}
		return engine.DownloadBatchResult{CompletedTaskIDs: []int64{1}}, c.Err()
	}
	e := f.RunOnce(ctx)
	if e != nil && !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	f.completed(1)
	if a := f.task(2); a.Status != "paused" || a.PauseReason != "user" {
		t.Fatal(a)
	}
	for _, id := range []int64{3, 4} {
		if a := f.task(id); a.Status != "pending" || a.Priority <= 0 {
			t.Fatal(a)
		}
	}
}

func collision(t *testing.T, power bool, size int) {
	f := setup(t, 1)
	var original string
	f.Hooks.Publish = func(src, dst string) error {
		if original == "" {
			original = dst
			must(t, os.WriteFile(dst, make([]byte, size), 0600))
		} else if a := f.task(1); a.IntendedFinalPath != dst || !strings.HasSuffix(dst, "_1.mp4") {
			t.Fatal(a, dst)
		}
		return noReplace(src, dst)
	}
	if power {
		f.Hooks.AfterRename = func(store.Task) error { return crash }
	}
	e := f.RunOnce(ctx)
	if power {
		if !errors.Is(e, crash) {
			t.Fatal(e)
		}
		f.unindexed()
		f.restart()
	} else {
		must(t, e)
	}
	a := f.completed(1)
	if a.FinalPath == original || a.EpisodeNum != 1 {
		t.Fatal(a)
	}
	b, e := os.ReadFile(original)
	must(t, e)
	if !bytes.Equal(b, make([]byte, size)) {
		t.Fatal("覆盖外部文件")
	}
}

func TestF05EqualSizeDifferentHash(t *testing.T) { collision(t, false, 1024) }

func TestF09ExternalRace(t *testing.T) { collision(t, false, 64) }

func TestF10RenamedPowerLoss(t *testing.T) { collision(t, true, 1024) }

func TestF08HoleWithoutEvidence(t *testing.T) {
	f := setup(t, 1)
	r, e := f.claim(ctx)
	must(t, e)
	p := r.Items[0].Path
	file, e := os.Create(p)
	must(t, e)
	_, e = file.WriteAt([]byte{1}, 1023)
	must(t, e)
	must(t, file.Close())
	f.restart()
	a := f.task(1)
	f.unindexed()
	if a.Status != "pending" || a.DownloadVerifiedAt != nil {
		t.Fatal(a)
	}
	if _, e = os.Stat(p); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	b, e := f.DB.Batch(1)
	must(t, e)
	if b.Status != "interrupted" {
		t.Fatal(b)
	}
}

func TestF11SyncFailure(t *testing.T) {
	for _, dir := range []bool{false, true} {
		t.Run(fmt.Sprint(dir), func(t *testing.T) {
			f := setup(t, 1)
			f.Hooks.Sync = func(p string, d bool) error {
				if d == dir {
					return syscall.EIO
				}
				return nil
			}
			if !errors.Is(f.RunOnce(ctx), syscall.EIO) {
				t.Fatal("未触发同步错误")
			}
			f.unindexed()
			if a := f.task(1); a.Status == "completed" {
				t.Fatal(a)
			}
			f.Hooks = Hooks{}
			must(t, f.RetryTask(ctx, 1))
			f.completed(1)
		})
	}
}

func TestF13LateEvents(t *testing.T) {
	for _, pause := range []bool{true, false} {
		t.Run(fmt.Sprint(pause), func(t *testing.T) {
			f := setup(t, 1)
			started := make(chan struct{})
			release := make(chan struct{})
			done := make(chan error, 1)
			f.m.DownloadHook = func(c context.Context, _ string, r engine.DownloadBatchRequest, p func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
				close(started)
				<-release
				p(engine.TaskProgress{TaskID: 1, Bytes: 1000})
				return engine.DownloadBatchResult{CompletedTaskIDs: []int64{1}}, nil
			}
			go func() { done <- f.RunOnce(ctx) }()
			<-started
			old := f.task(1).Fence()
			if pause {
				must(t, f.PauseTask(ctx, 1, true))
				must(t, f.ResumeTask(ctx, 1, "user"))
			} else {
				must(t, f.CancelTask(ctx, 1))
			}
			close(release)
			<-done
			f.unindexed()
			a := f.task(1)
			if a.DownloadedBytes != 0 || pause && a.Status != "pending" || !pause && a.Status != "cancelled" {
				t.Fatal(a)
			}
			if pause {
				_, e := f.claim(ctx)
				must(t, e)
				a = f.task(1)
				if a.AttemptID == old.AttemptID || a.Fence().BatchID == old.BatchID {
					t.Fatal(a)
				}
				if e = f.DB.Write(ctx, func(tx *store.Tx) error { return tx.Progress(old, 123) }); !errors.Is(e, store.ErrStale) {
					t.Fatal(e)
				}
			}
		})
	}
}

func TestF14MissingPool(t *testing.T) {
	f := setup(t, 1)
	r, e := f.claim(ctx)
	must(t, e)
	p := r.Items[0].Path
	must(t, os.WriteFile(p, []byte("保留"), 0600))
	must(t, os.Rename(f.dir, f.dir+"-offline"))
	f.restart()
	a := f.task(1)
	if a.Status != "paused" || a.PauseReason != "storage_unavailable" {
		t.Fatal(a)
	}
	if _, e = os.Stat(f.dir); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("错误创建挂载点")
	}
	b, e := os.ReadFile(p)
	must(t, e)
	if string(b) != "保留" {
		t.Fatal(b)
	}
}

func TestSpaceMonitorAndBudget(t *testing.T) {
	f := setup(t, 6)
	f.rate = 1
	r, e := f.claim(ctx)
	must(t, e)
	if len(r.Items) != 1 {
		t.Fatal(r)
	}
	f = setup(t, 1)
	f.CheckInterval = time.Millisecond
	var low atomic.Bool
	f.Hooks.Space = func(p string) (Volume, error) {
		if low.Load() {
			return Volume{1, 1}, nil
		}
		return Volume{1, 1 << 40}, nil
	}
	f.m.DownloadHook = func(c context.Context, _ string, _ engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		low.Store(true)
		select {
		case <-c.Done():
			return engine.DownloadBatchResult{}, c.Err()
		case <-time.After(2 * time.Second):
			return engine.DownloadBatchResult{}, errors.New("未监控容量")
		}
	}
	if e := f.RunOnce(ctx); !errors.Is(e, syscall.ENOSPC) || f.task(1).PauseReason != "disk_low" {
		t.Fatal(e, f.task(1))
	}
}

func TestF14VolumeReplacementAndAutoResume(t *testing.T) {
	f := setup(t, 3)
	must(t, f.PauseTask(ctx, 3, true))
	var volume uint64 = 2
	f.Hooks.Space = func(p string) (Volume, error) {
		if p == f.tmp {
			return Volume{1, 1 << 40}, nil
		}
		return Volume{volume, 1 << 40}, nil
	}
	r, e := f.claim(ctx)
	must(t, e)
	must(t, os.WriteFile(r.Items[0].Path, []byte("保留"), 0600))
	volume = 5
	must(t, f.RecoverOnStartup(ctx))
	if f.task(1).PauseReason != "storage_unavailable" {
		t.Fatal(f.task(1))
	}
	if _, e = os.Stat(r.Items[0].Path); e != nil {
		t.Fatal("误删临时视频", e)
	}
	volume = 2
	must(t, f.ResumeAvailable(ctx))
	if f.task(1).Status != "pending" || f.task(3).PauseReason != "user" {
		t.Fatal(f.task(1), f.task(3))
	}
}

func TestF03SpaceRecheck(t *testing.T) {
	f := setup(t, 1)
	var full atomic.Bool
	f.Hooks.Space = func(p string) (Volume, error) {
		if full.Load() {
			return Volume{2, 1024}, nil
		}
		return Volume{1, 1 << 40}, nil
	}
	f.Hooks.Publish = func(src, dst string) error { full.Store(true); return syscall.EXDEV }
	f.Hooks.Copy = func(io.Writer, io.Reader) (int64, error) { t.Fatal("未先复查目标空间"); return 0, nil }
	if e := f.RunOnce(ctx); !errors.Is(e, syscall.ENOSPC) || f.task(1).PauseReason != "disk_low" {
		t.Fatal(e, f.task(1))
	}
}

func TestF08NoConfirmationAtNormalExit(t *testing.T) {
	f := setup(t, 1)
	f.m.DownloadHook = func(_ context.Context, _ string, r engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		must(t, os.WriteFile(r.Items[0].Path, make([]byte, 1024), 0600))
		return engine.DownloadBatchResult{}, nil
	}
	if f.RunOnce(ctx) == nil {
		t.Fatal("缺少逐任务证据仍判定成功")
	}
	a := f.task(1)
	if a.Status != "pending" || a.DownloadVerifiedAt != nil {
		t.Fatal(a)
	}
	f.unindexed()
}

func TestDamagedStagingAndRetryGeneration(t *testing.T) {
	f := setup(t, 1)
	f.Hooks.Publish = func(string, string) error { return syscall.EXDEV }
	f.Hooks.Copy = func(io.Writer, io.Reader) (int64, error) { return 0, syscall.ENOSPC }
	if !errors.Is(f.RunOnce(ctx), syscall.ENOSPC) {
		t.Fatal("未挂起任务")
	}
	old := f.task(1)
	f.Hooks = Hooks{}
	f.Hooks.AfterRename = func(a store.Task) error {
		if a.AttemptID == old.AttemptID || a.StagingPath != stageName(a) {
			t.Fatalf("未更新代次 staging %d %s", a.AttemptID, a.StagingPath)
		}
		return nil
	}
	must(t, f.ResumeTask(ctx, 1, "disk_low"))
	f.completed(1)
}
