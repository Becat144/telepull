package sysmetrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultInterval = 5 * time.Second
	SeriesCapacity  = 180
)

var roles = [...]string{"main", "tdl", "proxy", "ffmpeg"}

type Thresholds struct {
	CPUPercent float64 `json:"cpu_percent"`
	RSSMB      int64   `json:"rss_mb"`
}

type ProcessSample struct {
	Running    bool    `json:"running"`
	PID        int     `json:"pid"`
	CPUPercent float64 `json:"cpu_percent"`
	RSSBytes   int64   `json:"rss_bytes"`
	ReadBPS    float64 `json:"read_bps"`
	WriteBPS   float64 `json:"write_bps"`
}

type SeriesPoint struct {
	At         int64   `json:"at"`
	CPUPercent float64 `json:"cpu_percent"`
	RSSBytes   int64   `json:"rss_bytes"`
	ReadBPS    float64 `json:"read_bps"`
	WriteBPS   float64 `json:"write_bps"`
}

type MetricsSnapshot struct {
	Scope      string                   `json:"scope"`
	Processes  map[string]ProcessSample `json:"processes"`
	Series     []SeriesPoint            `json:"series"`
	Alerts     []string                 `json:"alerts"`
	Thresholds Thresholds               `json:"thresholds"`
}

type Options struct {
	Interval           time.Duration
	Thresholds         Thresholds
	ConsecutiveWindows int
	// 通知在采样锁外同步调用；网络发送应由调用方投递到自己的通知队列。
	OnAlert func(kind, message string)
}

type processCounters struct {
	Running    bool
	StartTime  uint64
	CPUTicks   uint64
	RSSBytes   int64
	ReadBytes  uint64
	WriteBytes uint64
	IOValid    bool
}

type trackedProcess struct {
	startTime   uint64
	identified  bool
	previous    processCounters
	previousAt  time.Time
	hasPrevious bool
}

type alertState struct {
	windows int
	active  bool
}

type alertEvent struct{ kind, message string }

type Collector struct {
	mu                 sync.RWMutex
	registry           map[string]map[int]*trackedProcess
	processes          map[string]ProcessSample
	ring               [SeriesCapacity]SeriesPoint
	next, count        int
	scope              string
	thresholds         Thresholds
	alertStates        map[string]*alertState
	interval           time.Duration
	consecutiveWindows int
	onAlert            func(string, string)
	readProcess        func(int) (processCounters, error)
	readScope          func() string
	now                func() time.Time
}

func NewCollector(options ...Options) *Collector {
	var opts Options
	if len(options) > 0 {
		opts = options[0]
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultInterval
	}
	if opts.ConsecutiveWindows <= 0 {
		opts.ConsecutiveWindows = 3
	}
	c := &Collector{
		registry:           make(map[string]map[int]*trackedProcess),
		processes:          make(map[string]ProcessSample),
		scope:              "process_only",
		thresholds:         normalizeThresholds(opts.Thresholds),
		alertStates:        make(map[string]*alertState),
		interval:           opts.Interval,
		consecutiveWindows: opts.ConsecutiveWindows,
		onAlert:            opts.OnAlert,
		readProcess:        platformReadProcess,
		readScope:          platformScope,
		now:                time.Now,
	}
	for _, role := range roles {
		c.registry[role] = make(map[int]*trackedProcess)
		c.processes[role] = ProcessSample{}
	}
	c.RegisterProcess("main", os.Getpid())
	return c
}

func normalizeThresholds(t Thresholds) Thresholds {
	if t.CPUPercent <= 0 || math.IsNaN(t.CPUPercent) || math.IsInf(t.CPUPercent, 0) {
		t.CPUPercent = 90
	}
	if t.RSSMB <= 0 {
		t.RSSMB = 1024
	}
	return t
}

func (c *Collector) RegisterProcess(role string, pid int) {
	if pid <= 0 || (role == "main" && pid != os.Getpid()) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, ok := c.registry[role]
	if !ok {
		return
	}
	p, err := c.readProcess(pid)
	identified := err == nil && p.Running
	old := entries[pid]
	if old != nil && old.identified && (!identified || old.startTime == p.StartTime) {
		return
	}
	entries[pid] = &trackedProcess{startTime: p.StartTime, identified: identified}
	c.clearRoleAlerts(role)
}

func (c *Collector) UnregisterProcess(role string, pid int) {
	if role == "main" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.registry[role][pid]; ok {
		delete(c.registry[role], pid)
		c.clearRoleAlerts(role)
	}
}

func (c *Collector) clearRoleAlerts(role string) {
	delete(c.alertStates, role+"/cpu")
	delete(c.alertStates, role+"/rss")
}

func (c *Collector) SetThresholds(thresholds Thresholds) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.thresholds = normalizeThresholds(thresholds)
	c.alertStates = make(map[string]*alertState)
}

// Run 应由调用方在独立 goroutine 中运行，由 context 负责结束采样生命周期。
func (c *Collector) Run(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	c.Sample()
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			c.Sample()
		}
	}
}

func (c *Collector) Sample() {
	c.mu.Lock()
	now := c.now()
	c.scope = c.readScope()
	point := SeriesPoint{At: now.Unix()}
	var events []alertEvent
	for _, role := range roles {
		sample := ProcessSample{}
		entries := c.registry[role]
		for pid, tracked := range entries {
			// 多个进程汇总时 PID 为 0，避免将角色总量错误归属于某个子进程。
			if len(entries) == 1 {
				sample.PID = pid
			}
			p, err := c.readProcess(pid)
			if err != nil || !p.Running || !tracked.identified || p.StartTime != tracked.startTime {
				tracked.hasPrevious = false
				continue
			}
			sample.Running = true
			sample.RSSBytes += p.RSSBytes
			if tracked.hasPrevious {
				dt := now.Sub(tracked.previousAt).Seconds()
				// Linux 的用户态 CPU 计数单位为 USER_HZ（100），单核满载对应 100%。
				sample.CPUPercent += counterRate(p.CPUTicks, tracked.previous.CPUTicks, dt)
				if p.IOValid && tracked.previous.IOValid {
					sample.ReadBPS += counterRate(p.ReadBytes, tracked.previous.ReadBytes, dt)
					sample.WriteBPS += counterRate(p.WriteBytes, tracked.previous.WriteBytes, dt)
				}
			}
			tracked.previous, tracked.previousAt, tracked.hasPrevious = p, now, true
		}
		c.processes[role] = sample
		point.CPUPercent += sample.CPUPercent
		point.RSSBytes += sample.RSSBytes
		point.ReadBPS += sample.ReadBPS
		point.WriteBPS += sample.WriteBPS
		for _, kind := range []string{"cpu", "rss"} {
			exceeded := sample.Running && sample.CPUPercent > c.thresholds.CPUPercent
			if kind == "rss" {
				exceeded = sample.Running && float64(sample.RSSBytes)/(1<<20) > float64(c.thresholds.RSSMB)
			}
			if c.updateAlert(role, kind, exceeded) {
				events = append(events, alertEvent{kind, alertMessage(role, kind)})
			}
		}
	}
	c.ring[c.next] = point
	c.next = (c.next + 1) % SeriesCapacity
	if c.count < SeriesCapacity {
		c.count++
	}
	callback := c.onAlert
	c.mu.Unlock()
	if callback != nil {
		for _, event := range events {
			callback(event.kind, event.message)
		}
	}
}

func counterRate(current, previous uint64, seconds float64) float64 {
	if seconds <= 0 || current < previous {
		return 0
	}
	return float64(current-previous) / seconds
}

func (c *Collector) updateAlert(role, kind string, exceeded bool) bool {
	key := role + "/" + kind
	if !exceeded {
		delete(c.alertStates, key)
		return false
	}
	state := c.alertStates[key]
	if state == nil {
		state = &alertState{}
		c.alertStates[key] = state
	}
	if state.active {
		return false
	}
	state.windows++
	if state.windows < c.consecutiveWindows {
		return false
	}
	state.active = true
	return true
}

func alertMessage(role, kind string) string {
	if kind == "cpu" {
		return role + " CPU 持续超过阈值"
	}
	return role + " RSS 内存持续超过阈值"
}

func (c *Collector) Snapshot() MetricsSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	snap := MetricsSnapshot{
		Scope:      c.scope,
		Processes:  make(map[string]ProcessSample, len(roles)),
		Series:     make([]SeriesPoint, c.count),
		Alerts:     make([]string, 0),
		Thresholds: c.thresholds,
	}
	for _, role := range roles {
		snap.Processes[role] = c.processes[role]
		for _, kind := range []string{"cpu", "rss"} {
			if state := c.alertStates[role+"/"+kind]; state != nil && state.active {
				snap.Alerts = append(snap.Alerts, alertMessage(role, kind))
			}
		}
	}
	start := (c.next - c.count + SeriesCapacity) % SeriesCapacity
	for i := range snap.Series {
		snap.Series[i] = c.ring[(start+i)%SeriesCapacity]
	}
	return snap
}

func parseProcStat(text string, pageSize int64) (processCounters, error) {
	var p processCounters
	open, close := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if open < 1 || close <= open || pageSize <= 0 {
		return p, errors.New("无效的 proc stat")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(text[:open]))
	if err != nil || pid <= 0 {
		return p, errors.New("无效的 proc PID")
	}
	fields := strings.Fields(text[close+1:])
	if len(fields) < 22 {
		return p, errors.New("proc stat 字段不足")
	}
	user, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return p, err
	}
	system, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return p, err
	}
	if user > math.MaxUint64-system {
		return p, errors.New("CPU 计数溢出")
	}
	p.StartTime, err = strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return p, err
	}
	rss, err := strconv.ParseInt(fields[21], 10, 64)
	if err != nil || rss < 0 || rss > math.MaxInt64/pageSize {
		return p, errors.New("无效的 RSS 页数")
	}
	p.CPUTicks = user + system
	p.RSSBytes = rss * pageSize
	p.Running = fields[0] != "Z" && fields[0] != "X" && fields[0] != "x"
	return p, nil
}

func parseProcIO(text string) (read, write uint64, err error) {
	var hasRead, hasWrite bool
	for _, line := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || (key != "read_bytes" && key != "write_bytes") {
			continue
		}
		n, parseErr := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if parseErr != nil {
			return 0, 0, parseErr
		}
		if key == "read_bytes" {
			read, hasRead = n, true
		} else {
			write, hasWrite = n, true
		}
	}
	if !hasRead || !hasWrite {
		return 0, 0, errors.New("proc io 缺少读写计数")
	}
	return read, write, nil
}

type fileReader func(string) ([]byte, error)

func readProcProcess(root string, pid int, pageSize int64, readFile fileReader) (processCounters, error) {
	base := path.Join(root, strconv.Itoa(pid))
	stat, err := readFile(path.Join(base, "stat"))
	if err != nil {
		return processCounters{}, err
	}
	p, err := parseProcStat(string(stat), pageSize)
	if err != nil {
		return processCounters{}, err
	}
	io, ioErr := readFile(path.Join(base, "io"))
	if ioErr == nil {
		p.ReadBytes, p.WriteBytes, ioErr = parseProcIO(string(io))
		p.IOValid = ioErr == nil
	}
	// IO 与 stat 不是原子快照，二次核验身份可避免退出重建期间混入另一个进程的计数。
	stat, err = readFile(path.Join(base, "stat"))
	if err != nil {
		return processCounters{}, err
	}
	check, err := parseProcStat(string(stat), pageSize)
	if err != nil {
		return processCounters{}, err
	}
	if check.StartTime != p.StartTime || !check.Running {
		return processCounters{}, fmt.Errorf("进程 %d 已退出或身份改变", pid)
	}
	return p, nil
}

func detectMemoryScope(readFile fileReader) string {
	container := false
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := readFile(marker); err == nil {
			container = true
		}
	}
	roots := []string{"/sys/fs/cgroup"}
	if data, err := readFile("/proc/self/cgroup"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if relative, ok := strings.CutPrefix(line, "0::"); ok {
				roots = append([]string{path.Join("/sys/fs/cgroup", path.Clean("/"+relative))}, roots...)
				break
			}
		}
	}
	for _, root := range roots {
		current, err := readFile(path.Join(root, "memory.current"))
		if err != nil {
			continue
		}
		if _, err := strconv.ParseUint(strings.TrimSpace(string(current)), 10, 64); err != nil {
			continue
		}
		maximum, err := readFile(path.Join(root, "memory.max"))
		if err != nil {
			continue
		}
		limit := strings.TrimSpace(string(maximum))
		if n, err := strconv.ParseUint(limit, 10, 64); err == nil && n > 0 {
			return "container"
		}
		if limit == "max" && container {
			return "container"
		}
	}
	if container {
		return "process_only"
	}
	if data, err := readFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[0] == "MemTotal:" && fields[2] == "kB" {
				if total, err := strconv.ParseUint(fields[1], 10, 64); err == nil && total > 0 {
					return "host"
				}
			}
		}
	}
	return "process_only"
}
