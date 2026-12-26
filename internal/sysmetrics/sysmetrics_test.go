package sysmetrics

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func statFixture(name, state string, start, user, system uint64, rss int64) string {
	fields := make([]string, 22)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = state
	fields[11] = strconv.FormatUint(user, 10)
	fields[12] = strconv.FormatUint(system, 10)
	fields[19] = strconv.FormatUint(start, 10)
	fields[21] = strconv.FormatInt(rss, 10)
	return "42 (" + name + ") " + strings.Join(fields, " ")
}

func TestParseProcStat(t *testing.T) {
	for _, name := range []string{"tdl", "tdl worker (nested) )", "with\nnewline"} {
		t.Run(name, func(t *testing.T) {
			got, err := parseProcStat(statFixture(name, "S", 12345, 130, 70, 12), 4096)
			if err != nil || got.StartTime != 12345 || got.CPUTicks != 200 || got.RSSBytes != 49152 || !got.Running {
				t.Fatalf("解析错误: %+v, %v", got, err)
			}
		})
	}
	for _, state := range []string{"Z", "X", "x"} {
		got, err := parseProcStat(statFixture("dead", state, 1, 0, 0, 0), 4096)
		if err != nil || got.Running {
			t.Fatalf("退出状态 %s: %+v, %v", state, got, err)
		}
	}
	for _, input := range []string{"", "42 broken", "42 (name) S 0", statFixture("bad", "S", 1, 0, 0, -1), statFixture("overflow", "S", 1, math.MaxUint64, 1, 0), statFixture("overflow", "S", 1, 0, 0, math.MaxInt64)} {
		if _, err := parseProcStat(input, 4096); err == nil {
			t.Fatalf("应拒绝损坏数据: %q", input)
		}
	}
}

func TestParseProcStatMalformedFields(t *testing.T) {
	valid := statFixture("worker", "S", 10, 20, 30, 40)
	if _, err := parseProcStat(strings.Replace(valid, "42 (", "invalid (", 1), 4096); err == nil {
		t.Fatal("必须拒绝无效 PID")
	}
	if _, err := parseProcStat(valid, 0); err == nil {
		t.Fatal("必须拒绝无效页大小")
	}
	for _, field := range []int{11, 12, 19, 21} {
		fields := strings.Fields(valid[strings.LastIndexByte(valid, ')')+1:])
		fields[field] = "invalid"
		if _, err := parseProcStat("42 (worker) "+strings.Join(fields, " "), 4096); err == nil {
			t.Fatalf("必须拒绝无效字段 %d", field+3)
		}
	}
}

func TestParseProcIO(t *testing.T) {
	read, write, err := parseProcIO("rchar: 99999\nwchar: 99999\nread_bytes: 123\nwrite_bytes: 456\ncancelled_write_bytes: 50\n")
	if err != nil || read != 123 || write != 456 {
		t.Fatalf("物理读写计数解析错误: %d, %d, %v", read, write, err)
	}
	for _, input := range []string{"", "read_bytes: 1", "read_bytes: -1\nwrite_bytes: 0", "read_bytes: x\nwrite_bytes: 0", "read_bytes: 1\nwrite_bytes: 18446744073709551616"} {
		if _, _, err := parseProcIO(input); err == nil {
			t.Fatalf("应拒绝损坏数据: %q", input)
		}
	}
}

func TestReadProcFailures(t *testing.T) {
	for _, failure := range []error{fs.ErrNotExist, fs.ErrPermission} {
		t.Run(failure.Error(), func(t *testing.T) {
			reader := func(string) ([]byte, error) { return nil, failure }
			if _, err := readProcProcess("/proc", 42, 4096, reader); err == nil {
				t.Fatal("必须报告无法确认进程身份")
			}
		})
	}
	reader := func(path string) ([]byte, error) {
		if filepath.Base(path) == "stat" {
			return []byte(statFixture("tdl", "S", 1, 20, 30, 10)), nil
		}
		return nil, fs.ErrPermission
	}
	got, err := readProcProcess("/proc", 42, 4096, reader)
	if err != nil || !got.Running || got.IOValid || got.CPUTicks != 50 {
		t.Fatalf("io 无权限不应丢弃有效 CPU/RSS: %+v, %v", got, err)
	}
	reads := 0
	reader = func(path string) ([]byte, error) {
		if filepath.Base(path) == "stat" {
			reads++
			return []byte(statFixture("tdl", "S", uint64(reads), 20, 30, 10)), nil
		}
		return []byte("read_bytes: 100\nwrite_bytes: 200"), nil
	}
	if _, err := readProcProcess("/proc", 42, 4096, reader); err == nil {
		t.Fatal("同一次读取期间 PID 被复用时必须拒绝混合指标")
	}
}

func TestReadProcMidReadFailures(t *testing.T) {
	valid := statFixture("worker", "S", 10, 20, 30, 40)
	for _, tc := range []struct {
		name              string
		first, second, io string
		secondErr         error
		wantError, wantIO bool
	}{
		{name: "valid", first: valid, second: valid, io: "read_bytes: 100\nwrite_bytes: 200", wantIO: true},
		{name: "invalid-first", first: "invalid", wantError: true},
		{name: "invalid-second", first: valid, second: "invalid", wantError: true},
		{name: "disappeared", first: valid, secondErr: fs.ErrNotExist, wantError: true},
		{name: "permission-lost", first: valid, secondErr: fs.ErrPermission, wantError: true},
		{name: "zombie", first: valid, second: statFixture("worker", "Z", 10, 20, 30, 40), wantError: true},
		{name: "invalid-io", first: valid, second: valid, io: "read_bytes: invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			reader := func(path string) ([]byte, error) {
				if filepath.Base(path) == "io" {
					return []byte(tc.io), nil
				}
				reads++
				if reads == 1 {
					return []byte(tc.first), nil
				}
				return []byte(tc.second), tc.secondErr
			}
			got, err := readProcProcess("/proc", 42, 4096, reader)
			if (err != nil) != tc.wantError || got.IOValid != tc.wantIO {
				t.Fatalf("读取结果不符: %+v, %v", got, err)
			}
			if tc.wantIO && (got.ReadBytes != 100 || got.WriteBytes != 200) {
				t.Fatalf("IO 计数不符: %+v", got)
			}
		})
	}
}

func fakeCollector(t *testing.T, opts ...Options) (*Collector, map[int]processCounters, *time.Time) {
	t.Helper()
	c := NewCollector(opts...)
	values := map[int]processCounters{
		os.Getpid(): {Running: true, StartTime: 1, IOValid: true},
		42:          {Running: true, StartTime: 7, IOValid: true},
		43:          {Running: true, StartTime: 8, IOValid: true},
	}
	c.readProcess = func(pid int) (processCounters, error) {
		p, ok := values[pid]
		if !ok {
			return processCounters{}, fs.ErrNotExist
		}
		return p, nil
	}
	c.readScope = func() string { return "host" }
	now := time.Unix(1700000000, 0)
	c.now = func() time.Time { return now }
	c.RegisterProcess("main", os.Getpid())
	return c, values, &now
}

func sampleAfter(c *Collector, now *time.Time, seconds int) {
	*now = now.Add(time.Duration(seconds) * time.Second)
	c.Sample()
}

func TestRatesAndCounterReset(t *testing.T) {
	c, values, now := fakeCollector(t)
	c.RegisterProcess("tdl", 42)
	c.Sample()
	p := values[42]
	p.CPUTicks, p.ReadBytes, p.WriteBytes, p.RSSBytes = 250, 1000, 2000, 8192
	values[42] = p
	sampleAfter(c, now, 5)
	got := c.Snapshot().Processes["tdl"]
	if got.CPUPercent != 50 || got.ReadBPS != 200 || got.WriteBPS != 400 || got.RSSBytes != 8192 {
		t.Fatalf("速率错误: %+v", got)
	}
	p.CPUTicks, p.ReadBytes, p.WriteBytes = 10, 10, 10
	values[42] = p
	sampleAfter(c, now, 5)
	assertZeroRates(t, c.Snapshot().Processes["tdl"])
	p.CPUTicks, p.ReadBytes, p.WriteBytes = 110, 510, 1010
	values[42] = p
	sampleAfter(c, now, 5)
	got = c.Snapshot().Processes["tdl"]
	if got.CPUPercent != 20 || got.ReadBPS != 100 || got.WriteBPS != 200 {
		t.Fatalf("重置后的基线错误: %+v", got)
	}
	c.Sample()
	assertZeroRates(t, c.Snapshot().Processes["tdl"])
	*now = now.Add(-time.Second)
	c.Sample()
	assertZeroRates(t, c.Snapshot().Processes["tdl"])
}

func assertZeroRates(t *testing.T, p ProcessSample) {
	t.Helper()
	if p.CPUPercent != 0 || p.ReadBPS != 0 || p.WriteBPS != 0 {
		t.Fatalf("预期零速率: %+v", p)
	}
}

func TestPIDReuseRequiresExplicitRegistration(t *testing.T) {
	c, values, now := fakeCollector(t)
	c.RegisterProcess("tdl", 42)
	c.Sample()
	p := values[42]
	p.StartTime, p.CPUTicks, p.RSSBytes = 99, 1, 99999
	values[42] = p
	for i := 0; i < 2; i++ {
		sampleAfter(c, now, 5)
		got := c.Snapshot().Processes["tdl"]
		if got.Running || got.RSSBytes != 0 {
			t.Fatalf("错误归属: %+v", got)
		}
		assertZeroRates(t, got)
	}
	c.RegisterProcess("tdl", 42)
	sampleAfter(c, now, 5)
	got := c.Snapshot().Processes["tdl"]
	if !got.Running {
		t.Fatal("显式注册应接受新身份")
	}
	assertZeroRates(t, got)
}

func TestMissingProcessAndIORecovery(t *testing.T) {
	c, values, now := fakeCollector(t)
	c.RegisterProcess("tdl", 42)
	c.Sample()
	p := values[42]
	delete(values, 42)
	sampleAfter(c, now, 5)
	if c.Snapshot().Processes["tdl"].Running {
		t.Fatal("不可读进程应停止")
	}
	p.CPUTicks, p.ReadBytes, p.WriteBytes = 500, 5000, 5000
	values[42] = p
	sampleAfter(c, now, 5)
	assertZeroRates(t, c.Snapshot().Processes["tdl"])
	p.IOValid = false
	values[42] = p
	sampleAfter(c, now, 5)
	p.IOValid, p.ReadBytes, p.WriteBytes = true, 99999, 99999
	values[42] = p
	sampleAfter(c, now, 5)
	assertZeroRates(t, c.Snapshot().Processes["tdl"])
	c.RegisterProcess("ffmpeg", 44)
	values[44] = p
	sampleAfter(c, now, 5)
	if c.Snapshot().Processes["ffmpeg"].Running {
		t.Fatal("注册时无法确认身份，不应稍后认领同 PID")
	}
}

func TestRegistryMultiplePIDsAndStaleUnregister(t *testing.T) {
	c, values, now := fakeCollector(t)
	c.RegisterProcess("tdl", 42)
	c.RegisterProcess("tdl", 43)
	c.RegisterProcess("unknown", 42)
	c.RegisterProcess("ffmpeg", -1)
	c.RegisterProcess("main", 42)
	c.UnregisterProcess("main", os.Getpid())
	c.Sample()
	for _, pid := range []int{42, 43} {
		p := values[pid]
		p.CPUTicks, p.RSSBytes = 250, 4096
		values[pid] = p
	}
	c.RegisterProcess("tdl", 42)
	sampleAfter(c, now, 5)
	got := c.Snapshot().Processes["tdl"]
	if !got.Running || got.CPUPercent != 100 || got.RSSBytes != 8192 || got.PID != 0 {
		t.Fatalf("角色汇总错误: %+v", got)
	}
	c.UnregisterProcess("tdl", 42)
	c.UnregisterProcess("tdl", 42)
	sampleAfter(c, now, 5)
	got = c.Snapshot().Processes["tdl"]
	if !got.Running || got.PID != 43 {
		t.Fatalf("旧 PID 注销影响其他进程: %+v", got)
	}
	if len(c.Snapshot().Processes) != 4 || !c.Snapshot().Processes["main"].Running {
		t.Fatal("受管角色集合错误")
	}
}

func TestRingWrapAndSnapshotIsolation(t *testing.T) {
	c, _, now := fakeCollector(t)
	start := *now
	for i := 0; i < 367; i++ {
		sampleAfter(c, now, 5)
	}
	snap := c.Snapshot()
	if len(snap.Series) != 180 {
		t.Fatalf("环形容量错误: %d", len(snap.Series))
	}
	for i, p := range snap.Series {
		want := start.Add(time.Duration(188+i) * 5 * time.Second).Unix()
		if p.At != want {
			t.Fatalf("点 %d: %d != %d", i, p.At, want)
		}
	}
	snap.Series[0].At = -1
	snap.Processes["main"] = ProcessSample{}
	snap.Alerts = append(snap.Alerts, "外部修改")
	fresh := c.Snapshot()
	if fresh.Series[0].At == -1 || !fresh.Processes["main"].Running || len(fresh.Alerts) != 0 {
		t.Fatal("快照泄漏内部可变状态")
	}
}

func TestSustainedAlertsAndRecovery(t *testing.T) {
	var events []string
	var c *Collector
	callback := func(kind, message string) {
		events = append(events, kind)
		if message == "" {
			t.Error("通知不能为空")
		}
		_ = c.Snapshot()
	}
	c, values, now := fakeCollector(t, Options{Thresholds: Thresholds{CPUPercent: 90, RSSMB: 1}, OnAlert: callback})
	c.RegisterProcess("tdl", 42)
	c.Sample()
	set := func(cpu uint64, rss int64) {
		p := values[42]
		p.CPUTicks += cpu
		p.RSSBytes = rss
		values[42] = p
		sampleAfter(c, now, 5)
	}
	set(500, 2<<20)
	set(0, 0)
	for i := 1; i <= 3; i++ {
		set(500, 2<<20)
		if i < 3 && len(events) != 0 {
			t.Fatal("短峰值提前触发告警")
		}
	}
	if len(events) != 2 || len(c.Snapshot().Alerts) != 2 {
		t.Fatalf("缺少持续告警: %v, %v", events, c.Snapshot().Alerts)
	}
	set(500, 2<<20)
	if len(events) != 2 {
		t.Fatal("持续状态不应重复通知")
	}
	set(450, 1<<20)
	if len(c.Snapshot().Alerts) != 0 {
		t.Fatal("恢复到阈值应解除告警")
	}
	for i := 0; i < 3; i++ {
		set(500, 2<<20)
	}
	if len(events) != 4 {
		t.Fatal("恢复后的新告警应再次通知")
	}
	c.SetThresholds(Thresholds{CPUPercent: 200, RSSMB: 3})
	if len(c.Snapshot().Alerts) != 0 {
		t.Fatal("调整阈值应重置连续窗口")
	}
}

func TestCustomAlertWindows(t *testing.T) {
	c, values, now := fakeCollector(t, Options{ConsecutiveWindows: 2, Thresholds: Thresholds{CPUPercent: 90, RSSMB: 1}})
	p := values[os.Getpid()]
	p.RSSBytes = 2 << 20
	values[os.Getpid()] = p
	c.Sample()
	if len(c.Snapshot().Alerts) != 0 {
		t.Fatal("单窗口不应告警")
	}
	sampleAfter(c, now, 5)
	if len(c.Snapshot().Alerts) != 1 {
		t.Fatal("自定义窗口未生效")
	}
}

func TestAlertWindowsAreIndependentAndMissingDataClears(t *testing.T) {
	c, values, now := fakeCollector(t, Options{Thresholds: Thresholds{CPUPercent: 90, RSSMB: 1}})
	c.RegisterProcess("tdl", 42)
	c.RegisterProcess("proxy", 43)
	for i := 0; i < 6; i++ {
		for _, pid := range []int{42, 43} {
			p := values[pid]
			p.RSSBytes = 0
			if pid == 42+i%2 {
				p.RSSBytes = 2 << 20
			}
			values[pid] = p
		}
		sampleAfter(c, now, 5)
		if len(c.Snapshot().Alerts) != 0 {
			t.Fatal("不同角色的峰值不能拼接为持续告警")
		}
	}
	p := values[42]
	p.RSSBytes = 2 << 20
	values[42] = p
	for i := 0; i < 3; i++ {
		sampleAfter(c, now, 5)
	}
	if len(c.Snapshot().Alerts) == 0 {
		t.Fatal("应出现内存告警")
	}
	delete(values, 42)
	delete(values, 43)
	sampleAfter(c, now, 5)
	if len(c.Snapshot().Alerts) != 0 {
		t.Fatal("进程不可读后不应保留过时告警")
	}
}

func TestCounterRateLargeValues(t *testing.T) {
	if got := counterRate(math.MaxUint64, math.MaxUint64-10, 5); got != 2 {
		t.Fatalf("大计数器应先整数求差，避免浮点精度丢失: %v", got)
	}
	if got := counterRate(1, math.MaxUint64, 5); got != 0 {
		t.Fatalf("计数器回绕不能产生正尖峰: %v", got)
	}
}

func TestMemoryScope(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"host", map[string]string{"/proc/meminfo": "MemTotal: 1000000 kB\nMemAvailable: 500000 kB\n"}, "host"},
		{"limited-root", map[string]string{"/sys/fs/cgroup/memory.current": "200", "/sys/fs/cgroup/memory.max": "1000"}, "container"},
		{"nested", map[string]string{"/proc/self/cgroup": "0::/service/worker\n", "/sys/fs/cgroup/service/worker/memory.current": "200", "/sys/fs/cgroup/service/worker/memory.max": "1000"}, "container"},
		{"unlimited-container", map[string]string{"/.dockerenv": "", "/sys/fs/cgroup/memory.current": "200", "/sys/fs/cgroup/memory.max": "max"}, "container"},
		{"unlimited-host", map[string]string{"/sys/fs/cgroup/memory.current": "200", "/sys/fs/cgroup/memory.max": "max", "/proc/meminfo": "MemTotal: 1000 kB"}, "host"},
		{"no-access", nil, "process_only"},
		{"container-no-access", map[string]string{"/.dockerenv": "", "/proc/meminfo": "MemTotal: 1000 kB"}, "process_only"},
		{"missing-limit", map[string]string{"/sys/fs/cgroup/memory.current": "200"}, "process_only"},
		{"invalid-limit", map[string]string{"/sys/fs/cgroup/memory.current": "200", "/sys/fs/cgroup/memory.max": "invalid"}, "process_only"},
		{"namespace-root-fallback", map[string]string{"/proc/self/cgroup": "0::/unmounted/path", "/sys/fs/cgroup/memory.current": "200", "/sys/fs/cgroup/memory.max": "1000"}, "container"},
		{"invalid", map[string]string{"/proc/meminfo": "MemTotal: invalid kB", "/sys/fs/cgroup/memory.current": "invalid", "/sys/fs/cgroup/memory.max": "1000"}, "process_only"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := func(path string) ([]byte, error) {
				v, ok := tc.files[filepath.ToSlash(path)]
				if !ok {
					return nil, fs.ErrPermission
				}
				return []byte(v), nil
			}
			if got := detectMemoryScope(reader); got != tc.want {
				t.Fatalf("范围 %s != %s", got, tc.want)
			}
		})
	}
}

func TestSnapshotJSONContract(t *testing.T) {
	c := NewCollector()
	if c.interval != 5*time.Second || c.consecutiveWindows != 3 {
		t.Fatal("默认采样配置错误")
	}
	before := c.Snapshot()
	if before.Series == nil || before.Alerts == nil || before.Thresholds.CPUPercent != 90 || before.Thresholds.RSSMB != 1024 {
		t.Fatalf("初始快照错误: %+v", before)
	}
	c.Sample()
	data, err := json.Marshal(c.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"scope", "processes", "series", "alerts", "thresholds"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("缺少字段 %s", key)
		}
	}
	var processes map[string]map[string]any
	if err := json.Unmarshal(decoded["processes"], &processes); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"main", "tdl", "proxy", "ffmpeg"} {
		if len(processes[role]) != 6 {
			t.Fatalf("进程字段错误: %s %v", role, processes[role])
		}
	}
	if !c.Snapshot().Processes["main"].Running {
		t.Fatal("主进程应正在运行")
	}
}

func TestPlatformFallback(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("只验证非 Linux 降级")
	}
	c := NewCollector()
	c.RegisterProcess("ffmpeg", 42)
	c.Sample()
	snap := c.Snapshot()
	if snap.Scope != "process_only" || snap.Processes["main"].RSSBytes <= 0 || !snap.Processes["ffmpeg"].Running {
		t.Fatalf("平台降级错误: %+v", snap)
	}
	assertZeroRates(t, snap.Processes["ffmpeg"])
}

func TestConcurrentRegistrySnapshotAndSampling(t *testing.T) {
	c := NewCollector()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				switch n {
				case 0:
					c.RegisterProcess("tdl", os.Getpid())
					c.UnregisterProcess("tdl", os.Getpid())
				case 1:
					c.Sample()
				case 2:
					_, _ = json.Marshal(c.Snapshot())
				case 3:
					c.SetThresholds(Thresholds{CPUPercent: 95, RSSMB: 2048})
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestThresholdValidationAndPreCancelledRun(t *testing.T) {
	c := NewCollector()
	for _, cpu := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		c.SetThresholds(Thresholds{CPUPercent: cpu, RSSMB: -1})
		snap := c.Snapshot()
		if snap.Thresholds.CPUPercent != 90 || snap.Thresholds.RSSMB != 1024 {
			t.Fatalf("无效阈值未恢复默认值: %+v", snap.Thresholds)
		}
		if _, err := json.Marshal(snap); err != nil {
			t.Fatalf("快照无法编码 JSON: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Run(ctx)
	if len(c.Snapshot().Series) != 0 {
		t.Fatal("预先取消的任务不应启动采样")
	}
}

func TestRunCancellation(t *testing.T) {
	c := NewCollector(Options{Interval: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	deadline := time.After(time.Second)
	for len(c.Snapshot().Series) < 2 {
		select {
		case <-deadline:
			cancel()
			t.Fatal("未执行周期采样")
		default:
			runtime.Gosched()
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("取消后未停止")
	}
	frozen := c.Snapshot()
	if !reflect.DeepEqual(frozen, c.Snapshot()) {
		t.Fatal("停止后仍在采样")
	}
}

func ExampleCollector() {
	c := NewCollector()
	c.Sample()
	fmt.Println(len(c.Snapshot().Processes))
	// Output: 4
}
