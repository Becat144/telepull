//go:build windows

package tdl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
	"golang.org/x/sys/windows"
)

const defaultEnter = "\r"

func allocated(info os.FileInfo) int64 { return info.Size() }

func isGoTestBinary(path string) bool {
	return strings.HasSuffix(strings.ToLower(filepath.Base(path)), ".test.exe")
}

func runInteractive(ctx context.Context, cmd *exec.Cmd, s *loginSession, out io.Writer) error {
	if isGoTestBinary(cmd.Path) {
		return runInteractivePipe(cmd, s)
	}
	return runInteractiveConPTY(ctx, cmd, s, out)
}

func runInteractivePipe(cmd *exec.Cmd, s *loginSession) error {
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer func() {
		s.mu.Lock()
		s.closed = true
		if s.stdin == in {
			s.stdin = nil
		}
		s.mu.Unlock()
		_ = in.Close()
	}()
	s.mu.Lock()
	s.enter = "\n"
	s.conpty = false
	s.stdin = in
	s.mu.Unlock()
	return childproc.Run(cmd)
}

func buildWindowsCommandLine(path string, args []string) string {
	argv := args
	if len(argv) == 0 {
		argv = []string{path}
	} else {
		argv = append([]string{path}, argv[1:]...)
	}
	escaped := make([]string, len(argv))
	for i, a := range argv {
		escaped[i] = syscall.EscapeArg(a)
	}
	return strings.Join(escaped, " ")
}

func buildWindowsUTF16EnvBlock(env []string) (*uint16, error) {
	if len(env) == 0 {
		block := []uint16{0, 0}
		return &block[0], nil
	}
	seen := make(map[string]int, len(env))
	dedup := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.ContainsRune(entry, 0) {
			return nil, syscall.EINVAL
		}
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToUpper(entry[:eq])
		if idx, ok := seen[key]; ok {
			dedup[idx] = entry
		} else {
			seen[key] = len(dedup)
			dedup = append(dedup, entry)
		}
	}
	raw := strings.Join(dedup, "\x00") + "\x00\x00"
	u16 := utf16.Encode([]rune(raw))
	return &u16[0], nil
}

func runInteractiveConPTY(ctx context.Context, cmd *exec.Cmd, s *loginSession, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := windows.NewLazySystemDLL("kernel32.dll").NewProc("CreatePseudoConsole").Find(); err != nil {
		return errors.New("当前 Windows 版本不支持伪控制台 (ConPTY)，请升级至 Windows 10 1809 或更高版本")
	}
	childproc.EnsureParentJob()

	ptyInRead, ptyInWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	ptyOutRead, ptyOutWrite, err := os.Pipe()
	if err != nil {
		_ = ptyInRead.Close()
		_ = ptyInWrite.Close()
		return err
	}

	var hpc windows.Handle
	size := windows.Coord{X: 160, Y: 48}
	err = windows.CreatePseudoConsole(
		size,
		windows.Handle(ptyInRead.Fd()),
		windows.Handle(ptyOutWrite.Fd()),
		0,
		&hpc,
	)
	// CreatePseudoConsole 会将管道端复制进 conhost，当前进程侧必须立即关闭对应端。
	_ = ptyInRead.Close()
	_ = ptyOutWrite.Close()
	if err != nil {
		_ = ptyInWrite.Close()
		_ = ptyOutRead.Close()
		return err
	}

	var closeHPCOnce sync.Once
	closeHPC := func() {
		closeHPCOnce.Do(func() {
			windows.ClosePseudoConsole(hpc)
		})
	}
	var closeInOnce sync.Once
	closeIn := func() {
		closeInOnce.Do(func() {
			// 关闭输入前先在锁内标记关闭并清空 stdin，避免并发 Send/自动应答写悬空句柄。
			s.mu.Lock()
			s.closed = true
			s.stdin = nil
			s.mu.Unlock()
			_ = ptyInWrite.Close()
		})
	}
	var closeOutOnce sync.Once
	closeOut := func() {
		closeOutOnce.Do(func() {
			_ = ptyOutRead.Close()
		})
	}
	defer func() {
		closeIn()
		closeHPC()
		closeOut()
	}()

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrList.Delete()

	// 伪控制台属性接收 HPCON 句柄值。通过原生接口传递，避免将句柄作为 Go 指针保存。
	update := windows.NewLazySystemDLL("kernel32.dll").NewProc("UpdateProcThreadAttribute")
	ok, _, callErr := update.Call(uintptr(unsafe.Pointer(attrList.List())), 0,
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, uintptr(hpc), unsafe.Sizeof(hpc), 0, 0)
	if ok == 0 {
		return fmt.Errorf("绑定伪控制台失败: %w", callErr)
	}

	appPtr, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(buildWindowsCommandLine(cmd.Path, cmd.Args))
	if err != nil {
		return err
	}
	var dirPtr *uint16
	if cmd.Dir != "" {
		dirPtr, err = windows.UTF16PtrFromString(cmd.Dir)
		if err != nil {
			return err
		}
	}
	var envPtr *uint16
	if cmd.Env != nil {
		envPtr, err = buildWindowsUTF16EnvBlock(cmd.Env)
		if err != nil {
			return err
		}
	}

	var siEx windows.StartupInfoEx
	siEx.StartupInfo.Cb = uint32(unsafe.Sizeof(siEx))
	// 显式置 STARTF_USESTDHANDLES 且句柄留零，阻止子进程继承宿主重定向管道而绕过伪控制台。
	siEx.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	siEx.ProcThreadAttributeList = attrList.List()

	// ConPTY (PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE) 本身运行于无窗口 headless conhost；
	// 注意不能同时叠加 CREATE_NO_WINDOW，否则 Windows 内核会断开伪控制台绑定导致子进程无控制台句柄。
	childproc.EnsureParentJob()
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(
		appPtr,
		cmdLinePtr,
		nil,
		nil,
		false,
		flags,
		envPtr,
		dirPtr,
		&siEx.StartupInfo,
		&pi,
	); err != nil {
		return err
	}
	defer windows.CloseHandle(pi.Process)
	job := childproc.BindTask(pi.Process)
	if job != 0 {
		defer windows.CloseHandle(job)
	}
	_, resumeErr := windows.ResumeThread(pi.Thread)
	_ = windows.CloseHandle(pi.Thread)
	if resumeErr != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		return resumeErr
	}

	s.mu.Lock()
	s.enter = "\r"
	s.conpty = true
	s.stdin = ptyInWrite
	s.mu.Unlock()

	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		_, _ = io.Copy(out, ptyOutRead)
	}()

	procDone := make(chan struct{})
	go func() {
		defer close(procDone)
		_, _ = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	}()

	select {
	case <-procDone:
	case <-ctx.Done():
		if job == 0 || windows.TerminateJobObject(job, 1) != nil {
			_ = childproc.KillProcessTree(pi.ProcessId)
		}
		select {
		case <-procDone:
		case <-time.After(3 * time.Second):
			_ = windows.TerminateProcess(pi.Process, 1)
			<-procDone
		}
	}

	// 先回收仍持有控制台的后代，再等待伪控制台输出排空。
	if job != 0 {
		_ = windows.TerminateJobObject(job, 1)
	}
	var exitCode uint32
	_ = windows.GetExitCodeProcess(pi.Process, &exitCode)

	// 先关输入与 PseudoConsole，使 conhost 冲刷剩余 VT 输出并关闭管道写端，确保 io.Copy 正常收到 EOF。
	closeIn()
	closeHPC()
	<-copyDone
	closeOut()

	if err := ctx.Err(); err != nil {
		return err
	}
	if exitCode != 0 {
		return fmt.Errorf("tdl ConPTY 子进程退出码 %d", exitCode)
	}
	return nil
}
