package proxy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/childproc"
)

const (
	defaultGracefulStopTimeout = 3 * time.Second
	defaultForceKillTimeout    = 2 * time.Second
)

// boundedBuffer 限制内存写入大小，防止子进程输出无限增长。
type boundedBuffer struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - len(b.buf)
	if remaining > 0 {
		if len(p) <= remaining {
			b.buf = append(b.buf, p...)
		} else {
			b.buf = append(b.buf, p[:remaining]...)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (b *boundedBuffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	clear(b.buf)
	b.buf = nil
}

// managedProc 抽象一个已启动的代理核心子进程，便于测试使用 fake 进程。
type managedProc interface {
	Done() <-chan struct{}
	Err() error
	Stop(gracefulTimeout time.Duration) error
	StderrSummary() string
	PID() int
}

// processRunner 负责根据配置字节启动受管子进程。
type processRunner interface {
	Start(ctx context.Context, core Core, config []byte) (managedProc, error)
}

type execProcessRunner struct{}

func (execProcessRunner) Start(ctx context.Context, core Core, config []byte) (managedProc, error) {
	pctx, cancel := context.WithCancel(ctx)
	cmd, err := core.Command(pctx, config)
	if err != nil {
		cancel()
		return nil, err
	}
	// 不把核心输出写入应用日志，只用有界内存缓冲区捕获 stderr 供安全分类。
	stderr := &boundedBuffer{limit: maxStderrCaptureBytes}
	cmd.Stdout = &boundedBuffer{limit: 1024}
	cmd.Stderr = stderr

	wait, err := childproc.Start(cmd)
	if err != nil {
		cancel()
		stderr.Clear()
		return nil, wrapError(CodeCoreStartFailed, "代理核心进程启动失败", err)
	}

	mp := &execManagedProc{
		cmd:    cmd,
		cancel: cancel,
		stderr: stderr,
		done:   make(chan struct{}),
	}
	go func() {
		err := wait()
		mp.mu.Lock()
		mp.err = err
		mp.summary = classifySingBoxError(mp.stderr.String())
		mp.stderr.Clear()
		mp.mu.Unlock()
		close(mp.done)
	}()
	return mp, nil
}

type execManagedProc struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stderr *boundedBuffer
	done   chan struct{}

	mu      sync.Mutex
	err     error
	summary string
	stopped bool
}

func (p *execManagedProc) Done() <-chan struct{} { return p.done }

func (p *execManagedProc) PID() int {
	select {
	case <-p.done:
		return 0
	default:
	}
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return 0
}

func (p *execManagedProc) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *execManagedProc) StderrSummary() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.summary != "" {
		return p.summary
	}
	return classifySingBoxError(p.stderr.String())
}

// Stop 先发送 SIGTERM 优雅退出；超时后调用 cancel() 触发 childproc 进程组强制终止。
// 确保每个成功启动的进程仅等待一次，总耗时受 gracefulTimeout + 2s 控制。
func (p *execManagedProc) Stop(gracefulTimeout time.Duration) error {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		<-p.done
		return nil
	}
	p.stopped = true
	p.mu.Unlock()

	if gracefulTimeout <= 0 {
		gracefulTimeout = defaultGracefulStopTimeout
	}

	// 已经退出的情况直接返回。
	select {
	case <-p.done:
		p.cancel()
		return nil
	default:
	}

	if err := sendGracefulTerm(p.cmd); isGracefulTermUnsupported(err) || errors.Is(err, os.ErrProcessDone) {
		p.cancel()
	} else {
		timer := time.NewTimer(gracefulTimeout)
		defer timer.Stop()

		select {
		case <-p.done:
			p.cancel()
			return nil
		case <-timer.C:
			p.cancel()
		}
	}

	killTimer := time.NewTimer(defaultForceKillTimeout)
	defer killTimer.Stop()

	select {
	case <-p.done:
		return nil
	case <-killTimer.C:
		return errors.New("代理核心进程未能在超时内终止")
	}
}
