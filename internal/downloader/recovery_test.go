package downloader

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/engine/mock"
	"github.com/tg-fnos-dl/tg-fnos-dl/internal/store"
)

func TestRecoveryArtifacts(t *testing.T) {
	for _, mode := range []string{"staging", "verified", "bad_stage", "bad_source", "different_size", "different_hash", "same_hash", "lost_published", "committed", "deleted", "broken_manifest"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, 1)
			r, e := f.claim(ctx)
			must(t, e)
			tmp := r.Items[0].Path
			a := r.Items[0].Task
			data := bytes.Repeat([]byte{1}, 1024)
			must(t, os.WriteFile(tmp, data, 0600))
			if mode == "broken_manifest" {
				must(t, os.WriteFile(r.ManifestFiles[0], []byte("{}"), 0600))
				f.restart()
				b, e := f.DB.Batch(1)
				must(t, e)
				if b.Status != "abandoned" || b.CanContinue {
					t.Fatal(b)
				}
				return
			}
			sha, e := hashFile(tmp, 1024)
			must(t, e)
			must(t, f.DB.Write(ctx, func(tx *store.Tx) error { return tx.Verify(a.Fence(), 1024, sha) }))
			a = f.task(1)
			s, e := f.DB.Source(1)
			must(t, e)
			if mode != "verified" {
				must(t, f.intent(ctx, &a, s))
				must(t, os.MkdirAll(filepath.Dir(a.IntendedFinalPath), 0700))
			}
			switch mode {
			case "staging":
				must(t, os.Rename(tmp, a.StagingPath))
			case "bad_stage":
				must(t, os.WriteFile(a.StagingPath, data[:8], 0600))
			case "bad_source":
				must(t, os.WriteFile(tmp, make([]byte, 1024), 0600))
			case "different_size":
				must(t, os.WriteFile(a.IntendedFinalPath, data[:10], 0600))
			case "different_hash":
				must(t, os.WriteFile(a.IntendedFinalPath, make([]byte, 1024), 0600))
			case "same_hash":
				must(t, os.WriteFile(a.IntendedFinalPath, data, 0600))
			case "lost_published":
				must(t, f.DB.Write(ctx, func(tx *store.Tx) error { return tx.Published(a.Fence(), a.IntendedFinalPath) }))
			case "committed", "deleted":
				must(t, f.finish(ctx, a, tmp))
				must(t, os.WriteFile(tmp, data, 0600))
				if mode == "deleted" {
					must(t, os.Remove(a.IntendedFinalPath))
				}
			}
			f.restart()
			if mode == "bad_source" {
				f.unindexed()
				if f.task(1).Status != "pending" {
					t.Fatal(f.task(1))
				}
				return
			}
			if mode == "deleted" {
				if _, e := os.Stat(tmp); e != nil {
					t.Fatal("已提交目标缺失时误删来源")
				}
				return
			}
			got := f.completed(1)
			if got.EpisodeNum != 1 {
				t.Fatal(got)
			}
			if _, e = os.Stat(tmp); !errors.Is(e, os.ErrNotExist) {
				t.Fatal(e)
			}
			if mode == "different_size" || mode == "different_hash" {
				if got.FinalPath == a.IntendedFinalPath {
					t.Fatal("错误关联冲突文件")
				}
			}
		})
	}
}

func TestRecoveryAfterTargetChange(t *testing.T) {
	f := setup(t, 1)
	must(t, f.RunOnce(ctx))
	before := f.completed(1)
	s, e := f.DB.Source(1)
	must(t, e)
	s.TargetDir = filepath.Join(f.dir, "新目录")
	must(t, os.Mkdir(s.TargetDir, 0700))
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&s) }))
	f.restart()
	if after := f.completed(1); after.FinalPath != before.FinalPath {
		t.Fatal("迁移后错误修改了历史归档", after)
	}
}

func TestSoftPauseAndFlood(t *testing.T) {
	f := setup(t, 2)
	f.m.DownloadHook = func(c context.Context, _ string, _ engine.DownloadBatchRequest, _ func(engine.TaskProgress)) (engine.DownloadBatchResult, error) {
		must(t, f.PauseTask(ctx, 1, false))
		if c.Err() != nil {
			t.Fatal("软暂停中断下载")
		}
		return engine.DownloadBatchResult{}, &engine.FloodWaitError{Wait: 1}
	}
	if f.RunOnce(ctx) == nil || f.task(1).PauseReason != "user" || f.task(2).RetryCount != 0 {
		t.Fatal(f.task(1), f.task(2))
	}
}

func TestVolumeAndCollisionBudget(t *testing.T) {
	f := setup(t, 1)
	s := store.Source{AccountID: 42, PeerKey: "user:1", MediaMode: "flat", TargetDir: f.dir, Title: "同号"}
	must(t, f.DB.Write(ctx, func(tx *store.Tx) error { return tx.SaveSource(&s) }))
	_, e := f.DB.EnqueueOrRetryTx(ctx, store.EnqueueRequest{Task: store.Task{AccountID: 42, SourceID: s.ID, PeerKey: s.PeerKey, MsgID: 2, FileSize: 1024}})
	must(t, e)
	r, e := f.claim(ctx)
	must(t, e)
	if len(r.Items) != 1 {
		t.Fatal(r)
	}
	f = setup(t, 2)
	f.Hooks.Space = func(p string) (Volume, error) {
		if p == f.tmp {
			return Volume{ID: 1, Free: 1 << 40}, nil
		}
		return Volume{ID: 2, Free: f.Reserve + mediaAllowance + 1024}, nil
	}
	r, e = f.claim(ctx)
	must(t, e)
	if len(r.Items) != 1 {
		t.Fatal(r)
	}
	f = setup(t, 1)
	f.Hooks.Publish = func(src, dst string) error {
		if filepath.Dir(src) != filepath.Dir(dst) {
			return syscall.EXDEV
		}
		return noReplace(src, dst)
	}
	must(t, f.RunOnce(ctx))
	f.completed(1)
}

func TestF15KilledPublisherRestart(t *testing.T) {
	if os.Getenv("TG_KILL_PUBLISHER") == "1" {
		root := os.Getenv("TG_ROOT")
		db, e := store.Open(filepath.Join(root, "data.db"))
		must(t, e)
		s, e := engine.NewSessions(ctx, mock.New(), false)
		must(t, e)
		d := New(db, s, root, []string{filepath.Join(root, "library")})
		d.Reserve = 1 << 20
		d.Hooks.AfterRename = func(store.Task) error { p, e := os.FindProcess(os.Getpid()); must(t, e); return p.Kill() }
		t.Fatal(d.RunOnce(ctx))
	}
	f := setup(t, 1)
	cmd := exec.Command(os.Args[0], "-test.run=^TestF15KilledPublisherRestart$")
	cmd.Env = append(os.Environ(), "TG_KILL_PUBLISHER=1", "TG_ROOT="+filepath.Dir(f.path))
	if cmd.Run() == nil || f.task(1).PublishState != "intent_persisted" {
		t.Fatal("未在发布后终止进程")
	}
	f.restart()
	f.completed(1)
	must(t, f.RunOnce(ctx))
	if f.task(1).AttemptID != 1 {
		t.Fatal("重启后重复下载")
	}
}
