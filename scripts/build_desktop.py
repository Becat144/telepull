"""Windows / macOS Wails v2 桌面端一键打包脚本，仅依赖 Python 3.9+ 标准库。

流程：构建前端 -> 调用 wails build -> 下载并强校验目标平台 tdl / sing-box ->
组装 Windows 便携 zip 或 macOS .app / .dmg -> 输出 SHA-256 校验清单。
"""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import json
import plistlib
import os
from pathlib import Path
import platform as platform_mod
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import zipfile
from typing import Any, Iterator, Optional

# Windows CI 默认使用 cp1252 控制台编码，强制 UTF-8 避免中文日志触发 UnicodeEncodeError。
for _stream in (sys.stdout, sys.stderr):
    if hasattr(_stream, "reconfigure"):
        try:
            _stream.reconfigure(encoding="utf-8", errors="replace")
        except (OSError, ValueError):
            pass

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import binary_assets

ROOT = SCRIPT_DIR.parent
DIST = ROOT / "dist"
DESKTOP_DIR = ROOT / "cmd" / "desktop"
BUILD_BIN_DIR = DESKTOP_DIR / "build" / "bin"
WEB_DIR = ROOT / "web"
LICENSE_SRC_DIR = ROOT / "fpk" / "THIRD_PARTY_LICENSES"
MANIFEST = binary_assets.load_manifest()
TDL_VERSION = MANIFEST["tdl"]["version"]
SING_BOX_VERSION = MANIFEST["sing-box"]["version"]
DEFAULT_VERSION = "2.6.0"
APP_NAME = "TelePull"
# zip 条目使用固定时间戳，保证同输入产物可复现。
FIXED_ZIP_TIME = (2024, 1, 1, 0, 0, 0)
VERSION_RE = re.compile(r"(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}(?:-[A-Za-z0-9.-]+)?", re.ASCII)

TARGETS = {
    "windows-amd64": ("windows", "amd64"),
    "windows-arm64": ("windows", "arm64"),
    "darwin-arm64": ("darwin", "arm64"),
    "darwin-amd64": ("darwin", "amd64"),
}
PLATFORM_CHOICES = ("auto", *TARGETS)
VARIANT_CHOICES = ("full", "lite", "all")


def run(cmd: list[Any], *, cwd: Optional[Path] = None, env: Optional[dict[str, str]] = None) -> None:
    printable = " ".join(str(part) for part in cmd)
    print(f"执行: {printable}", flush=True)
    subprocess.run(
        [str(part) for part in cmd],
        cwd=str(cwd) if cwd is not None else None,
        env=env,
        check=True,
    )


def npm_command() -> str:
    return "npm.cmd" if os.name == "nt" else "npm"


def detect_host_platform() -> str:
    machine = platform_mod.machine().strip().lower()
    if machine in ("amd64", "x86_64", "x64"):
        cpu = "amd64"
    elif machine in ("arm64", "aarch64"):
        cpu = "arm64"
    else:
        raise ValueError(f"无法识别宿主 CPU 架构: {platform_mod.machine()}")
    if sys.platform.startswith("win"):
        return f"windows-{cpu}"
    if sys.platform == "darwin":
        return f"darwin-{cpu}"
    raise ValueError(
        f"桌面端仅支持在 Windows 或 macOS 上自动构建（当前: {sys.platform}）；"
        "可显式指定 --platform 并使用 --skip-wails 仅组装已有产物"
    )


def detect_app_name() -> str:
    """读取 wails.json 的产物名，缺省回退 TelePull。"""
    config_path = DESKTOP_DIR / "wails.json"
    if not config_path.is_file():
        return APP_NAME
    try:
        data = json.loads(config_path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return APP_NAME
    if not isinstance(data, dict):
        return APP_NAME
    raw = str(data.get("outputfilename") or data.get("name") or APP_NAME).strip()
    if raw.lower().endswith(".exe"):
        raw = raw[:-4]
    return raw or APP_NAME


def git_commit() -> str:
    if not shutil.which("git"):
        return "unknown"
    try:
        rev = subprocess.run(
            ["git", "rev-parse", "--verify", "HEAD"],
            cwd=ROOT,
            capture_output=True,
            text=True,
            check=False,
        )
    except OSError:
        return "unknown"
    return rev.stdout.strip() if rev.returncode == 0 and rev.stdout.strip() else "unknown"


def build_frontend() -> None:
    npm = npm_command()
    run([npm, "ci"], cwd=WEB_DIR)
    run([npm, "run", "typecheck"], cwd=WEB_DIR)
    run([npm, "run", "build"], cwd=WEB_DIR)


def require_webdist() -> Path:
    """强制校验前端构建产物非空，防止打出返回 HTTP 503 的空壳安装包。"""
    webdist = ROOT / "internal" / "server" / "webdist"
    index_file = webdist / "index.html"
    if not index_file.is_file() or index_file.is_symlink():
        raise ValueError(
            f"缺少前端构建产物 {index_file}，请先构建 web 前端（--skip-frontend 仅在产物已存在时可用）"
        )
    static_assets = [
        path
        for path in webdist.rglob("*")
        if path.is_file()
        and not path.is_symlink()
        and path != index_file
        and path.name not in (".gitkeep", ".DS_Store", "Thumbs.db")
    ]
    if not static_assets:
        raise ValueError(f"前端构建产物目录缺少静态资源文件: {webdist}")
    return webdist


def resolve_wails_bin() -> str:
    found = shutil.which("wails")
    if found:
        return found
    candidates: list[Path] = []
    go_bin = shutil.which("go")
    if go_bin:
        try:
            gopath = subprocess.run(
                [go_bin, "env", "GOPATH"],
                capture_output=True,
                text=True,
                check=True,
            ).stdout.strip()
            if gopath:
                exe = "wails.exe" if os.name == "nt" else "wails"
                candidates.append(Path(gopath) / "bin" / exe)
        except (OSError, subprocess.CalledProcessError):
            pass
    home_bin = Path.home() / "go" / "bin"
    candidates.extend([home_bin / "wails.exe", home_bin / "wails"])
    for candidate in candidates:
        if candidate.is_file():
            return str(candidate)
    raise ValueError(
        "未找到 wails CLI，请先执行: go install github.com/wailsapp/wails/v2/cmd/wails@v2.12.0"
    )


@contextmanager
def temporary_wails_version(version: str) -> Iterator[None]:
    """在 wails build 期间临时同步 wails.json 的 productVersion，结束后恢复原文件内容。"""
    config_path = DESKTOP_DIR / "wails.json"
    if not config_path.is_file():
        raise ValueError(f"缺少 Wails 配置文件: {config_path}")
    original = config_path.read_bytes()
    try:
        data = json.loads(original.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise ValueError(f"无法解析 Wails 配置文件 {config_path}: {exc}") from exc
    if not isinstance(data, dict):
        raise ValueError(f"Wails 配置文件顶层必须为 JSON 对象: {config_path}")
    info = data.get("info")
    if info is None:
        info = {}
        data["info"] = info
    elif not isinstance(info, dict):
        raise ValueError(f"Wails 配置文件 info 字段必须为 JSON 对象: {config_path}")
    if str(info.get("productVersion", "")) == version:
        yield
        return
    info["productVersion"] = version
    try:
        config_path.write_text(
            json.dumps(data, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )
        yield
    finally:
        config_path.write_bytes(original)


def build_wails(platform_key: str, version: str, *, nsis: bool) -> None:
    os_name, goarch = TARGETS[platform_key]
    if not DESKTOP_DIR.is_dir() or not (DESKTOP_DIR / "go.mod").is_file():
        raise ValueError(f"缺少 Wails 桌面端子模块目录: {DESKTOP_DIR}")
    wails = resolve_wails_bin()
    commit = git_commit()
    build_time = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    ldflags = (
        f"-s -w -X main.version={version} "
        f"-X main.commit={commit} -X main.buildTime={build_time} "
        f"-X github.com/tg-fnos-dl/tg-fnos-dl/internal/server.Version={version}"
    )
    cmd: list[Any] = [
        wails,
        "build",
        "-clean",
        "-platform",
        f"{os_name}/{goarch}",
        "-ldflags",
        ldflags,
    ]
    if os_name == "windows":
        # 未安装 WebView2 Runtime 的 Windows 机器自动下载补齐运行库。
        cmd.extend(["-webview2", "download"])
        if nsis:
            cmd.append("-nsis")
    env = dict(os.environ)
    if os_name == "darwin":
        env["CGO_ENABLED"] = "1"
    with temporary_wails_version(version):
        run(cmd, cwd=DESKTOP_DIR, env=env)


def locate_built_artifacts(platform_key: str, app_name: str) -> Path:
    """定位 wails build 产出的 Windows exe 或 macOS .app 包。"""
    os_name, _ = TARGETS[platform_key]
    if os_name == "windows":
        expected = BUILD_BIN_DIR / f"{app_name}.exe"
        if expected.is_file():
            return expected
        fallback = BUILD_BIN_DIR / f"{APP_NAME}.exe"
        if fallback.is_file():
            return fallback
        candidates = sorted(
            path
            for path in BUILD_BIN_DIR.glob("*.exe")
            if "installer" not in path.name.lower()
        ) if BUILD_BIN_DIR.is_dir() else []
        if len(candidates) == 1:
            return candidates[0]
        raise ValueError(
            f"未找到 Wails Windows 产物（期望 {expected}），请先执行 wails build 或移除 --skip-wails"
        )
    expected_app = BUILD_BIN_DIR / f"{app_name}.app"
    if expected_app.is_dir():
        return expected_app
    fallback_app = BUILD_BIN_DIR / f"{APP_NAME}.app"
    if fallback_app.is_dir():
        return fallback_app
    candidates = sorted(
        path for path in BUILD_BIN_DIR.glob("*.app") if path.is_dir()
    ) if BUILD_BIN_DIR.is_dir() else []
    if len(candidates) == 1:
        return candidates[0]
    raise ValueError(
        f"未找到 Wails macOS 产物（期望 {expected_app}），请先执行 wails build 或移除 --skip-wails"
    )


def find_nsis_installer(platform_key: str) -> Optional[Path]:
    if not BUILD_BIN_DIR.is_dir():
        return None
    _, goarch = TARGETS[platform_key]
    candidates = sorted(BUILD_BIN_DIR.glob("*installer*.exe"))
    for candidate in candidates:
        if goarch in candidate.name.lower():
            return candidate
    return candidates[0] if candidates else None


def artifact_stem(platform_key: str, variant: str, version: str) -> str:
    os_name, goarch = TARGETS[platform_key]
    label = "windows" if os_name == "windows" else "macos"
    suffix = "" if variant == "full" else "-lite"
    return f"{APP_NAME}-{version}-{label}-{goarch}{suffix}"


def install_licenses(dest_dir: Path) -> None:
    if not LICENSE_SRC_DIR.is_dir():
        raise ValueError(f"缺少第三方许可证目录: {LICENSE_SRC_DIR}")
    dest_dir.mkdir(parents=True, exist_ok=True)
    for item in sorted(LICENSE_SRC_DIR.iterdir(), key=lambda p: p.name):
        if item.is_file():
            shutil.copy2(item, dest_dir / item.name)
    root_license = ROOT / "LICENSE"
    if root_license.is_file():
        shutil.copy2(root_license, dest_dir / "tg-fnos-dl-LICENSE")


def install_runtime_binaries(
    platform_key: str,
    dest_dir: Path,
    *,
    include_sing_box: bool,
    args: argparse.Namespace,
) -> list[dict[str, Any]]:
    dest_dir.mkdir(parents=True, exist_ok=True)
    suffix = ".exe" if platform_key.startswith("windows-") else ""
    components = [
        binary_assets.install_component(
            "tdl",
            platform_key,
            dest_dir / f"tdl{suffix}",
            cache_dir=args.tdl_cache_dir,
            offline=args.offline,
            manifest=MANIFEST,
        )
    ]
    if include_sing_box:
        components.append(
            binary_assets.install_component(
                "sing-box",
                platform_key,
                dest_dir / f"sing-box{suffix}",
                cache_dir=args.cache_dir,
                offline=args.offline,
                manifest=MANIFEST,
            )
        )
    for info in components:
        print(
            f"组件 {info['component']} {info['version']} ({info['platform']}/{info['source']}) "
            f"{info['size']} 字节 SHA-256 {info['binary_sha256']}",
            flush=True,
        )
    for item in dest_dir.iterdir():
        if item.is_file():
            item.chmod(0o755)
    return components


def _zip_file_mode(path: Path) -> int:
    mode = stat.S_IMODE(path.stat().st_mode)
    if path.suffix.lower() in (".exe", ".dll") or path.parent.name == "bin" or (mode & 0o111):
        return 0o755
    return (mode & 0o777) or 0o644


def _add_path_to_zip(zf: zipfile.ZipFile, path: Path, arcname: str) -> None:
    if path.is_symlink():
        # 保留 macOS .app 内部符号链接（指向相对路径）。
        info = zipfile.ZipInfo(arcname, date_time=FIXED_ZIP_TIME)
        info.create_system = 3
        info.external_attr = (stat.S_IFLNK | 0o777) << 16
        zf.writestr(info, os.readlink(path))
        return
    if path.is_dir():
        dir_name = arcname.rstrip("/") + "/"
        info = zipfile.ZipInfo(dir_name, date_time=FIXED_ZIP_TIME)
        info.create_system = 3
        info.external_attr = ((stat.S_IFDIR | 0o755) << 16) | 0x10
        zf.writestr(info, b"")
        for child in sorted(path.iterdir(), key=lambda p: p.name):
            _add_path_to_zip(zf, child, f"{arcname.rstrip('/')}/{child.name}")
        return
    if not path.is_file():
        raise ValueError(f"不支持的归档条目类型: {path}")
    info = zipfile.ZipInfo(arcname, date_time=FIXED_ZIP_TIME)
    info.create_system = 3
    info.external_attr = _zip_file_mode(path) << 16
    info.compress_type = zipfile.ZIP_DEFLATED
    with path.open("rb") as src, zf.open(info, "w") as dst:
        shutil.copyfileobj(src, dst, length=1 << 20)


def write_tree_zip(zip_path: Path, top_path: Path, top_arcname: str) -> None:
    zip_path.parent.mkdir(parents=True, exist_ok=True)
    tmp_zip = zip_path.with_name(f".{zip_path.name}.tmp")
    tmp_zip.unlink(missing_ok=True)
    try:
        with zipfile.ZipFile(tmp_zip, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=6) as zf:
            _add_path_to_zip(zf, top_path, top_arcname)
        tmp_zip.replace(zip_path)
    finally:
        tmp_zip.unlink(missing_ok=True)


def package_windows(
    platform_key: str,
    variant: str,
    version: str,
    win_exe: Path,
    args: argparse.Namespace,
) -> Path:
    # 组装前校验 Windows 主程序 PE 架构，防止 --skip-wails 将错误架构产物打入安装包。
    binary_assets.validate_binary(win_exe, platform_key)
    stem = artifact_stem(platform_key, variant, version)
    include_sing_box = variant == "full"
    dest = DIST / f"{stem}.zip"
    with tempfile.TemporaryDirectory(dir=DIST, prefix="stage-desktop-") as tmp:
        root = Path(tmp) / stem
        root.mkdir(parents=True)
        shutil.copy2(win_exe, root / f"{APP_NAME}.exe")
        install_runtime_binaries(
            platform_key,
            root / "bin",
            include_sing_box=include_sing_box,
            args=args,
        )
        install_licenses(root / "THIRD_PARTY_LICENSES")
        write_tree_zip(dest, root, stem)
    print(f"{dest.name}  {dest.stat().st_size} 字节  SHA-256 {binary_assets.digest(dest)}", flush=True)
    return dest


def package_macos(
    platform_key: str,
    variant: str,
    version: str,
    app_bundle: Path,
    args: argparse.Namespace,
) -> list[Path]:
    stem = artifact_stem(platform_key, variant, version)
    include_sing_box = variant == "full"
    artifacts: list[Path] = []
    with tempfile.TemporaryDirectory(dir=DIST, prefix="stage-desktop-") as tmp:
        stage_root = Path(tmp)
        staged_app = stage_root / f"{APP_NAME}.app"
        shutil.copytree(app_bundle, staged_app, symlinks=True)
        contents = staged_app / "Contents"
        with (contents / "Info.plist").open("rb") as stream:
            info = plistlib.load(stream)
        name = info.get("CFBundleExecutable") if isinstance(info, dict) else None
        if not isinstance(name, str) or not name or Path(name).name != name:
            raise ValueError("Info.plist 中的 CFBundleExecutable 无效")
        main_bin = contents / "MacOS" / name
        if not main_bin.is_file() or any(item.is_symlink() for item in (contents, main_bin.parent, main_bin)) or not os.access(main_bin, os.X_OK):
            raise ValueError(f"应用包缺少可执行的主程序或包含重定向: {main_bin}")
        binary_assets.validate_binary(main_bin, platform_key)
        resources = staged_app / "Contents" / "Resources"
        resources.mkdir(parents=True, exist_ok=True)
        install_runtime_binaries(
            platform_key,
            resources / "bin",
            include_sing_box=include_sing_box,
            args=args,
        )
        install_licenses(resources / "THIRD_PARTY_LICENSES")
        for name in ["tdl"] + (["sing-box"] if include_sing_box else []):
            (resources / "bin" / name).chmod(0o755)

        identity = os.environ.get("APPLE_CODESIGN_IDENTITY", "").strip()
        if identity:
            codesign = shutil.which("codesign")
            if not codesign:
                raise ValueError("已设置 APPLE_CODESIGN_IDENTITY 但未找到 codesign 命令")
            run([
                codesign,
                "--force",
                "--deep",
                "--options",
                "runtime",
                "--sign",
                identity,
                str(staged_app),
            ])

        hdiutil = shutil.which("hdiutil")
        if hdiutil:
            apps_link = stage_root / "Applications"
            if not apps_link.exists() and not apps_link.is_symlink():
                os.symlink("/Applications", apps_link)
            dmg = DIST / f"{stem}.dmg"
            dmg.unlink(missing_ok=True)
            run([
                hdiutil,
                "create",
                "-volname",
                APP_NAME,
                "-srcfolder",
                str(stage_root),
                "-ov",
                "-format",
                "UDZO",
                str(dmg),
            ])
            artifacts.append(dmg)
        else:
            # 非 macOS 宿主无 hdiutil 时退化为 .app.zip，保留完整应用包结构。
            zip_path = DIST / f"{stem}.app.zip"
            write_tree_zip(zip_path, staged_app, f"{APP_NAME}.app")
            artifacts.append(zip_path)
    for artifact in artifacts:
        print(
            f"{artifact.name}  {artifact.stat().st_size} 字节  "
            f"SHA-256 {binary_assets.digest(artifact)}",
            flush=True,
        )
    return artifacts


def update_checksums(artifacts: list[Path], checksum_file: Path) -> None:
    entries: dict[str, str] = {}
    if checksum_file.is_file():
        for line in checksum_file.read_text(encoding="utf-8").splitlines():
            parts = line.strip().split(None, 1)
            if len(parts) != 2:
                continue
            digest_value, name = parts[0].lower(), parts[1].lstrip("*").strip()
            if binary_assets._SHA256_RE.fullmatch(digest_value) and name:
                entries[name] = digest_value
    for artifact in artifacts:
        entries[artifact.name] = binary_assets.digest(artifact)
    checksum_file.parent.mkdir(parents=True, exist_ok=True)
    content = "".join(f"{entries[name]}  {name}\n" for name in sorted(entries))
    checksum_file.write_text(content, encoding="utf-8")
    print(f"已输出 SHA-256 校验清单: {checksum_file}", flush=True)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--platform",
        choices=PLATFORM_CHOICES,
        default="auto",
        help="目标平台，默认 auto（按宿主系统与 CPU 自动识别）",
    )
    parser.add_argument(
        "--variant",
        choices=VARIANT_CHOICES,
        default="full",
        help="full=包含 sing-box；lite=仅 tdl；all=两者都构建",
    )
    parser.add_argument("--version", default=DEFAULT_VERSION, help="应用版本号，例如 2.6.0")
    parser.add_argument("--skip-frontend", action="store_true", help="跳过 web 前端 npm ci / typecheck / build")
    parser.add_argument("--skip-wails", action="store_true", help="跳过 wails build，仅组装已有构建产物")
    parser.add_argument("--nsis", action="store_true", help="Windows 平台额外生成 Wails NSIS 安装器")
    parser.add_argument(
        "--tdl-cache-dir",
        type=Path,
        default=DIST / "tdl-cache" / TDL_VERSION,
        help="tdl 发布归档缓存目录",
    )
    parser.add_argument(
        "--cache-dir",
        "--proxy-cache-dir",
        dest="cache_dir",
        type=Path,
        default=DIST / "proxy-cache" / "sing-box" / SING_BOX_VERSION,
        help="sing-box 发布归档缓存目录",
    )
    parser.add_argument("--offline", action="store_true", help="离线模式，缺少缓存文件时直接失败而不联网")
    args = parser.parse_args()

    if not VERSION_RE.fullmatch(args.version):
        parser.error("版本号应为 2.6.0 或 2.6.0-beta.1 等格式")
    platform_key = detect_host_platform() if args.platform == "auto" else args.platform
    if args.nsis and not platform_key.startswith("windows-"):
        parser.error("--nsis 仅支持 Windows 平台")
    DIST.mkdir(parents=True, exist_ok=True)
    app_name = detect_app_name()

    if not args.skip_frontend:
        build_frontend()
    require_webdist()
    if not args.skip_wails:
        build_wails(platform_key, args.version, nsis=args.nsis)

    built = locate_built_artifacts(platform_key, app_name)
    variants = ["full", "lite"] if args.variant == "all" else [args.variant]
    artifacts: list[Path] = []
    for variant in variants:
        print(f"开始组装 {platform_key} {variant} ({args.version})", flush=True)
        if platform_key.startswith("windows-"):
            artifacts.append(package_windows(platform_key, variant, args.version, built, args))
        else:
            artifacts.extend(package_macos(platform_key, variant, args.version, built, args))

    if args.nsis:
        installer = find_nsis_installer(platform_key)
        if installer is None:
            raise ValueError("已指定 --nsis 但未找到 Wails 生成的 NSIS 安装器")
        _, goarch = TARGETS[platform_key]
        dest = DIST / f"{APP_NAME}-{args.version}-windows-{goarch}-setup.exe"
        shutil.copy2(installer, dest)
        print(f"{dest.name}  {dest.stat().st_size} 字节  SHA-256 {binary_assets.digest(dest)}", flush=True)
        artifacts.append(dest)

    update_checksums(artifacts, DIST / "SHA256SUMS-desktop.txt")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError, zipfile.BadZipFile) as exc:
        sys.exit(f"桌面端打包失败：{exc}")
