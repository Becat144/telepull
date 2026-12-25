package tdl

import (
	"errors"
	"os"
	"os/exec"
	"sync"

	"golang.org/x/sys/unix"
)

// 以进程文件大小限制约束顺序写入。每次成功打孔后才前移上界。
// 提前暂停只用于平滑限流，即使调度延迟，内核仍拒绝超出窗口的写入。
type writeWindow struct {
	mu     sync.Mutex
	proc   *os.Process
	limit  unix.Rlimit
	size   int64
	paused bool
}

func (w *writeWindow) run(cmd *exec.Cmd) error {
	// 子进程在读取许可前不会执行 tdl。命令参数始终作为独立参数传递。
	r, gate, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	defer gate.Close()
	cmd.Stdin = r
	cmd.Args = append([]string{"/bin/sh", "-c", `read -r permit && exec "$@"`, "tg-drive"}, cmd.Args...)
	cmd.Path = "/bin/sh"
	if err = cmd.Start(); err != nil {
		return err
	}
	r.Close()
	pid := cmd.Process.Pid
	var limit unix.Rlimit
	err = unix.Prlimit(pid, unix.RLIMIT_FSIZE, nil, &limit)
	if err == nil {
		limit.Cur = uint64(w.size)
		err = unix.Prlimit(pid, unix.RLIMIT_FSIZE, &limit, nil)
	}
	if err == nil {
		w.mu.Lock()
		w.proc, w.limit = cmd.Process, limit
		w.mu.Unlock()
		_, err = gate.WriteString("ok\n")
	}
	gate.Close()
	if err != nil {
		_ = cmd.Process.Kill()
	} else {
		// 回收 PID 之前先禁止后续 prlimit，避免操作已重用的 PID。
		var info unix.Siginfo
		for {
			err = unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if err != unix.EINTR {
				break
			}
		}
	}
	w.mu.Lock()
	w.proc = nil
	w.mu.Unlock()
	waitErr := cmd.Wait()
	if err != nil {
		return errors.New("无法设置或监控直传缓存上限")
	}
	return waitErr
}

func (w *writeWindow) advance(released int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.proc == nil {
		return nil
	}
	w.limit.Cur = uint64(released) + uint64(w.size)
	if err := unix.Prlimit(w.proc.Pid, unix.RLIMIT_FSIZE, &w.limit, nil); err != nil && err != unix.ESRCH {
		return errors.New("无法更新直传缓存上限")
	}
	return nil
}

func (w *writeWindow) throttle(backlog int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.proc == nil {
		return
	}
	if !w.paused && backlog >= w.size*3/4 {
		w.paused = w.proc.Signal(unix.SIGSTOP) == nil
	// 小缓存的四分之一可能不足一块。尾块还要等 tdl 改名，因此等于整块也须放行。
	} else if w.paused && backlog <= max(w.size/4, int64(streamChunk)) {
		if w.proc.Signal(unix.SIGCONT) == nil {
			w.paused = false
		}
	}
}
