//go:build windows

package childproc

import (
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	stillActiveExitCode = 259
	maxKillTreeRounds   = 3
)

var (
	parentJobOnce sync.Once
	parentJob     windows.Handle
)

// EnsureParentJob 将当前进程绑定到带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的嵌套 Job Object，
// 确保主进程意外崩溃退出时，所有派生的子进程（tdl / sing-box / ffmpeg / conhost）均由内核自动回收。
// 若宿主环境存在不允许嵌套的旧版 Job Object，则容错跳过并输出一次性诊断日志。
func EnsureParentJob() {
	parentJobOnce.Do(func() {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			slog.Debug("父进程 Job Object 创建失败，跳过崩溃级联回收", "stage", "create", "error", err)
			return
		}
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err = windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		)
		if err != nil {
			slog.Debug("父进程 Job Object 配置失败，跳过崩溃级联回收", "stage", "set_information", "error", err)
			_ = windows.CloseHandle(job)
			return
		}
		if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
			slog.Debug("父进程 Job Object 绑定失败，跳过崩溃级联回收", "stage", "assign", "error", err)
			_ = windows.CloseHandle(job)
			return
		}
		parentJob = job
	})
}

func filetimeToUint64(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

type procNode struct {
	pid    uint32
	handle windows.Handle
	depth  int
}

// processTreeSnapshot 返回 ParentProcessID -> 子进程 PID 列表快照。
func processTreeSnapshot() (map[uint32][]uint32, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	children := make(map[uint32][]uint32)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil, err
	}
	for {
		if pe.ProcessID != 0 && pe.ProcessID != pe.ParentProcessID {
			children[pe.ParentProcessID] = append(children[pe.ParentProcessID], pe.ProcessID)
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return children, nil
}

// killDescendantsRound 执行一轮后代快照终止，返回本轮是否发现存活后代。
func killDescendantsRound(rootPID uint32, rootCreated uint64, validateCreated bool) (bool, error) {
	children, err := processTreeSnapshot()
	if err != nil {
		return false, err
	}
	type queueEntry struct {
		pid        uint32
		depth      int
		created    uint64
		hasCreated bool
	}
	queue := []queueEntry{{pid: rootPID}}
	if validateCreated {
		queue[0].created = rootCreated
		queue[0].hasCreated = true
	}
	visited := map[uint32]bool{rootPID: true}
	var alive []procNode
	foundAlive := false

	for idx := 0; idx < len(queue); idx++ {
		cur := queue[idx]
		for _, childPID := range children[cur.pid] {
			if visited[childPID] {
				continue
			}
			visited[childPID] = true
			h, openErr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, childPID)
			if openErr != nil {
				// 进程可能已经退出，但快照关系中的孙进程仍可能存活，继续按父子关系遍历。
				queue = append(queue, queueEntry{pid: childPID, depth: cur.depth + 1})
				continue
			}
			var cCreate, cExit, cKernel, cUser windows.Filetime
			if err := windows.GetProcessTimes(h, &cCreate, &cExit, &cKernel, &cUser); err != nil {
				_ = windows.CloseHandle(h)
				queue = append(queue, queueEntry{pid: childPID, depth: cur.depth + 1})
				continue
			}
			created := filetimeToUint64(cCreate)
			if validateCreated {
				if created < rootCreated || (cur.hasCreated && created < cur.created) {
					// 创建时间早于父进程，判定为 PID 复用产生的新进程，避免误杀。
					_ = windows.CloseHandle(h)
					continue
				}
			}
			queue = append(queue, queueEntry{pid: childPID, depth: cur.depth + 1, created: created, hasCreated: true})
			var code uint32
			if err := windows.GetExitCodeProcess(h, &code); err == nil && code == stillActiveExitCode {
				foundAlive = true
				alive = append(alive, procNode{pid: childPID, handle: h, depth: cur.depth + 1})
				continue
			}
			_ = windows.CloseHandle(h)
		}
	}

	// 自底向上（先孙进程、再子进程）强制终止，确保父进程无法在退出前重新派生子进程。
	for i := len(alive) - 1; i >= 0; i-- {
		_ = windows.TerminateProcess(alive[i].handle, 1)
		_ = windows.CloseHandle(alive[i].handle)
	}
	return foundAlive, nil
}

func killDescendantsWithRetry(rootPID uint32, rootCreated uint64, validateCreated bool) {
	for round := 0; round < maxKillTreeRounds; round++ {
		foundAlive, err := killDescendantsRound(rootPID, rootCreated, validateCreated)
		if err != nil || !foundAlive {
			return
		}
	}
}

// KillProcessTree 通过进程快照 + GetProcessTimes 创建时间校验（防 PID 复用）多轮自底向上终止进程树。
// 当根进程已退出或创建时间不可获取时，仍按 ParentProcessID 兜底清理其后代进程树。
func KillProcessTree(rootPID uint32) error {
	if rootPID == 0 {
		return os.ErrProcessDone
	}
	rootHandle, openErr := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, rootPID)
	if openErr != nil {
		// 根进程已退出、无法打开句柄时仍兜底按 ParentProcessID 关系清理残留子进程树。
		killDescendantsWithRetry(rootPID, 0, false)
		return os.ErrProcessDone
	}
	defer windows.CloseHandle(rootHandle)

	var rootCreate, rootExit, rootKernel, rootUser windows.Filetime
	if err := windows.GetProcessTimes(rootHandle, &rootCreate, &rootExit, &rootKernel, &rootUser); err != nil {
		// 无法获取创建时间时禁用 PID 复用时间校验，按父子关系兜底清理。
		killDescendantsWithRetry(rootPID, 0, false)
		_ = windows.TerminateProcess(rootHandle, 1)
		return nil
	}
	rootCreated := filetimeToUint64(rootCreate)

	var rootTermErr error
	rootTermAttempted := false
	for round := 0; round < maxKillTreeRounds; round++ {
		foundAlive, err := killDescendantsRound(rootPID, rootCreated, true)
		if round == 0 && !rootTermAttempted {
			rootTermErr = windows.TerminateProcess(rootHandle, 1)
			rootTermAttempted = true
		}
		if err != nil || (!foundAlive && round > 0) {
			break
		}
	}
	if rootTermErr != nil {
		var code uint32
		if err := windows.GetExitCodeProcess(rootHandle, &code); err == nil && code != stillActiveExitCode {
			return os.ErrProcessDone
		}
		return rootTermErr
	}
	return nil
}

// Configure 在 CommandContext 启动前调用：隐藏控制台窗口，绑定父 Job Object，并在取消时终止整棵进程树。
func Configure(cmd *exec.Cmd) {
	EnsureParentJob()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return KillProcessTree(uint32(cmd.Process.Pid))
	}
}
