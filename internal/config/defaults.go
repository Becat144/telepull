package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var defaultPlatformPathsFn = DefaultPlatformPaths

// DefaultPlatformPaths 返回指定平台在未显式配置环境变量时的默认状态目录与默认下载根目录。
// fnos / synology / linux 保持严格模式，返回空字符串而不作隐式回填。
func DefaultPlatformPaths(platform string) (pkgVar string, downloadRoot string, err error) {
	switch platform {
	case PlatformDocker:
		return defaultPlatformPathsWith(platform, "", "")
	case PlatformWindows, PlatformDarwin:
		configBase, err := os.UserConfigDir()
		if err != nil {
			return "", "", fmt.Errorf("无法定位用户配置目录: %w", err)
		}
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return "", "", fmt.Errorf("无法定位用户主目录: %w", err)
		}
		return defaultPlatformPathsWith(platform, configBase, homeDir)
	case PlatformFnOS, PlatformSynology, PlatformLinux:
		return "", "", nil
	default:
		return "", "", fmt.Errorf("不支持的平台: %s", platform)
	}
}

func defaultPlatformPathsWith(platform, configBase, homeDir string) (pkgVar string, downloadRoot string, err error) {
	switch platform {
	case PlatformDocker:
		return "/data", "/downloads", nil
	case PlatformWindows, PlatformDarwin:
		if strings.TrimSpace(configBase) == "" {
			return "", "", errors.New("用户配置基础目录为空")
		}
		if strings.TrimSpace(homeDir) == "" {
			return "", "", errors.New("用户主目录为空")
		}
		return filepath.Join(configBase, "TelePull"), filepath.Join(homeDir, "Downloads", "TelePull"), nil
	case PlatformFnOS, PlatformSynology, PlatformLinux:
		return "", "", nil
	default:
		return "", "", fmt.Errorf("不支持的平台: %s", platform)
	}
}
