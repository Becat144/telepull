// Package proxy 实现内置代理的核心模型、协议解析、安全订阅拉取、sing-box 配置生成与生命周期管理。
package proxy

import (
	"errors"
	"fmt"
)

// 统一错误码，供 API 层与前端展示白名单提示，避免暴露节点 URI、凭据或核心 stderr 原文。
const (
	CodeInvalidInput        = "INVALID_INPUT"
	CodeInvalidMode         = "INVALID_MODE"
	CodeInvalidURI          = "INVALID_URI"
	CodeUnsupportedProtocol = "UNSUPPORTED_PROTOCOL"
	CodeUnsupportedParam    = "UNSUPPORTED_PARAM"
	CodeMissingParam        = "MISSING_PARAM"
	CodeConflictingParam    = "CONFLICTING_PARAM"
	CodeInvalidHost         = "INVALID_HOST"
	CodeInvalidPort         = "INVALID_PORT"
	CodeBlockedAddress      = "BLOCKED_ADDRESS"
	CodePluginForbidden     = "PLUGIN_FORBIDDEN"
	CodeInputTooLarge       = "INPUT_TOO_LARGE"
	CodeTooManyNodes        = "TOO_MANY_NODES"
	CodeTooManySubs         = "TOO_MANY_SUBSCRIPTIONS"
	CodeDuplicateNode       = "DUPLICATE_NODE"
	CodeConfigCorrupted     = "CONFIG_CORRUPTED"
	CodeDecryptFailed       = "DECRYPT_FAILED"
	CodeCoreMissing         = "CORE_MISSING"
	CodeCoreInvalid         = "CORE_INVALID"
	CodeCoreVersion         = "CORE_VERSION_FAILED"
	CodeConfigCheckFailed   = "CONFIG_CHECK_FAILED"
	CodeCoreStartFailed     = "CORE_START_FAILED"
	CodeCoreNotReady        = "CORE_NOT_READY"
	CodeCoreCrashed         = "CORE_CRASHED"
	CodeProxyUnavailable    = "PROXY_UNAVAILABLE"
	CodeSwitchBusy          = "SWITCH_BUSY"
	CodeNodeNotFound        = "NODE_NOT_FOUND"
	CodeSubURLInvalid       = "SUBSCRIPTION_URL_INVALID"
	CodeSubFetchFailed      = "SUBSCRIPTION_FETCH_FAILED"
	CodeSubRedirectBlocked  = "SUBSCRIPTION_REDIRECT_BLOCKED"
	CodeSubTooLarge         = "SUBSCRIPTION_TOO_LARGE"
	CodeSubDecodeFailed     = "SUBSCRIPTION_DECODE_FAILED"
	CodeNodeRemoved         = "NODE_REMOVED_FROM_SUBSCRIPTION"
	CodePortConflict        = "PORT_CONFLICT"
)

// Error 是带有稳定错误码和已脱敏中文说明的错误类型。
type Error struct {
	Code      string
	Message   string
	Permanent bool // 确定性错误，不应触发自动退避重启
	Cause     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("[%s] %s", e.Code, e.Message)
	}
	return e.Code
}

func (e *Error) Unwrap() error { return e.Cause }

func newError(code, msg string) *Error {
	return &Error{Code: code, Message: msg}
}

func newPermanentError(code, msg string) *Error {
	return &Error{Code: code, Message: msg, Permanent: true}
}

func wrapError(code, msg string, cause error) *Error {
	return &Error{Code: code, Message: msg, Cause: cause}
}

func wrapPermanentError(code, msg string, cause error) *Error {
	return &Error{Code: code, Message: msg, Permanent: true, Cause: cause}
}

// ErrorCode 提取错误码；未知错误返回空字符串。
func ErrorCode(err error) string {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// IsPermanent 判断错误是否为确定性故障（配置错误、核心缺失等），不应自动重试。
func IsPermanent(err error) bool {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Permanent
	}
	return false
}

// 常用哨兵错误。
var (
	ErrProxyUnavailable = newError(CodeProxyUnavailable, "内置代理当前不可用，已拒绝静默回退直连")
	ErrSwitchBusy       = newError(CodeSwitchBusy, "已有旧代理实例正在排空连接，请等待当前任务结束后再切换")
	ErrNodeNotFound     = newPermanentError(CodeNodeNotFound, "未找到指定的代理节点")
	ErrConfigCorrupted  = newPermanentError(CodeConfigCorrupted, "代理配置已损坏，已禁止自动直连")
)
