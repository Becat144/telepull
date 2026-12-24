package config

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func hasParent(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return true
		}
	}
	return false
}

// resolveTarget 只跳过明确不存在的末级。Lstat 可看见悬空链接，解析失败时必须拒绝。
func resolveTarget(target string) (string, error) {
	current := filepath.Clean(target)
	var tail string
	for {
		_, err := os.Lstat(current)
		if err == nil {
			break
		}
		parent := filepath.Dir(current)
		if !errors.Is(err, os.ErrNotExist) || parent == current {
			return "", err
		}
		tail = filepath.Join(filepath.Base(current), tail)
		current = parent
	}
	real, err := filepath.EvalSymlinks(current)
	if err != nil {
		return "", err
	}
	if tail != "" {
		fi, err := os.Stat(real)
		if err != nil {
			return "", err
		}
		if !fi.IsDir() {
			return "", errors.New("目标父路径不是目录")
		}
	}
	return filepath.Join(real, tail), nil
}

// ValidateAllowedPath 返回真实路径，所有后续操作均应使用返回值。
func ValidateAllowedPath(target string, allowedRoots []string) (string, error) {
	if !filepath.IsAbs(target) || hasParent(target) {
		return "", errors.New("路径必须为绝对路径且不能包含上级目录")
	}
	real, err := resolveTarget(target)
	if err != nil {
		return "", err
	}
	for _, root := range allowedRoots {
		if !filepath.IsAbs(root) || hasParent(root) {
			continue
		}
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		info, err := os.Stat(canonical)
		if err != nil || !info.IsDir() {
			continue
		}
		rel, err := filepath.Rel(canonical, real)
		if err == nil && filepath.IsLocal(rel) {
			return real, nil
		}
	}
	return "", errors.New("路径不在已授权的共享目录中")
}

func ProbeWritable(dir string, allowedRoots []string) error {
	real, err := ValidateAllowedPath(dir, allowedRoots)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(real, ".tg-fnos-dl-probe-*")
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}

func trustedExecutableNamed(path, name string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New(name + " 路径必须为绝对路径")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New(name + " 必须是常规文件")
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(filepath.Ext(real), ".exe") {
			return "", errors.New(name + " 必须为可执行文件")
		}
	} else if info.Mode().Perm()&0111 == 0 || info.Mode().Perm()&0002 != 0 {
		return "", errors.New(name + " 不可执行或全局可写")
	}
	if _, err := exec.LookPath(real); err != nil {
		return "", err
	}
	return real, nil
}

func trustedExecutable(path string) (string, error) {
	return trustedExecutableNamed(path, "ffmpeg")
}

var defaultFFmpegCandidates = []string{
	"/usr/bin/ffmpeg",
	"/usr/local/bin/ffmpeg",
	"/usr/trim/bin/ffmpeg",
	"/var/packages/ffmpeg7/target/bin/ffmpeg",
	"/var/packages/ffmpeg6/target/bin/ffmpeg",
	"/var/packages/ffmpeg/target/bin/ffmpeg",
	"/var/packages/VideoStation/target/bin/ffmpeg",
	"/var/packages/CodecPack/target/pack/bin/ffmpeg",
}

// DiscoverFFmpeg 显式路径校验失败时直接报错，自动探测失败可由媒体模块降级。
func DiscoverFFmpeg(customPath string) (string, error) {
	if customPath != "" {
		return trustedExecutableNamed(customPath, "ffmpeg")
	}
	for _, p := range defaultFFmpegCandidates {
		if path, err := trustedExecutableNamed(p, "ffmpeg"); err == nil {
			return path, nil
		}
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", errors.New("未找到可信的 ffmpeg")
	}
	return trustedExecutableNamed(p, "ffmpeg")
}

var defaultSingBoxCandidates = []string{
	"/usr/bin/sing-box",
	"/usr/local/bin/sing-box",
	"/usr/trim/bin/sing-box",
}

// DiscoverSingBox 显式路径校验失败时直接报错；空或默认名 "sing-box" 时按受信任候选路径与 PATH 探测。
func DiscoverSingBox(customPath string) (string, error) {
	if customPath != "" && customPath != "sing-box" {
		return trustedExecutableNamed(customPath, "sing-box")
	}
	for _, p := range defaultSingBoxCandidates {
		if path, err := trustedExecutableNamed(p, "sing-box"); err == nil {
			return path, nil
		}
	}
	p, err := exec.LookPath("sing-box")
	if err != nil {
		return "", errors.New("未找到可信的 sing-box")
	}
	return trustedExecutableNamed(p, "sing-box")
}
