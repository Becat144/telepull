package childproc

import "os/exec"

// Run 等待任务退出并回收该任务的进程资源。
func Run(cmd *exec.Cmd) error {
	wait, err := Start(cmd)
	if err != nil {
		return err
	}
	return wait()
}
