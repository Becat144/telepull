package childproc

import (
	"fmt"
	"log/slog"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// BindTask 将尚未运行的子进程加入独立任务，宿主限制嵌套时保留进程树回收。
func BindTask(process windows.Handle) windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err == nil {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		if err == nil {
			err = windows.AssignProcessToJobObject(job, process)
		}
		if err == nil {
			return job
		}
		_ = windows.CloseHandle(job)
	}
	slog.Debug("无法绑定任务 Job，使用进程树回收", "err", err)
	return 0
}

// os/exec 在启动后关闭主线程句柄。挂起创建时主线程尚未执行用户代码。
func resumeTask(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snap)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Thread32First(snap, &entry); err == nil; err = windows.Thread32Next(snap, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(thread)
		_, err = windows.ResumeThread(thread)
		return err
	}
	return fmt.Errorf("找不到挂起的任务线程 %d: %w", pid, err)
}

// Start 在恢复主线程前绑定 Job。取消回调等待绑定完成，Wait 返回后才释放句柄。
func Start(cmd *exec.Cmd) (func() error, error) {
	if cmd.SysProcAttr == nil {
		Configure(cmd)
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	ready := make(chan struct{})
	var job windows.Handle
	fallback := cmd.Cancel
	if fallback != nil {
		cmd.Cancel = func() error {
			<-ready
			if job != 0 && windows.TerminateJobObject(job, 1) == nil {
				return nil
			}
			return fallback()
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := uint32(cmd.Process.Pid)
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err == nil {
		job = BindTask(h)
		err = resumeTask(pid)
	}
	close(ready)
	wait := func() error {
		// 保留根进程句柄直到取消回调结束，防止快照兜底期间 PID 被复用。
		if h != 0 {
			defer windows.CloseHandle(h)
		}
		if job != 0 {
			defer windows.CloseHandle(job)
		}
		return cmd.Wait()
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = wait()
		return nil, err
	}
	return wait, nil
}
