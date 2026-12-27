package config

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func hasParent(path string) bool { return HasParentSegment(path) }

// HasParentSegment 判断路径中是否存在独立的上级目录段。
func HasParentSegment(path string) bool {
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

// RealDirectory 校验目标自身为真实目录，拒绝符号链接、重解析点（Windows Junction）及非常规文件。
func RealDirectory(dir string) (os.FileInfo, error) {
	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 {
		return nil, errors.New("授权路径必须是真实目录")
	}
	reparse, err := isReparsePoint(clean, info)
	if err != nil {
		return nil, err
	}
	if reparse {
		return nil, errors.New("授权路径不能是符号链接或重解析点")
	}
	return info, nil
}

func sameCanonicalPath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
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
		if _, err := RealDirectory(root); err != nil {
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

func bundledBinaryCandidatesFromDir(exeDir, goos, baseName string) []string {
	if strings.TrimSpace(exeDir) == "" || strings.TrimSpace(baseName) == "" {
		return nil
	}
	name := baseName
	if goos == PlatformWindows && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	out := []string{
		filepath.Join(exeDir, name),
		filepath.Join(exeDir, "bin", name),
	}
	if goos == PlatformDarwin {
		out = append(out, filepath.Clean(filepath.Join(exeDir, "..", "Resources", "bin", name)))
	}
	return out
}

func bundledBinaryCandidates(baseName string) []string {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return nil
	}
	return bundledBinaryCandidatesFromDir(filepath.Dir(real), runtime.GOOS, baseName)
}

var defaultTDLCandidates = []string{
	"/opt/homebrew/bin/tdl",
	"/usr/local/bin/tdl",
	"/usr/bin/tdl",
	"/usr/trim/bin/tdl",
}

// DiscoverTDL 显式路径校验失败时立即报错；空或默认名 "tdl"/"tdl.exe" 时依次探测捆绑二进制、系统候选与 PATH。
func DiscoverTDL(customPath string) (string, error) {
	if customPath != "" && customPath != "tdl" && !strings.EqualFold(customPath, "tdl.exe") {
		return trustedExecutableNamed(customPath, "tdl")
	}
	for _, p := range bundledBinaryCandidates("tdl") {
		if path, err := trustedExecutableNamed(p, "tdl"); err == nil {
			return path, nil
		}
	}
	for _, p := range defaultTDLCandidates {
		if path, err := trustedExecutableNamed(p, "tdl"); err == nil {
			return path, nil
		}
	}
	p, err := exec.LookPath("tdl")
	if err != nil {
		return "", errors.New("未找到可信的 tdl 可执行文件")
	}
	return trustedExecutableNamed(p, "tdl")
}

var defaultFFmpegCandidates = []string{
	"/opt/homebrew/bin/ffmpeg",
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
	for _, p := range bundledBinaryCandidates("ffmpeg") {
		if path, err := trustedExecutableNamed(p, "ffmpeg"); err == nil {
			return path, nil
		}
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
	"/opt/homebrew/bin/sing-box",
	"/usr/bin/sing-box",
	"/usr/local/bin/sing-box",
	"/usr/trim/bin/sing-box",
}

// DiscoverSingBox 显式路径校验失败时直接报错；空或默认名 "sing-box"/"sing-box.exe" 时按捆绑目录、受信任候选路径与 PATH 探测。
func DiscoverSingBox(customPath string) (string, error) {
	if customPath != "" && customPath != "sing-box" && !strings.EqualFold(customPath, "sing-box.exe") {
		return trustedExecutableNamed(customPath, "sing-box")
	}
	for _, p := range bundledBinaryCandidates("sing-box") {
		if path, err := trustedExecutableNamed(p, "sing-box"); err == nil {
			return path, nil
		}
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

func normalizePolicyPath(p string, goos string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if goos == PlatformWindows {
		p = strings.ReplaceAll(p, "/", `\`)
		if len(p) >= 8 && strings.EqualFold(p[:8], `\\?\UNC\`) {
			p = `\\` + p[8:]
		} else if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
			p = p[4:]
		}
		for strings.Contains(p, `\\`) && !strings.HasPrefix(p, `\\`) {
			p = strings.ReplaceAll(p, `\\`, `\`)
		}
		if len(p) > 3 {
			p = strings.TrimRight(p, `\`)
		}
		return strings.ToLower(p)
	}
	p = strings.ReplaceAll(p, `\`, "/")
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if goos == PlatformDarwin {
		return strings.ToLower(p)
	}
	return p
}

func policySep(goos string) string {
	if goos == PlatformWindows {
		return `\`
	}
	return "/"
}

func policyPathEqual(a, b, goos string) bool {
	na, nb := normalizePolicyPath(a, goos), normalizePolicyPath(b, goos)
	return na != "" && nb != "" && na == nb
}

func policyPathEqualOrWithin(target, base, goos string) bool {
	nt, nb := normalizePolicyPath(target, goos), normalizePolicyPath(base, goos)
	if nt == "" || nb == "" {
		return false
	}
	if nt == nb {
		return true
	}
	sep := policySep(goos)
	if strings.HasSuffix(nb, sep) {
		return strings.HasPrefix(nt, nb)
	}
	return strings.HasPrefix(nt, nb+sep)
}

func policyPathStrictWithin(target, base, goos string) bool {
	return !policyPathEqual(target, base, goos) && policyPathEqualOrWithin(target, base, goos)
}

func isPolicyFilesystemRoot(p, goos string) bool {
	np := normalizePolicyPath(p, goos)
	if np == "" {
		return true
	}
	if goos == PlatformWindows {
		if len(np) == 2 && np[1] == ':' {
			return true
		}
		if len(np) == 3 && np[1] == ':' && np[2] == '\\' {
			return true
		}
		if strings.HasPrefix(np, `\\`) {
			parts := strings.FieldsFunc(strings.TrimPrefix(np, `\\`), func(r rune) bool { return r == '\\' })
			return len(parts) <= 2
		}
		return false
	}
	return np == "/"
}

func validateDynamicRootPolicy(goos, real, pkgReal string, getenv func(string) string, homeDir, tempDir string) error {
	if isPolicyFilesystemRoot(real, goos) {
		return errors.New("不能将磁盘或文件系统根目录授权为下载目录")
	}
	if strings.TrimSpace(pkgReal) != "" {
		if policyPathEqualOrWithin(real, pkgReal, goos) || policyPathEqualOrWithin(pkgReal, real, goos) {
			return errors.New("不能授权应用私有状态目录或其父子目录")
		}
	}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}

	switch goos {
	case PlatformWindows:
		subtreeBlocked := []string{
			getenv("SystemRoot"),
			getenv("WINDIR"),
			`C:\Windows`,
			getenv("ProgramFiles"),
			`C:\Program Files`,
			getenv("ProgramFiles(x86)"),
			`C:\Program Files (x86)`,
			getenv("ProgramW6432"),
			getenv("ProgramData"),
			`C:\ProgramData`,
		}
		for _, blocked := range subtreeBlocked {
			if policyPathEqualOrWithin(real, blocked, goos) {
				return errors.New("禁止授权系统保护目录")
			}
		}
		userProfile := strings.TrimSpace(homeDir)
		if userProfile == "" {
			userProfile = strings.TrimSpace(getenv("USERPROFILE"))
		}
		exactBlocked := []string{
			userProfile,
			getenv("USERPROFILE"),
			getenv("APPDATA"),
			getenv("LOCALAPPDATA"),
		}
		if userProfile != "" {
			exactBlocked = append(exactBlocked,
				userProfile+`\AppData`,
				userProfile+`\AppData\Roaming`,
				userProfile+`\AppData\Local`,
			)
		}
		for _, exact := range exactBlocked {
			if policyPathEqual(real, exact, goos) {
				return errors.New("请选择具体的用户子文件夹，不能直接授权用户主目录或应用数据根目录")
			}
		}
	case PlatformDarwin:
		inUserTemp := strings.TrimSpace(tempDir) != "" && policyPathStrictWithin(real, tempDir, goos)
		if !inUserTemp {
			for _, blocked := range []string{
				"/System",
				"/Library",
				"/Applications",
				"/bin",
				"/sbin",
				"/usr",
				"/etc",
				"/private",
				"/var",
				"/dev",
			} {
				if policyPathEqualOrWithin(real, blocked, goos) {
					return errors.New("禁止授权 macOS 系统保护目录")
				}
			}
		}
		home := strings.TrimSpace(homeDir)
		if home == "" {
			home = strings.TrimSpace(getenv("HOME"))
		}
		exactBlocked := []string{"/Users", "/Volumes", home, getenv("HOME")}
		if home != "" {
			exactBlocked = append(exactBlocked, strings.TrimRight(home, "/")+"/Library")
		}
		for _, exact := range exactBlocked {
			if policyPathEqual(real, exact, goos) {
				return errors.New("请选择具体的子目录或外置卷目录，不能直接授权用户主目录或 Library 根目录")
			}
		}
	default:
		inUserTemp := strings.TrimSpace(tempDir) != "" && policyPathStrictWithin(real, tempDir, goos)
		if !inUserTemp {
			for _, blocked := range []string{"/proc", "/sys", "/dev", "/etc", "/bin", "/sbin", "/usr", "/boot", "/root", "/var", "/run"} {
				if policyPathEqualOrWithin(real, blocked, goos) {
					return errors.New("禁止授权系统保护目录")
				}
			}
		}
		home := strings.TrimSpace(homeDir)
		if home == "" {
			home = strings.TrimSpace(getenv("HOME"))
		}
		for _, exact := range []string{home, getenv("HOME"), "/tmp"} {
			if policyPathEqual(real, exact, goos) {
				return errors.New("请选择具体的子文件夹，不能直接授权主目录或临时根目录")
			}
		}
	}
	return nil
}

// ValidateDynamicRoot 校验桌面端通过原生文件夹选择器动态授权的下载根目录。
func ValidateDynamicRoot(dir string, pkgVar string) (string, error) {
	if !filepath.IsAbs(dir) || hasParent(dir) {
		return "", errors.New("路径必须为绝对路径且不能包含上级目录")
	}
	clean := filepath.Clean(dir)
	if _, err := RealDirectory(clean); err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", err
	}
	real = filepath.Clean(real)
	if _, err := RealDirectory(real); err != nil {
		return "", err
	}
	if filepath.Dir(real) == real {
		return "", errors.New("不能将磁盘或文件系统根目录授权为下载目录")
	}
	pkgReal := strings.TrimSpace(pkgVar)
	if pkgReal != "" {
		pkgReal = filepath.Clean(pkgReal)
		if eval, err := filepath.EvalSymlinks(pkgReal); err == nil {
			pkgReal = filepath.Clean(eval)
		}
	}
	homeDir, _ := os.UserHomeDir()
	if homeDir != "" {
		if eval, err := filepath.EvalSymlinks(homeDir); err == nil {
			homeDir = filepath.Clean(eval)
		}
	}
	tempDir := os.TempDir()
	if tempDir != "" {
		if eval, err := filepath.EvalSymlinks(tempDir); err == nil {
			tempDir = filepath.Clean(eval)
		}
	}
	resolveEnv := func(key string) string {
		val := strings.TrimSpace(os.Getenv(key))
		if val == "" {
			return ""
		}
		if eval, err := filepath.EvalSymlinks(val); err == nil {
			return filepath.Clean(eval)
		}
		return filepath.Clean(val)
	}
	if err := validateDynamicRootPolicy(runtime.GOOS, real, pkgReal, resolveEnv, homeDir, tempDir); err != nil {
		return "", err
	}
	return real, nil
}

// ValidateDynamicRootRuntime 复核运行期动态授权根目录，替换为符号链接/Junction 或解析路径变化时立即失效。
func ValidateDynamicRootRuntime(dir string, pkgVar string) error {
	if !filepath.IsAbs(dir) || hasParent(dir) {
		return errors.New("路径必须为绝对路径且不能包含上级目录")
	}
	clean := filepath.Clean(dir)
	if _, err := RealDirectory(clean); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return err
	}
	if !sameCanonicalPath(real, clean) {
		return errors.New("动态授权根目录在运行期被重定向")
	}
	validated, err := ValidateDynamicRoot(clean, pkgVar)
	if err != nil {
		return err
	}
	if !sameCanonicalPath(validated, clean) {
		return errors.New("动态授权根目录校验结果不一致")
	}
	return nil
}
