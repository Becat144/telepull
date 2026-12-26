package store

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestV25MigrationIdempotent(t *testing.T) {
	s := openTest(t)
	check(t, s.Migrate())
	check(t, s.Migrate())
	var version int
	check(t, s.reader.Get(&version, "PRAGMA user_version"))
	if version != len(migrations) {
		t.Fatalf("版本 %d != %d", version, len(migrations))
	}
	for _, table := range []string{"plans", "plan_items", "plan_commits", "jobs", "quota_reservations", "completion_actions",
		"reply_watches", "task_origins", "catalog_items", "catalog_decisions", "message_revisions", "command_receipts",
		"source_health", "assets", "asset_links", "fingerprints", "similar_pairs", "skip_events", "rule_templates",
		"source_rule_history", "ad_templates", "media_probe", "asset_derivatives", "subtitle_candidates", "storage_pools",
		"pool_members", "trash_entries", "retention_exclusions", "remote_objects", "proxy_failover_events", "node_samples",
		"asset_checks", "repairs", "transfer_events", "stats_hourly", "report_deliveries", "recovery_state"} {
		var name string
		check(t, s.reader.Get(&name, "SELECT name FROM sqlite_master WHERE type='table' AND name=?", table))
	}
}

func TestV25AssetBackfillIdempotent(t *testing.T) {
	s := openTest(t)
	check(t, s.Write(ctx, func(tx *Tx) error {
		for _, d := range []Downloaded{
			{AccountID: 1, PeerKey: "channel:1", MsgID: 1, FinalPath: "/vol1/a.mp4", FileSize: 100, FileSHA256: "aa"},
			{AccountID: 1, PeerKey: "channel:1", MsgID: 2, FinalPath: "https://drive.example/x", FileSize: 50},
			{AccountID: 1, PeerKey: "channel:1", MsgID: 3, FinalPath: "", FileSize: 10},
		} {
			v := d
			if err := tx.SaveDownloaded(&v); err != nil {
				return err
			}
		}
		return nil
	}))
	for i := 0; i < 2; i++ {
		check(t, s.Write(ctx, func(tx *Tx) error {
			_, err := tx.db.Exec(v25AssetBackfill)
			return err
		}))
	}
	var assets, links int
	check(t, s.reader.Get(&assets, "SELECT count(*) FROM assets"))
	check(t, s.reader.Get(&links, "SELECT count(*) FROM asset_links"))
	if assets != 1 || links != 1 {
		t.Fatalf("回填应只收录本地文件且不重复，assets=%d links=%d", assets, links)
	}
	var size int64
	var sha string
	check(t, s.reader.Get(&size, "SELECT size FROM assets WHERE final_path='/vol1/a.mp4'"))
	check(t, s.reader.Get(&sha, "SELECT sha256 FROM assets WHERE final_path='/vol1/a.mp4'"))
	if size != 100 || sha != "aa" {
		t.Fatalf("回填字段错误 size=%d sha=%s", size, sha)
	}
}

func TestV25SourceScopeAndTaskColumns(t *testing.T) {
	s := openTest(t)
	src := Source{AccountID: 1, PeerKey: "channel:9", Enabled: true}
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.SaveSource(&src) }))
	got, err := s.Source(src.ID)
	check(t, err)
	if got.ScopeJSON != "{}" || got.AdPolicyJSON != "{}" {
		t.Fatalf("空 scope/ad_policy 应默认 {}：%q %q", got.ScopeJSON, got.AdPolicyJSON)
	}
	got.ScopeJSON = `{"topic_ids":[7]}`
	got.AdPolicyJSON = `{"mode":"review"}`
	check(t, s.Write(ctx, func(tx *Tx) error { return tx.SaveSource(&got) }))
	got, err = s.Source(src.ID)
	check(t, err)
	if got.ScopeJSON != `{"topic_ids":[7]}` || got.AdPolicyJSON != `{"mode":"review"}` {
		t.Fatalf("scope/ad_policy 未持久化：%q %q", got.ScopeJSON, got.AdPolicyJSON)
	}

	first := Task{AccountID: 1, SourceID: src.ID, PeerKey: "channel:9", MsgID: 11, FileSize: 100, IntakeID: "intake-1", CodecHint: "hevc", PoolID: 3}
	firstID, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: first})
	check(t, err)
	a, err := s.Task(firstID)
	check(t, err)
	if a.ManualRank != 1024 || a.IntakeID != "intake-1" || a.CodecHint != "hevc" || a.PoolID != 3 {
		t.Fatalf("新任务列未持久化：%+v", a)
	}
	second := Task{AccountID: 1, SourceID: src.ID, PeerKey: "channel:9", MsgID: 12, FileSize: 100, ManualRank: 55}
	secondID, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: second})
	check(t, err)
	b, err := s.Task(secondID)
	check(t, err)
	if b.ManualRank != 55 {
		t.Fatalf("显式 manual_rank 应保留：%d", b.ManualRank)
	}
	third := Task{AccountID: 1, SourceID: src.ID, PeerKey: "channel:9", MsgID: 13, FileSize: 100}
	thirdID, err := s.EnqueueOrRetryTx(ctx, EnqueueRequest{Task: third})
	check(t, err)
	c, err := s.Task(thirdID)
	check(t, err)
	if c.ManualRank != 2048 {
		t.Fatalf("自动 manual_rank 应为 max+1024：%d", c.ManualRank)
	}
	for _, reason := range []string{"codec_review", "network_error"} {
		check(t, s.Write(ctx, func(tx *Tx) error { return tx.Pause(c.Fence(), reason) }))
		check(t, s.Write(ctx, func(tx *Tx) error { return tx.ResumeTask(c.Fence(), reason) }))
	}
}

func TestV25PlanCommitIdempotency(t *testing.T) {
	s := openTest(t)
	plan := Plan{AccountID: 1, Kind: "selection", PayloadJSON: `{"source_id":9}`}
	check(t, s.CreatePlan(ctx, &plan, []PlanItem{{ItemKey: "i1", Version: "v1", Selected: true}, {ItemKey: "i2"}}))
	items, err := s.ListPlanItems(plan.ID)
	check(t, err)
	if len(items) != 2 || !items[0].Selected {
		t.Fatalf("计划条目错误 %+v", items)
	}
	calls := 0
	apply := func(tx *Tx) (any, error) {
		calls++
		return M2{"added": 1}, nil
	}
	req := PlanCommitRequest{AccountID: 1, Kind: "selection", RequestID: "r1", RequestHash: "hash-1", PlanID: plan.ID, Revision: plan.Revision}
	body, err := s.CommitPlanIdempotent(ctx, req, apply)
	check(t, err)
	if calls != 1 || string(body) != `{"added":1}` {
		t.Fatalf("首次提交错误 calls=%d body=%s", calls, body)
	}
	body, err = s.CommitPlanIdempotent(ctx, req, apply)
	check(t, err)
	if calls != 1 || string(body) != `{"added":1}` {
		t.Fatalf("重放应返回缓存回执 calls=%d body=%s", calls, body)
	}
	conflict := req
	conflict.RequestHash = "hash-2"
	if _, err = s.CommitPlanIdempotent(ctx, conflict, apply); !errors.Is(err, ErrPlanConflict) {
		t.Fatalf("同号异参应 409：%v", err)
	}
	stale := req
	stale.RequestID = "r2"
	stale.Revision = plan.Revision + 1
	if _, err = s.CommitPlanIdempotent(ctx, stale, apply); !errors.Is(err, ErrPlanRevision) {
		t.Fatalf("版本不符应拒绝：%v", err)
	}
	expired := Plan{AccountID: 1, Kind: "selection", ExpiresAt: time.Now().Add(-time.Minute).Unix()}
	check(t, s.CreatePlan(ctx, &expired, nil))
	expReq := PlanCommitRequest{AccountID: 1, Kind: "selection", RequestID: "r3", RequestHash: "h", PlanID: expired.ID}
	if _, err = s.CommitPlanIdempotent(ctx, expReq, apply); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("过期计划应 410：%v", err)
	}
	missing := expReq
	missing.RequestID = "r4"
	missing.PlanID = "missing-plan"
	if _, err = s.CommitPlanIdempotent(ctx, missing, apply); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("计划消失应 410：%v", err)
	}
	if calls != 1 {
		t.Fatalf("失败提交不应执行 apply：calls=%d", calls)
	}
}

type M2 = map[string]any

func TestV25JobsLifecycle(t *testing.T) {
	s := openTest(t)
	job := Job{AccountID: 1, Kind: "catalog_sync", DedupeKey: "src:9"}
	check(t, s.CreateJob(ctx, &job))
	dup := Job{AccountID: 1, Kind: "catalog_sync", DedupeKey: "src:9"}
	if err := s.CreateJob(ctx, &dup); !errors.Is(err, ErrJobConflict) || dup.ID != job.ID {
		t.Fatalf("活跃同键应复用作业：%v %s", err, dup.ID)
	}
	check(t, s.UpdateJobProgress(ctx, job.ID, 40, "cursor-1"))
	got, err := s.GetJob(job.ID)
	check(t, err)
	if got.Progress != 40 || got.Cursor != "cursor-1" {
		t.Fatalf("进度未更新 %+v", got)
	}
	items, total, err := s.ListJobs(1, "", "", 10, 0)
	check(t, err)
	if total != 1 || len(items) != 1 {
		t.Fatalf("列表错误 total=%d", total)
	}
	check(t, s.CompleteJob(ctx, job.ID, map[string]any{"indexed": 5}))
	got, err = s.GetJob(job.ID)
	check(t, err)
	if got.State != "completed" || got.Progress != 100 {
		t.Fatalf("完成状态错误 %+v", got)
	}
	var result struct{ Indexed int }
	check(t, json.Unmarshal([]byte(got.ResultJSON), &result))
	if result.Indexed != 5 {
		t.Fatalf("结果错误 %s", got.ResultJSON)
	}
	if _, err = s.CancelJob(ctx, job.ID); !errors.Is(err, ErrJobTerminal) {
		t.Fatalf("终态取消应拒绝：%v", err)
	}
	next := Job{AccountID: 1, Kind: "catalog_sync", DedupeKey: "src:9"}
	check(t, s.CreateJob(ctx, &next))
	cancelled, err := s.CancelJob(ctx, next.ID)
	check(t, err)
	if cancelled.State != "cancelled" {
		t.Fatalf("取消失败 %+v", cancelled)
	}
	failJob := Job{AccountID: 1, Kind: "probe"}
	check(t, s.CreateJob(ctx, &failJob))
	check(t, s.FailJob(ctx, failJob.ID, "ffmpeg_missing", "探测失败"))
	got, err = s.GetJob(failJob.ID)
	check(t, err)
	if got.State != "failed" || got.ErrorCode != "ffmpeg_missing" {
		t.Fatalf("失败状态错误 %+v", got)
	}
}
