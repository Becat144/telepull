//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	fatalUser32         = windows.NewLazySystemDLL("user32.dll")
	procFatalMessageBox = fatalUser32.NewProc("MessageBoxW")
)

// reportFatalError 在 Windows GUI 模式下通过原生消息框提示致命启动错误。
func reportFatalError(title, message string) {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	messagePtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	const mbOK, mbIconError = 0x00000000, 0x00000010
	_, _, _ = procFatalMessageBox.Call(
		0,
		uintptr(unsafe.Pointer(messagePtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbOK|mbIconError,
	)
}
