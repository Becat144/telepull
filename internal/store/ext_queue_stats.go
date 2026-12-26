package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Wave 2A-1：分时段调度、每日额度、剩余时间预估、智能并发与传输统计的共用存储逻辑。

const (
	ScheduleKey    = "schedule_v1"
	QuotaKey       = "quota_v1"
	AccountBpsKey  = "bandwidth_account_v1"
	GlobalBpsKey   = "bandwidth_global_v1"
	AdaptiveKey    = "adaptive_concurrency_v1"
	ClaimGateKey   = "claim_paused_v1"
	quotaOversized = "quota_oversized_v1"
)

var (
	ErrQuotaExceeded  = errors.New("今日下载额度已用尽")
	ErrQuotaOversized = errors.New("单文件超过整日额度预算")
)

// ---------- #01 分时段下载 ----------

type ScheduleSlot struct {
	Weekday  int    `json:"weekday"`
	StartMin int    `json:"start_min"`
	EndMin   int    `json:"end_min"`
	Mode     string `json:"mode"`
	Limit    int    `json:"limit,omitempty"`
	MaxBPS   int64  `json:"max_bps,omitempty"`
}

type ScheduleConfig struct {
	Enabled  bool           `json:"enabled"`
	Timezone string         `json:"timezone"`
	Slots    []ScheduleSlot `json:"slots"`
}

type EffectiveSchedule struct {
	Timezone       string `json:"timezone"`
	NowLocal       string `json:"now_local"`
	Mode           string `json:"mode"`
	EffectiveLimit int    `json:"effective_limit"`
	EffectiveBPS   int64  `json:"effective_bps"`
	NextChangeAt   *int64 `json:"next_change_at"`
	PauseReason    string `json:"pause_reason"`
	ManualPaused   bool   `json:"manual_paused"`
}

func scheduleLocation(tz string) (*time.Location, error) {
	if tz == "" || tz == "Local" {
		return time.Local, nil
	}
	return time.LoadLocation(tz)
}

// Normalize 校验时区与时段，自动拆分跨午夜片段并拒绝同一星期内的重叠区间。
func (c *ScheduleConfig) Normalize() error {
	if c.Timezone == "" {
		c.Timezone = "Local"
	}
	if _, err := scheduleLocation(c.Timezone); err != nil {
		return errors.New("时区无效，请使用 IANA 时区名称（如 Asia/Shanghai）")
	}
	var split []ScheduleSlot
	for _, s := range c.Slots {
		if s.Weekday < 0 || s.Weekday > 6 {
			return errors.New("星期取值必须在 0（周日）到 6（周六）之间")
		}
		if s.StartMin < 0 || s.StartMin >= 1440 || s.EndMin < 0 || s.EndMin > 1440 {
			return errors.New("时段分钟数必须在 [0,1440] 范围内")
		}
		if s.StartMin == s.EndMin {
			return errors.New("时段起止时间不能相同")
		}
		switch s.Mode {
		case "full", "limited", "paused":
		default:
			return errors.New("时段模式无效，仅支持 full、limited 或 paused")
		}
		if s.Limit < 0 || s.MaxBPS < 0 {
			return errors.New("时段并发与限速不能为负数")
		}
		if s.EndMin < s.StartMin {
			// 跨午夜拆成当日 [start,1440) 与次日 [0,end)。
			head := s
			head.EndMin = 1440
			split = append(split, head)
			if s.EndMin > 0 {
				tail := s
				tail.Weekday = (s.Weekday + 1) % 7
				tail.StartMin = 0
				split = append(split, tail)
			}
			continue
		}
		split = append(split, s)
	}
	byDay := map[int][]ScheduleSlot{}
	for _, s := range split {
		byDay[s.Weekday] = append(byDay[s.Weekday], s)
	}
	for day, slots := range byDay {
		sort.Slice(slots, func(i, j int) bool { return slots[i].StartMin < slots[j].StartMin })
		for i := 1; i < len(slots); i++ {
			if slots[i].StartMin < slots[i-1].EndMin {
				return fmt.Errorf("星期 %d 的时段存在重叠，请调整后保存", day)
			}
		}
		byDay[day] = slots
	}
	c.Slots = split
	return nil
}

func (r queries) Schedule() (ScheduleConfig, error) {
	cfg := ScheduleConfig{Timezone: "Local", Slots: []ScheduleSlot{}}
	row, err := r.Setting(ScheduleKey)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal([]byte(row.Value), &cfg) != nil {
		return cfg, errors.New("分时段配置损坏，请重新保存")
	}
	if cfg.Slots == nil {
		cfg.Slots = []ScheduleSlot{}
	}
	return cfg, nil
}

func (tx *Tx) SaveSchedule(c ScheduleConfig) (ScheduleConfig, error) {
	if err := c.Normalize(); err != nil {
		return c, err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	return c, tx.SaveSetting(Setting{Key: ScheduleKey, Value: string(data)})
}

// effectiveAt 计算指定时刻的生效策略；启用后未覆盖的时段默认停止领取。
func (c ScheduleConfig) effectiveAt(t time.Time) (string, int, int64) {
	if !c.Enabled {
		return "full", 0, 0
	}
	loc, err := scheduleLocation(c.Timezone)
	if err != nil {
		return "full", 0, 0
	}
	local := t.In(loc)
	minute := local.Hour()*60 + local.Minute()
	weekday := int(local.Weekday())
	for _, s := range c.Slots {
		if s.Weekday == weekday && minute >= s.StartMin && minute < s.EndMin {
			return s.Mode, s.Limit, s.MaxBPS
		}
	}
	return "paused", 0, 0
}

func (c ScheduleConfig) Effective(now time.Time, manualPaused bool) EffectiveSchedule {
	loc, err := scheduleLocation(c.Timezone)
	if err != nil {
		loc = time.Local
	}
	mode, limit, bps := c.effectiveAt(now)
	out := EffectiveSchedule{
		Timezone: c.Timezone, NowLocal: now.In(loc).Format(time.RFC3339),
		Mode: mode, EffectiveLimit: limit, EffectiveBPS: bps, ManualPaused: manualPaused,
	}
	if mode == "paused" && c.Enabled {
		out.PauseReason = "schedule"
	}
	if manualPaused {
		out.Mode = "paused"
		out.PauseReason = "manual"
	}
	if c.Enabled {
		// 逐分钟边界扫描未来 8 天，找到策略首次变化的时刻。
		local := now.In(loc)
		dayStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		var candidates []time.Time
		for offset := 0; offset <= 8; offset++ {
			day := dayStart.AddDate(0, 0, offset)
			weekday := int(day.Weekday())
			for _, s := range c.Slots {
				if s.Weekday != weekday {
					continue
				}
				candidates = append(candidates, day.Add(time.Duration(s.StartMin)*time.Minute), day.Add(time.Duration(s.EndMin)*time.Minute))
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].Before(candidates[j]) })
		for _, cand := range candidates {
			if !cand.After(now) {
				continue
			}
			m2, l2, b2 := c.effectiveAt(cand)
			if m2 != mode || l2 != limit || b2 != bps {
				ts := cand.Unix()
				out.NextChangeAt = &ts
				break
			}
		}
	}
	return out
}

func (r queries) EffectiveSchedule(now time.Time, manualPaused bool) (EffectiveSchedule, error) {
	cfg, err := r.Schedule()
	if err != nil {
		return EffectiveSchedule{}, err
	}
	return cfg.Effective(now, manualPaused), nil
}

// ClaimPaused 是独立于手动暂停的领取门禁，供分时段与完成后动作使用。
func (r queries) ClaimPaused() (bool, error) {
	row, err := r.Setting(ClaimGateKey)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.Value == "true", nil
}

func (tx *Tx) SetClaimPaused(on bool) error {
	if !on {
		return tx.DeleteSetting(ClaimGateKey)
	}
	return tx.SaveSetting(Setting{Key: ClaimGateKey, Value: "true"})
}

// ---------- #02 限速配置 ----------

func (r queries) AccountMaxBPS() (int64, error) {
	return readIntSetting(r, AccountBpsKey)
}

func (r queries) GlobalMaxBPS() (int64, error) {
	return readIntSetting(r, GlobalBpsKey)
}

func readIntSetting(r queries, key string) (int64, error) {
	row, err := r.Setting(key)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseInt(strings.TrimSpace(row.Value), 10, 64)
	if err != nil || v < 0 {
		return 0, nil
	}
	return v, nil
}

// SaveGroupSetting 把实例级配置写入工作组内所有账号库，保证子账号本地可读。
func (s *Store) SaveGroupSetting(ctx context.Context, key, value string) error {
	g := s.group
	members := []*Store{s}
	if g != nil {
		g.mu.Lock()
		members = members[:0]
		for m := range g.members {
			members = append(members, m)
		}
		g.mu.Unlock()
	}
	for _, m := range members {
		if err := m.Write(ctx, func(tx *Tx) error { return tx.SaveSetting(Setting{Key: key, Value: value}) }); err != nil {
			return err
		}
	}
	return nil
}

// MinNonZero 返回非零上限中的最小值，均为零表示不限速。
func MinNonZero(values ...int64) int64 {
	var out int64
	for _, v := range values {
		if v > 0 && (out == 0 || v < out) {
			out = v
		}
	}
	return out
}

// ---------- #08 每日下载额度 ----------

type QuotaConfig struct {
	Enabled        bool  `json:"enabled"`
	MaxFilesPerDay int64 `json:"max_files_per_day"`
	MaxBytesPerDay int64 `json:"max_bytes_per_day"`
}

type QuotaUsage struct {
	Enabled          bool   `json:"enabled"`
	Day              string `json:"day"`
	MaxFiles         int64  `json:"max_files"`
	MaxBytes         int64  `json:"max_bytes"`
	SettledFiles     int64  `json:"settled_files"`
	SettledBytes     int64  `json:"settled_bytes"`
	ReservedFiles    int64  `json:"reserved_files"`
	ReservedBytes    int64  `json:"reserved_bytes"`
	RemainingFiles   *int64 `json:"remaining_files"`
	RemainingBytes   *int64 `json:"remaining_bytes"`
	OversizedSkipped int64  `json:"oversized_skipped"`
	NextResetAt      int64  `json:"next_reset_at"`
}

func (r queries) Quota() (QuotaConfig, error) {
	var cfg QuotaConfig
	row, err := r.Setting(QuotaKey)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal([]byte(row.Value), &cfg) != nil {
		return QuotaConfig{}, errors.New("额度配置损坏，请重新保存")
	}
	return cfg, nil
}

func (tx *Tx) SaveQuota(c QuotaConfig) (QuotaConfig, error) {
	if c.MaxFilesPerDay < 0 || c.MaxBytesPerDay < 0 {
		return c, errors.New("额度上限不能为负数")
	}
	data, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	return c, tx.SaveSetting(Setting{Key: QuotaKey, Value: string(data)})
}

// QuotaDay 使用调度时区的本地日期记账。
func (r queries) QuotaDay(now time.Time) (string, int64, error) {
	cfg, err := r.Schedule()
	if err != nil {
		return "", 0, err
	}
	loc, err := scheduleLocation(cfg.Timezone)
	if err != nil {
		loc = time.Local
	}
	local := now.In(loc)
	day := local.Format("2006-01-02")
	next := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
	return day, next.Unix(), nil
}

type quotaTotals struct {
	SettledFiles  int64 `db:"settled_files"`
	SettledBytes  int64 `db:"settled_bytes"`
	ReservedFiles int64 `db:"reserved_files"`
	ReservedBytes int64 `db:"reserved_bytes"`
}

func (r queries) quotaTotals(accountID int64, day string) (quotaTotals, error) {
	return get[quotaTotals](r, `SELECT
		coalesce(sum(CASE WHEN state='settled' THEN 1 ELSE 0 END),0) AS settled_files,
		coalesce(sum(CASE WHEN state='settled' THEN bytes ELSE 0 END),0) AS settled_bytes,
		coalesce(sum(CASE WHEN state='reserved' THEN 1 ELSE 0 END),0) AS reserved_files,
		coalesce(sum(CASE WHEN state='reserved' THEN bytes ELSE 0 END),0) AS reserved_bytes
		FROM quota_reservations WHERE account_id=? AND day=?`, accountID, day)
}

func (r queries) QuotaUsage(now time.Time, accountID int64) (QuotaUsage, error) {
	cfg, err := r.Quota()
	if err != nil {
		return QuotaUsage{}, err
	}
	day, next, err := r.QuotaDay(now)
	if err != nil {
		return QuotaUsage{}, err
	}
	totals, err := r.quotaTotals(accountID, day)
	if err != nil {
		return QuotaUsage{}, err
	}
	out := QuotaUsage{
		Enabled: cfg.Enabled, Day: day, MaxFiles: cfg.MaxFilesPerDay, MaxBytes: cfg.MaxBytesPerDay,
		SettledFiles: totals.SettledFiles, SettledBytes: totals.SettledBytes,
		ReservedFiles: totals.ReservedFiles, ReservedBytes: totals.ReservedBytes,
		NextResetAt: next,
	}
	if cfg.Enabled {
		if cfg.MaxFilesPerDay > 0 {
			v := max(cfg.MaxFilesPerDay-totals.SettledFiles-totals.ReservedFiles, 0)
			out.RemainingFiles = &v
		}
		if cfg.MaxBytesPerDay > 0 {
			v := max(cfg.MaxBytesPerDay-totals.SettledBytes-totals.ReservedBytes, 0)
			out.RemainingBytes = &v
		}
	}
	out.OversizedSkipped, _ = r.quotaOversizedCount(day)
	return out, nil
}

func (r queries) quotaOversizedCount(day string) (int64, error) {
	row, err := r.Setting(quotaOversized)
	if err != nil {
		return 0, err
	}
	var v struct {
		Day   string `json:"day"`
		Count int64  `json:"count"`
	}
	if json.Unmarshal([]byte(row.Value), &v) != nil || v.Day != day {
		return 0, nil
	}
	return v.Count, nil
}

func (tx *Tx) BumpQuotaOversized(day string) error {
	n, _ := tx.quotaOversizedCount(day)
	data, _ := json.Marshal(struct {
		Day   string `json:"day"`
		Count int64  `json:"count"`
	}{day, n + 1})
	return tx.SaveSetting(Setting{Key: quotaOversized, Value: string(data)})
}

// QuotaRoom 返回当前剩余额度；enabled=false 表示不限量。
func (r queries) QuotaRoom(accountID int64, day string) (filesRoom, bytesRoom int64, maxBytes int64, enabled bool, err error) {
	cfg, err := r.Quota()
	if err != nil || !cfg.Enabled {
		return 0, 0, 0, false, err
	}
	totals, err := r.quotaTotals(accountID, day)
	if err != nil {
		return 0, 0, 0, true, err
	}
	filesRoom, bytesRoom = -1, -1
	if cfg.MaxFilesPerDay > 0 {
		filesRoom = max(cfg.MaxFilesPerDay-totals.SettledFiles-totals.ReservedFiles, 0)
	}
	if cfg.MaxBytesPerDay > 0 {
		bytesRoom = max(cfg.MaxBytesPerDay-totals.SettledBytes-totals.ReservedBytes, 0)
	}
	return filesRoom, bytesRoom, cfg.MaxBytesPerDay, true, nil
}

// ReserveQuota 在领取事务内预留额度；重试沿用已有预留，超限返回哨兵错误。
func (tx *Tx) ReserveQuota(accountID int64, day string, taskID, size int64) error {
	cfg, err := tx.Quota()
	if err != nil || !cfg.Enabled {
		return err
	}
	var existing QuotaReservation
	err = tx.db.Get(&existing, "SELECT * FROM quota_reservations WHERE account_id=? AND task_id=? ORDER BY generation DESC LIMIT 1", accountID, taskID)
	if err == nil && existing.State == "reserved" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if size <= 0 && cfg.MaxBytesPerDay > 0 {
		return ErrQuotaExceeded
	}
	if cfg.MaxBytesPerDay > 0 && size > cfg.MaxBytesPerDay {
		return ErrQuotaOversized
	}
	totals, err := tx.quotaTotals(accountID, day)
	if err != nil {
		return err
	}
	if cfg.MaxFilesPerDay > 0 && totals.SettledFiles+totals.ReservedFiles+1 > cfg.MaxFilesPerDay {
		return ErrQuotaExceeded
	}
	if cfg.MaxBytesPerDay > 0 && totals.SettledBytes+totals.ReservedBytes+size > cfg.MaxBytesPerDay {
		return ErrQuotaExceeded
	}
	gen := existing.Generation + 1
	_, err = tx.db.Exec(`INSERT INTO quota_reservations(account_id,day,task_id,generation,bytes,state)
		VALUES(?,?,?,?,?,'reserved') ON CONFLICT(account_id,task_id,generation) DO UPDATE SET bytes=excluded.bytes,state='reserved',updated_at=unixepoch()`,
		accountID, day, taskID, gen, size)
	return err
}

// HasQuotaReservation 判断任务是否已有在途预留（重试沿用，不重复计费）。
func (r queries) HasQuotaReservation(taskID int64) (bool, error) {
	return get[bool](r, "SELECT EXISTS(SELECT 1 FROM quota_reservations WHERE task_id=? AND state='reserved')", taskID)
}

func (tx *Tx) SettleQuota(taskID int64) error {
	_, err := tx.db.Exec("UPDATE quota_reservations SET state='settled',updated_at=unixepoch() WHERE task_id=? AND state='reserved'", taskID)
	return err
}

func (tx *Tx) ReleaseQuota(taskID int64) error {
	_, err := tx.db.Exec("UPDATE quota_reservations SET state='released',updated_at=unixepoch() WHERE task_id=? AND state='reserved'", taskID)
	return err
}

// ReconcileQuota 按任务当前状态对账预留，覆盖重启与异常退出。
func (s *Store) ReconcileQuota(ctx context.Context) error {
	return s.Write(ctx, func(tx *Tx) error {
		return tx.exec(`UPDATE quota_reservations SET state=CASE
			WHEN (SELECT status FROM download_tasks WHERE id=quota_reservations.task_id)='completed' THEN 'settled'
			ELSE 'released' END, updated_at=unixepoch()
			WHERE state='reserved' AND (SELECT status FROM download_tasks WHERE id=quota_reservations.task_id) NOT IN ('pending','downloading','moving','paused')`)
	})
}

// ReconcileTransferEvents 为恢复等旁路完成/失败的任务补记终态事件与进度字节，业务键幂等。
func (s *Store) ReconcileTransferEvents(ctx context.Context) error {
	type pendingTerminal struct {
		Task
		Event string `db:"event"`
	}
	rows, err := list[pendingTerminal](s.queries, `SELECT download_tasks.*, CASE status WHEN 'completed' THEN 'completed' ELSE 'failed' END AS event
		FROM download_tasks WHERE status IN ('completed','failed') AND NOT EXISTS(
		SELECT 1 FROM transfer_events e WHERE e.account_id=download_tasks.account_id AND e.task_id=download_tasks.id
		AND e.event IN ('completed','failed')) ORDER BY id DESC LIMIT 200`)
	if err != nil || len(rows) == 0 {
		return err
	}
	err = s.Write(ctx, func(tx *Tx) error {
		for _, row := range rows {
			kind := "download"
			if driveRemotePath(row.FinalPath) {
				kind = "upload"
			}
			if err := tx.RecordTransferTerminal(row.Task, kind, row.Event); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 恢复路径不经进度回调，这里按最终字节数与已记录增量的差值补记。
	type progressRow struct {
		Task
		Recorded int64 `db:"recorded"`
	}
	pRows, err := list[progressRow](s.queries, `SELECT download_tasks.*,
		coalesce((SELECT sum(bytes) FROM transfer_events e WHERE e.account_id=download_tasks.account_id
		AND e.task_id=download_tasks.id AND e.attempt_id=download_tasks.attempt_id AND e.event='progress'),0) AS recorded
		FROM download_tasks WHERE status IN ('completed','downloading','moving') AND downloaded_bytes>0`)
	if err != nil || len(pRows) == 0 {
		return err
	}
	return s.Write(ctx, func(tx *Tx) error {
		for _, row := range pRows {
			delta := row.DownloadedBytes - row.Recorded
			if delta <= 0 {
				continue
			}
			kind := "download"
			if driveRemotePath(row.FinalPath) || driveRemotePath(row.IntendedFinalPath) {
				kind = "upload"
			}
			if err := tx.RecordTransferProgress(row.Task, kind, row.DownloadedBytes, delta); err != nil {
				return err
			}
		}
		return nil
	})
}

func driveRemotePath(p string) bool {
	return strings.Contains(p, "://")
}

// ---------- #05 剩余时间预估 ----------

type QueueEstimate struct {
	RemainingBytes   int64   `json:"remaining_bytes"`
	UnknownSizeCount int64   `json:"unknown_size_count"`
	PendingCount     int64   `json:"pending_count"`
	DownloadingCount int64   `json:"downloading_count"`
	MovingCount      int64   `json:"moving_count"`
	SmoothBPS        float64 `json:"smooth_bps"`
	ETASec           *int64  `json:"eta_sec"`
	FinishAt         *int64  `json:"finish_at"`
	StatusReason     string  `json:"status_reason"`
}

type estimateSampler struct {
	mu       sync.Mutex
	lastAt   time.Time
	prev     map[int64]int64 // 任务 -> 上次采样字节（含代次校验）
	attempts map[int64]int64
	smooth   float64
	samples  int
}

var estimateSamplers sync.Map // *Store -> *estimateSampler

// QueueEstimate 汇总可执行任务剩余体积，并按 5 秒正增量采样做 1 分钟指数平滑。
func (s *Store) QueueEstimate(now time.Time) (QueueEstimate, error) {
	var out QueueEstimate
	row, err := get[struct {
		Remaining   int64 `db:"remaining"`
		Unknown     int64 `db:"unknown"`
		Pending     int64 `db:"pending"`
		Downloading int64 `db:"downloading"`
		Moving      int64 `db:"moving"`
	}](s.queries, `SELECT
		coalesce(sum(CASE WHEN status IN ('pending','downloading') THEN max(0,file_size-downloaded_bytes) ELSE 0 END),0) AS remaining,
		coalesce(sum(CASE WHEN status IN ('pending','downloading') AND file_size<=0 THEN 1 ELSE 0 END),0) AS unknown,
		coalesce(sum(status='pending'),0) AS pending,
		coalesce(sum(status='downloading'),0) AS downloading,
		coalesce(sum(status='moving'),0) AS moving
		FROM download_tasks WHERE status IN ('pending','downloading','moving')`)
	if err != nil {
		return out, err
	}
	out.RemainingBytes, out.UnknownSizeCount = row.Remaining, row.Unknown
	out.PendingCount, out.DownloadingCount, out.MovingCount = row.Pending, row.Downloading, row.Moving

	v, _ := estimateSamplers.LoadOrStore(s, &estimateSampler{prev: map[int64]int64{}, attempts: map[int64]int64{}})
	sp := v.(*estimateSampler)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.lastAt.IsZero() || now.Sub(sp.lastAt) >= 5*time.Second {
		transfers, err := s.Transfers()
		if err != nil {
			return out, err
		}
		attempts := map[int64]int64{}
		for _, t := range transfers {
			a, err := s.Task(t.ID)
			if err == nil {
				attempts[t.ID] = a.AttemptID
			}
		}
		var delta int64
		seen := map[int64]bool{}
		for _, t := range transfers {
			seen[t.ID] = true
			prev, ok := sp.prev[t.ID]
			if !ok || sp.attempts[t.ID] != attempts[t.ID] || t.Downloaded < prev {
				// 新任务或跨重试：重置基线，本次不计增量。
				sp.prev[t.ID] = t.Downloaded
				sp.attempts[t.ID] = attempts[t.ID]
				continue
			}
			if t.Downloaded > prev {
				delta += t.Downloaded - prev
			}
			sp.prev[t.ID] = t.Downloaded
		}
		for id := range sp.prev {
			if !seen[id] {
				delete(sp.prev, id)
				delete(sp.attempts, id)
			}
		}
		if !sp.lastAt.IsZero() {
			elapsed := now.Sub(sp.lastAt).Seconds()
			if elapsed > 0 && delta > 0 {
				instant := float64(delta) / elapsed
				if sp.samples == 0 {
					sp.smooth = instant
				} else {
					alpha := 1 - math.Exp(-elapsed/60)
					sp.smooth = sp.smooth*(1-alpha) + instant*alpha
				}
				sp.samples++
			}
		}
		sp.lastAt = now
	}
	out.SmoothBPS = sp.smooth
	switch {
	case out.PendingCount+out.DownloadingCount+out.MovingCount == 0:
		out.StatusReason = "队列已清空"
	case out.DownloadingCount == 0:
		out.StatusReason = "当前没有正在传输的任务"
	case sp.samples < 3:
		out.StatusReason = "速度样本不足，至少需要 3 个有效采样"
	case sp.smooth <= 0:
		out.StatusReason = "最近没有有效传输增量"
	default:
		if out.RemainingBytes > 0 {
			eta := int64(math.Ceil(float64(out.RemainingBytes) / sp.smooth))
			finish := now.Unix() + eta
			out.ETASec, out.FinishAt = &eta, &finish
			out.StatusReason = "ok"
		} else {
			out.StatusReason = "剩余体积未知或已全部传输"
		}
	}
	if out.UnknownSizeCount > 0 && out.StatusReason == "ok" {
		out.StatusReason = "存在未知大小任务，预估仅供参考"
	}
	return out, nil
}

// ---------- #43 智能并发调节 ----------

type AdaptiveView struct {
	Enabled          bool   `json:"enabled"`
	MinLimit         int    `json:"min_limit"`
	MaxLimit         int    `json:"max_limit"`
	CurrentLimit     int    `json:"current_limit"`
	NextRecommended  int    `json:"next_recommended"`
	Reason           string `json:"reason"`
	NextEvaluationAt int64  `json:"next_evaluation_at"`
}

type adaptiveState struct {
	Enabled       bool    `json:"enabled"`
	Min           int     `json:"min"`
	Max           int     `json:"max"`
	Current       int     `json:"current"`
	Healthy       int     `json:"healthy"`
	LastBPS       float64 `json:"last_bps"`
	CooldownUntil int64   `json:"cooldown_until"`
	Reason        string  `json:"reason"`
	NextEval      int64   `json:"next_eval"`
}

func defaultAdaptive() adaptiveState {
	return adaptiveState{Min: 1, Max: 4, Current: 1, Reason: "未启用自动调节"}
}

func (st adaptiveState) view() AdaptiveView {
	return AdaptiveView{
		Enabled: st.Enabled, MinLimit: st.Min, MaxLimit: st.Max,
		CurrentLimit: st.Current, NextRecommended: st.Current,
		Reason: st.Reason, NextEvaluationAt: st.NextEval,
	}
}

func (r queries) adaptiveState() (adaptiveState, error) {
	st := defaultAdaptive()
	row, err := r.Setting(AdaptiveKey)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if json.Unmarshal([]byte(row.Value), &st) != nil || st.Min < 1 || st.Max < st.Min {
		return defaultAdaptive(), nil
	}
	return st, nil
}

func (r queries) Adaptive() (AdaptiveView, error) {
	st, err := r.adaptiveState()
	return st.view(), err
}

func (tx *Tx) SaveAdaptive(enabled bool, minLimit, maxLimit int) (AdaptiveView, error) {
	if minLimit < 1 || maxLimit < minLimit || maxLimit > 32 {
		return AdaptiveView{}, errors.New("并发上下限无效：需满足 1 ≤ 下限 ≤ 上限 ≤ 32")
	}
	st, err := tx.adaptiveState()
	if err != nil {
		return AdaptiveView{}, err
	}
	st.Enabled, st.Min, st.Max = enabled, minLimit, maxLimit
	st.Current = min(max(st.Current, minLimit), maxLimit)
	if enabled {
		st.Current = minLimit
		st.Healthy = 0
		st.Reason = "从下限起步，观察健康窗口"
	} else {
		st.Reason = "已关闭自动调节，恢复手动并发"
	}
	st.NextEval = time.Now().Unix() + 10
	return st.view(), tx.saveAdaptive(st)
}

func (tx *Tx) saveAdaptive(st adaptiveState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return tx.SaveSetting(Setting{Key: AdaptiveKey, Value: string(data)})
}

// ObserveAdaptive 按 AIMD 更新并发：连续 3 个健康且有余量的窗口加 1，停滞或限流减半并冷却。
func (tx *Tx) ObserveAdaptive(now time.Time, bps float64, stalled, flood, backlog, saturated bool) error {
	st, err := tx.adaptiveState()
	if err != nil || !st.Enabled {
		return err
	}
	st.NextEval = now.Unix() + 10
	switch {
	case stalled || flood:
		st.Current = max(st.Min, st.Current/2)
		st.Healthy = 0
		st.CooldownUntil = now.Unix() + 60
		st.LastBPS = bps
		if flood {
			st.Reason = "触发服务端限流，并发减半并冷却"
		} else {
			st.Reason = "传输停滞，并发减半并冷却"
		}
	case now.Unix() < st.CooldownUntil:
		st.Reason = "冷却期内保持低并发"
	case saturated:
		st.Healthy = 0
		st.Reason = "限速已跑满，不再增加并发"
	case !backlog:
		st.Healthy = 0
		st.Reason = "队列无余量，保持当前并发"
	case bps <= 0:
		st.Healthy = 0
		st.Reason = "窗口内无有效传输，等待恢复"
	default:
		if st.LastBPS > 0 && bps < st.LastBPS*0.9 {
			st.Current = max(st.Min, st.Current-1)
			st.Healthy = 0
			st.Reason = "速度无改善，回退一档"
		} else {
			st.Healthy++
			if st.Healthy >= 3 && st.Current < st.Max {
				st.Current++
				st.Healthy = 0
				st.Reason = "连续健康窗口，尝试加 1"
			} else if st.Current >= st.Max {
				st.Reason = "已达并发上限"
			} else {
				st.Reason = "健康窗口累积中"
			}
		}
		st.LastBPS = bps
	}
	return tx.saveAdaptive(st)
}

// ---------- #47 传输事件与小时聚合 ----------

func hourBucket(at int64) int64 { return at / 3600 * 3600 }

func (tx *Tx) upsertStatsHourly(accountID, sourceID, at int64, kind string, downloaded, uploaded, ingestedFiles, ingestedBytes, success, fail int64) error {
	_, err := tx.db.Exec(`INSERT INTO stats_hourly(account_id,hour_ts,source_id,kind,downloaded_bytes,uploaded_bytes,ingested_files,ingested_bytes,success_count,fail_count)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(account_id,hour_ts,source_id,kind) DO UPDATE SET
		downloaded_bytes=downloaded_bytes+excluded.downloaded_bytes,
		uploaded_bytes=uploaded_bytes+excluded.uploaded_bytes,
		ingested_files=ingested_files+excluded.ingested_files,
		ingested_bytes=ingested_bytes+excluded.ingested_bytes,
		success_count=success_count+excluded.success_count,
		fail_count=fail_count+excluded.fail_count`,
		accountID, hourBucket(at), sourceID, kind, downloaded, uploaded, ingestedFiles, ingestedBytes, success, fail)
	return err
}

// RecordTransferProgress 记录正进度增量；seq 用累计字节保证同一尝试内幂等。
func (tx *Tx) RecordTransferProgress(a Task, kind string, seq, delta int64) error {
	if delta <= 0 {
		return nil
	}
	at := time.Now().Unix()
	res, err := tx.db.Exec(`INSERT OR IGNORE INTO transfer_events(account_id,task_id,generation,attempt_id,kind,event,seq,bytes,at,source_id)
		VALUES(?,?,0,?,?,'progress',?,?,?,?)`, a.AccountID, a.ID, a.AttemptID, kind, seq, delta, at, a.SourceID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	var downloaded, uploaded int64
	if kind == "upload" {
		uploaded = delta
	} else {
		downloaded = delta
	}
	return tx.upsertStatsHourly(a.AccountID, a.SourceID, at, kind, downloaded, uploaded, 0, 0, 0, 0)
}

// RecordTransferTerminal 记录最终完成或最终失败；取消不进入成功率分母。
func (tx *Tx) RecordTransferTerminal(a Task, kind, event string) error {
	if event != "completed" && event != "failed" {
		return errors.New("无效的终态事件")
	}
	at := time.Now().Unix()
	var size int64
	if event == "completed" {
		size = a.FileSize
	}
	res, err := tx.db.Exec(`INSERT OR IGNORE INTO transfer_events(account_id,task_id,generation,attempt_id,kind,event,seq,bytes,at,source_id)
		VALUES(?,?,0,?,?,?,0,?,?,?)`, a.AccountID, a.ID, a.AttemptID, kind, event, size, at, a.SourceID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if event == "completed" {
		return tx.upsertStatsHourly(a.AccountID, a.SourceID, at, kind, 0, 0, 1, size, 1, 0)
	}
	return tx.upsertStatsHourly(a.AccountID, a.SourceID, at, kind, 0, 0, 0, 0, 0, 1)
}

// ---------- #10 下载完成后动作 ----------

var validCompletionActions = map[string]bool{
	"notify_summary": true, "pause_claiming": true, "reorg_preview": true, "refresh_media": true,
}

func (tx *Tx) CreateCompletionAction(accountID int64, scope string, ids []int64, trigger string, actions []string) (CompletionAction, error) {
	var v CompletionAction
	if trigger != "all_succeeded" && trigger != "all_terminal" {
		return v, errors.New("触发条件无效，仅支持 all_succeeded 或 all_terminal")
	}
	if len(actions) == 0 {
		return v, errors.New("请至少选择一个完成后动作")
	}
	seen := map[string]bool{}
	for _, a := range actions {
		if !validCompletionActions[a] || seen[a] {
			return v, errors.New("完成后动作无效或重复")
		}
		seen[a] = true
	}
	if len(ids) == 0 {
		return v, errors.New("当前没有可快照的任务")
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return v, err
	}
	actionsJSON, err := json.Marshal(actions)
	if err != nil {
		return v, err
	}
	v = CompletionAction{
		AccountID: accountID, Scope: scope, TaskIDsJSON: string(idsJSON),
		TriggerMode: trigger, ActionsJSON: string(actionsJSON), State: "active", ReceiptsJSON: "{}", Revision: 1,
	}
	err = tx.db.QueryRow(`INSERT INTO completion_actions(account_id,scope,task_ids_json,trigger_mode,actions_json,state,receipts_json)
		VALUES(?,?,?,?,?,'active','{}') RETURNING id,created_at,updated_at`,
		v.AccountID, v.Scope, v.TaskIDsJSON, v.TriggerMode, v.ActionsJSON).Scan(&v.ID, &v.CreatedAt, &v.UpdatedAt)
	return v, err
}

func (r queries) CompletionActions() ([]CompletionAction, error) {
	items, err := list[CompletionAction](r, "SELECT * FROM completion_actions ORDER BY id DESC")
	if items == nil {
		items = []CompletionAction{}
	}
	return items, err
}

func (tx *Tx) DeleteCompletionAction(id int64) error {
	return changed(tx.db.Exec("DELETE FROM completion_actions WHERE id=? AND state IN ('active','running')", id))
}

// snapshotSatisfied 检查快照任务是否全部到达终态（或全部成功）。
func (tx *Tx) snapshotSatisfied(v CompletionAction) (bool, error) {
	var ids []int64
	if err := json.Unmarshal([]byte(v.TaskIDsJSON), &ids); err != nil || len(ids) == 0 {
		return false, err
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	in := strings.Join(placeholders, ",")
	var remaining int64
	if v.TriggerMode == "all_succeeded" {
		err := tx.db.Get(&remaining, "SELECT count(*) FROM download_tasks WHERE id IN ("+in+") AND status<>'completed'", args...)
		return remaining == 0, err
	}
	err := tx.db.Get(&remaining, "SELECT count(*) FROM download_tasks WHERE id IN ("+in+") AND status NOT IN ('completed','failed','cancelled')", args...)
	return remaining == 0, err
}

// ClaimCompletionAction 在事务内把满足触发条件的规则置为 running，保证只生成一次执行。
func (tx *Tx) ClaimCompletionAction(id int64) (CompletionAction, bool, error) {
	v, err := get[CompletionAction](tx.queries, "SELECT * FROM completion_actions WHERE id=?", id)
	if err != nil {
		return v, false, err
	}
	if v.State != "active" && v.State != "running" {
		return v, false, nil
	}
	ok, err := tx.snapshotSatisfied(v)
	if err != nil || !ok {
		return v, false, err
	}
	if v.State == "active" {
		if err := tx.exec("UPDATE completion_actions SET state='running',updated_at=unixepoch() WHERE id=? AND state='active'", id); err != nil {
			return v, false, err
		}
		v.State = "running"
	}
	return v, true, nil
}

func (r queries) OpenCompletionActions() ([]CompletionAction, error) {
	return list[CompletionAction](r, "SELECT * FROM completion_actions WHERE state IN ('active','running') ORDER BY id ASC")
}

func (tx *Tx) FinishCompletionAction(id int64, receipts map[string]any, done bool) error {
	data, err := json.Marshal(receipts)
	if err != nil {
		return err
	}
	state := "running"
	if done {
		state = "done"
	}
	return tx.exec("UPDATE completion_actions SET receipts_json=?,state=?,updated_at=unixepoch() WHERE id=?", string(data), state, id)
}
