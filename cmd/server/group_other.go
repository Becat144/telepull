//go:build !linux

package main

import "context"

// 非 Linux 主机不能替代飞牛的进程组与父进程死亡信号测试。
func probeProcessGroup(context.Context) (string, error) { return "", nil }
