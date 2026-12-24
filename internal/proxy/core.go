package proxy

import (
	"context"
	"os/exec"
)

// Core 抽象内置代理核心（第一阶段仅实现 sing-box）。
type Core interface {
	Name() string
	Version(ctx context.Context) (string, error)
	BuildConfig(node Node, endpoint Endpoint) ([]byte, error)
	Check(ctx context.Context, config []byte) error
	Command(ctx context.Context, config []byte) (*exec.Cmd, error)
}
