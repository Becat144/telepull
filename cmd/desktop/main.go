// TelePull 桌面端入口：以 Wails v2 独立窗口承载内嵌的 Web 管理台。
package main

import (
	_ "embed"

	"github.com/tg-fnos-dl/tg-fnos-dl/internal/server"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wailsmac "github.com/wailsapp/wails/v2/pkg/options/mac"
	wailswindows "github.com/wailsapp/wails/v2/pkg/options/windows"
)

// version 与 cmd/server 及内部服务默认版本号保持统一。
var version = "2.5.6"

//go:embed build/appicon.png
var appIcon []byte

func main() {
	if version != "" {
		server.Version = version
	}
	app := newDesktopApp()
	err := wails.Run(&options.App{
		Title:            appName,
		Width:            1280,
		Height:           820,
		MinWidth:         960,
		MinHeight:        640,
		BackgroundColour: &options.RGBA{R: 11, G: 13, B: 18, A: 255},
		AssetServer: &assetserver.Options{
			Handler: app.assetHandler(),
		},
		OnStartup:     app.onStartup,
		OnBeforeClose: app.onBeforeClose,
		OnShutdown:    app.onShutdown,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "com.telepull.desktop.v2",
			OnSecondInstanceLaunch: func(_ options.SecondInstanceData) {
				app.ShowMainWindow()
			},
		},
		Windows: &wailswindows.Options{
			Theme: wailswindows.Dark,
		},
		Mac: &wailsmac.Options{
			Appearance: wailsmac.NSAppearanceNameDarkAqua,
			About: &wailsmac.AboutInfo{
				Title:   appName,
				Message: "TelePull 桌面端",
				Icon:    appIcon,
			},
		},
	})
	if err != nil {
		_ = app.Shutdown()
		reportFatalError(appName+" 启动失败", err.Error())
		return
	}
	_ = app.Shutdown()
}
