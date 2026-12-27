//go:build !windows

package main

import (
	"fmt"
	"os"
)

// reportFatalError 在非 Windows 平台将致命启动错误输出到标准错误。
func reportFatalError(title, message string) {
	_, _ = fmt.Fprintf(os.Stderr, "%s: %s\n", title, message)
}
