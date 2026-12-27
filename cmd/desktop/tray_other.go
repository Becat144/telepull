//go:build !windows && !darwin

package main

// 其他平台不启用系统托盘，关闭窗口时安全回退为直接退出。
func startTray(_ *DesktopApp) error { return nil }

func stopTray() {}

func trayAvailable() bool { return false }
