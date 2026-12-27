//go:build windows

package main

import (
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	trayClassName         = "TelePullTrayWindowClass"
	trayCallbackMessage   = 0x8000 + 1 // WM_APP + 1
	trayIconID            = 1
	wmClose               = 0x0010
	wmDestroy             = 0x0002
	wmLeftButtonUp        = 0x0202
	wmLeftButtonDouble    = 0x0203
	wmRightButtonUp       = 0x0205
	wmNull                = 0x0000
	nimAdd                = 0x00000000
	nimDelete             = 0x00000002
	nifMessage            = 0x00000001
	nifIcon               = 0x00000002
	nifTip                = 0x00000004
	mfString              = 0x00000000
	mfSeparator           = 0x00000800
	tpmRightButton        = 0x00000002
	tpmBottomAlign        = 0x00000020
	tpmReturnCmd          = 0x00000100
	idiApplication        = 32512
	idcArrow              = 32512
	trayMenuShow          = 1
	trayMenuOpenDownloads = 2
	trayMenuQuit          = 3
)

var (
	trayUser32  = windows.NewLazySystemDLL("user32.dll")
	trayShell32 = windows.NewLazySystemDLL("shell32.dll")
	trayKernel  = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW = trayUser32.NewProc("RegisterClassExW")
	procCreateWindowExW  = trayUser32.NewProc("CreateWindowExW")
	procDefWindowProcW   = trayUser32.NewProc("DefWindowProcW")
	procGetMessageW      = trayUser32.NewProc("GetMessageW")
	procTranslateMessage = trayUser32.NewProc("TranslateMessage")
	procDispatchMessageW = trayUser32.NewProc("DispatchMessageW")
	procPostMessageW     = trayUser32.NewProc("PostMessageW")
	procPostQuitMessage  = trayUser32.NewProc("PostQuitMessage")
	procDestroyWindow    = trayUser32.NewProc("DestroyWindow")
	procLoadIconW        = trayUser32.NewProc("LoadIconW")
	procLoadCursorW      = trayUser32.NewProc("LoadCursorW")
	procCreatePopupMenu  = trayUser32.NewProc("CreatePopupMenu")
	procAppendMenuW      = trayUser32.NewProc("AppendMenuW")
	procTrackPopupMenu   = trayUser32.NewProc("TrackPopupMenu")
	procDestroyMenu      = trayUser32.NewProc("DestroyMenu")
	procSetForegroundWnd = trayUser32.NewProc("SetForegroundWindow")
	procGetCursorPos     = trayUser32.NewProc("GetCursorPos")
	procGetModuleHandleW = trayKernel.NewProc("GetModuleHandleW")
	procShellNotifyIconW = trayShell32.NewProc("Shell_NotifyIconW")
)

var (
	trayMu      sync.Mutex
	trayApp     *DesktopApp
	trayHWND    windows.Handle
	trayDone    chan struct{}
	trayRunning bool
)

type trayWndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type trayPoint struct {
	x, y int32
}

type trayMessage struct {
	hwnd     windows.Handle
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       trayPoint
	lPrivate uint32
}

type trayGUID struct {
	data1 uint32
	data2 uint16
	data3 uint16
	data4 [8]byte
}

type trayNotifyIconData struct {
	cbSize           uint32
	hWnd             windows.Handle
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            windows.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         trayGUID
	hBalloonIcon     windows.Handle
}

var trayWindowProcCallback = syscall.NewCallback(trayWindowProc)

// startTray 在独立 OS 线程中注册消息窗口与托盘图标。
func startTray(app *DesktopApp) error {
	trayMu.Lock()
	if trayRunning {
		trayMu.Unlock()
		return nil
	}
	trayApp = app
	trayMu.Unlock()

	resultCh := make(chan error, 1)
	go trayMessageLoop(resultCh)
	if err := <-resultCh; err != nil {
		trayMu.Lock()
		trayApp = nil
		trayMu.Unlock()
		return err
	}
	return nil
}

func trayMessageLoop(resultCh chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInstance, _, _ := procGetModuleHandleW.Call(0)
	className, err := windows.UTF16PtrFromString(trayClassName)
	if err != nil {
		resultCh <- err
		return
	}
	windowTitle, err := windows.UTF16PtrFromString(appName + " 托盘")
	if err != nil {
		resultCh <- err
		return
	}

	wc := trayWndClassEx{
		cbSize:        uint32(unsafe.Sizeof(trayWndClassEx{})),
		lpfnWndProc:   trayWindowProcCallback,
		hInstance:     windows.Handle(hInstance),
		hIcon:         windows.Handle(loadTrayIcon(hInstance)),
		hCursor:       windows.Handle(loadArrowCursor()),
		lpszClassName: className,
	}
	atom, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		resultCh <- fmt.Errorf("注册托盘窗口类失败: %w", regErr)
		return
	}
	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(windowTitle)),
		0,
		0, 0, 0, 0,
		0, 0,
		hInstance,
		0,
	)
	if hwnd == 0 {
		resultCh <- fmt.Errorf("创建托盘消息窗口失败: %w", createErr)
		return
	}

	icon := loadTrayIcon(hInstance)
	nid := trayNotifyIconData{
		cbSize:           uint32(unsafe.Sizeof(trayNotifyIconData{})),
		hWnd:             windows.Handle(hwnd),
		uID:              trayIconID,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: trayCallbackMessage,
		hIcon:            windows.Handle(icon),
	}
	copyUTF16(nid.szTip[:], appName)
	ok, _, shellErr := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if ok == 0 {
		procDestroyWindow.Call(hwnd)
		resultCh <- fmt.Errorf("添加系统托盘图标失败: %w", shellErr)
		return
	}

	trayMu.Lock()
	trayHWND = windows.Handle(hwnd)
	trayDone = make(chan struct{})
	done := trayDone
	trayRunning = true
	trayMu.Unlock()

	resultCh <- nil

	var msg trayMessage
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	trayMu.Lock()
	trayHWND = 0
	trayDone = nil
	trayRunning = false
	close(done)
	trayMu.Unlock()
}

// stopTray 投递 WM_CLOSE 并等待托盘消息循环退出，避免残留托盘图标或线程。
func stopTray() {
	trayMu.Lock()
	hwnd := trayHWND
	done := trayDone
	trayMu.Unlock()
	if hwnd == 0 {
		return
	}
	procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

// trayAvailable 返回系统托盘是否已成功创建并可用。
func trayAvailable() bool {
	trayMu.Lock()
	defer trayMu.Unlock()
	return trayRunning
}

func currentTrayApp() *DesktopApp {
	trayMu.Lock()
	defer trayMu.Unlock()
	return trayApp
}

func trayWindowProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	switch message {
	case trayCallbackMessage:
		event := uint32(lParam) & 0xFFFF
		switch event {
		case wmLeftButtonUp, wmLeftButtonDouble:
			if app := currentTrayApp(); app != nil {
				go app.ShowMainWindow()
			}
		case wmRightButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		removeTrayIcon(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

func showTrayMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	textShow, _ := windows.UTF16PtrFromString("打开 TelePull 主窗口")
	textOpen, _ := windows.UTF16PtrFromString("打开默认下载目录")
	textQuit, _ := windows.UTF16PtrFromString("退出 TelePull")
	procAppendMenuW.Call(menu, mfString, trayMenuShow, uintptr(unsafe.Pointer(textShow)))
	procAppendMenuW.Call(menu, mfString, trayMenuOpenDownloads, uintptr(unsafe.Pointer(textOpen)))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	procAppendMenuW.Call(menu, mfString, trayMenuQuit, uintptr(unsafe.Pointer(textQuit)))

	var pt trayPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWnd.Call(hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmRightButton|tpmBottomAlign|tpmReturnCmd,
		uintptr(uint32(pt.x)),
		uintptr(uint32(pt.y)),
		0,
		hwnd,
		0,
	)
	procPostMessageW.Call(hwnd, wmNull, 0, 0)

	app := currentTrayApp()
	switch cmd {
	case trayMenuShow:
		if app != nil {
			go app.ShowMainWindow()
		}
	case trayMenuOpenDownloads:
		if app != nil {
			go openDefaultDownloadDir(app)
		}
	case trayMenuQuit:
		if app != nil {
			go app.QuitApp()
		}
	}
}

func openDefaultDownloadDir(app *DesktopApp) {
	dir := app.defaultDownloadDir()
	if dir == "" {
		return
	}
	if err := revealInFileManager(dir); err != nil {
		slog.Warn("打开默认下载目录失败", "dir", dir, "error", err)
	}
}

func loadTrayIcon(hInstance uintptr) uintptr {
	// Wails 生成的资源组 ID 为 3，部分构建可能使用 1；均失败时退回系统默认应用图标。
	for _, id := range []uintptr{3, 1} {
		if h, _, _ := procLoadIconW.Call(hInstance, id); h != 0 {
			return h
		}
	}
	h, _, _ := procLoadIconW.Call(0, idiApplication)
	return h
}

func loadArrowCursor() uintptr {
	h, _, _ := procLoadCursorW.Call(0, idcArrow)
	return h
}

func removeTrayIcon(hwnd uintptr) {
	nid := trayNotifyIconData{
		cbSize: uint32(unsafe.Sizeof(trayNotifyIconData{})),
		hWnd:   windows.Handle(hwnd),
		uID:    trayIconID,
	}
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func copyUTF16(dst []uint16, s string) {
	u := windows.StringToUTF16(s)
	if len(u) > len(dst) {
		u = u[:len(dst)]
	}
	copy(dst, u)
}
