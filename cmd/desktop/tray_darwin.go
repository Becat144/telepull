//go:build darwin

package main

// 说明：Wails v2 在 macOS 上将窗口关闭与 Cmd+Q 合并到同一条 OnBeforeClose 路径，
// 若在此平台把关闭默认拦截为隐藏窗口，用户无法通过 Cmd+Q 真正退出应用。
// 因此 macOS 不注册托盘，trayAvailable 返回 false，关闭窗口按「退出」安全处理，
// 避免出现窗口与托盘均不可见却锁死进程的幽灵状态。

func startTray(_ *DesktopApp) error { return nil }

func stopTray() {}

func trayAvailable() bool { return false }
