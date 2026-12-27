"""Bash 和 PowerShell 共用的双架构构建入口，仅使用 Python 标准库。"""
import argparse
from datetime import datetime, timezone
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import binary_assets

ROOT = SCRIPT_DIR.parent
DIST = ROOT / "dist"
MANIFEST = binary_assets.load_manifest()
TDL = MANIFEST["tdl"]["version"]
SING_BOX = MANIFEST["sing-box"]["version"]
TARGETS = {
    "x86": "amd64",
    "arm": "arm64",
}
REQUIRED_LICENSES = (
    "NOTICE.txt",
    "tdl-LICENSE",
    "sing-box-LICENSE",
    "GPL-3.0.txt",
    "tg-fnos-dl-LICENSE",
)


def digest(path, algorithm="sha256"):
    return binary_assets.digest(path, algorithm=algorithm)


def require_webdist():
    """强制校验前端构建产物非空，防止打出返回 HTTP 503 的空壳安装包。"""
    webdist = ROOT / "internal" / "server" / "webdist"
    index_file = webdist / "index.html"
    if not index_file.is_file() or index_file.is_symlink():
        raise ValueError(f"缺少前端构建产物 {index_file}，请先构建 web 前端")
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


def prepare(stage, arch, version):
    # 只刷新固定的构建目录，不允许路径重定向到外部。
    if stage.resolve() != ROOT / "dist" / ("stage-" + arch):
        raise ValueError("暂存目录不能为链接")
    if stage.exists():
        shutil.rmtree(stage)
    shutil.copytree(ROOT / "fpk", stage, ignore=shutil.ignore_patterns("bin", ".DS_Store", "Thumbs.db"))
    (stage / "app/bin").mkdir()
    # fnpack 只收录指定的顶层路径，许可证还需随应用一起安装。
    shutil.copytree(stage / "THIRD_PARTY_LICENSES", stage / "app/THIRD_PARTY_LICENSES")
    root_license = ROOT / "LICENSE"
    if not root_license.is_file():
        raise ValueError(f"缺少根目录许可文件: {root_license}")
    shutil.copy2(root_license, stage / "app/THIRD_PARTY_LICENSES/tg-fnos-dl-LICENSE")
    shutil.copy2(root_license, stage / "THIRD_PARTY_LICENSES/tg-fnos-dl-LICENSE")
    manifest = stage / "manifest"
    for path in [manifest, *(stage / "cmd").iterdir()]:
        data = path.read_bytes()
        if b"\r" in data or (path != manifest and not data.startswith(b"#!/bin/bash\n")):
            raise ValueError(f"{path} 换行符或脚本解释器不正确")
        if path != manifest:
            path.chmod(0o755)
    text = manifest.read_text(encoding="utf-8")
    for key, value in {"platform": arch, "version": version}.items():
        text, n = re.subn(rf"(?m)^{key} *=.*$", f"{key} = {value}", text)
        if n != 1:
            raise ValueError(f"manifest 字段不合法 {key}")
    manifest.write_bytes(text.encode("utf-8"))


def file_mode(info):
    # Windows 的文件属性无法表达 Linux 执行位。
    info.mode = 0o755 if info.isdir() or info.name.startswith(("bin/", "cmd/")) else 0o644
    info.uid = info.gid = 0
    info.uname = info.gname = ""
    return info


def unsigned_package(stage, out):
    # 复现原生包的两层 gzip tar 和 manifest 对 app.tgz 的 MD5 校验。
    payload = out.parent / "app.tgz"
    with tarfile.open(payload, "w:gz", compresslevel=6) as tar:
        for path in sorted((stage / "app").iterdir()):
            tar.add(path, path.name, filter=file_mode)
        tar.add(stage / "config", "config", filter=file_mode)
    manifest = out.parent / "manifest"
    manifest.write_bytes((stage / "manifest").read_bytes().rstrip() +
                         f"\nchecksum = {digest(payload, 'md5')}\n".encode())
    with tarfile.open(out, "w:gz", compresslevel=1) as tar:
        tar.add(payload, "app.tgz", filter=file_mode)
        tar.add(manifest, "manifest", filter=file_mode)
        for name in ("cmd", "config", "wizard", "ICON.PNG", "ICON_256.PNG", "THIRD_PARTY_LICENSES"):
            tar.add(stage / name, name, filter=file_mode)


def package(stage, arch, version, *, include_sing_box=True):
    suffix = "" if include_sing_box else "-lite"
    dest = DIST / f"tg-fnos-dl-{version}-{arch}{suffix}.fpk"
    fnpack = shutil.which("fnpack")
    with tempfile.TemporaryDirectory(dir=DIST) as tmp:
        out = Path(tmp) / "tg-fnos-dl.fpk"
        if fnpack:
            cmd = [fnpack, "build", "--directory", str(stage)]
            status = subprocess.run([fnpack, "cert", "status"], cwd=tmp, capture_output=True)
            unsigned = b"Developer certificate is not configured" in status.stdout + status.stderr
            if unsigned:
                print("未配置开发者证书，仅生成本地调试包", flush=True)
                cmd.append("--nosign")
            subprocess.run(cmd, cwd=tmp, check=True)
            if not out.is_file():
                raise ValueError("fnpack 未生成预期的安装包")
            if unsigned and os.name == "nt":
                print("Windows 无法保留执行位，按未签名格式重新写入 Linux 权限")
                unsigned_package(stage, out)
        else:
            print("未找到 fnpack，生成仅供本地调试的未签名包")
            unsigned_package(stage, out)
        with tarfile.open(out, "r:gz") as tar:
            for name in ("cmd/main", "cmd/install_callback"):
                if tar.getmember(name).mode & 0o777 != 0o755:
                    raise ValueError("脚本权限异常，请在 Linux 上运行 fnpack 构建签名包")
            with tarfile.open(fileobj=tar.extractfile("app.tgz"), mode="r:gz") as app:
                expected_bins = ["bin/tdl", "bin/tg-fnos-dl"]
                if include_sing_box:
                    expected_bins.append("bin/sing-box")
                for name in expected_bins:
                    if app.getmember(name).mode & 0o777 != 0o755:
                        raise ValueError(f"{name} 缺少安全执行权限")
                if not include_sing_box and "bin/sing-box" in app.getnames():
                    raise ValueError("Lite 包不应包含 bin/sing-box")
                for name in REQUIRED_LICENSES:
                    app.getmember("THIRD_PARTY_LICENSES/" + name)
        out.replace(dest)
    print(f"{dest.name}  {dest.stat().st_size} 字节  SHA-256 {digest(dest)}", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=[*TARGETS, "all"], default="all")
    parser.add_argument("--version", default="2.0.0")
    parser.add_argument("--tdl-cache-dir", type=Path, default=DIST / "tdl-cache" / TDL)
    parser.add_argument(
        "--cache-dir",
        "--proxy-cache-dir",
        dest="cache_dir",
        type=Path,
        default=DIST / "proxy-cache" / "sing-box" / SING_BOX,
        help="sing-box 发布归档缓存目录",
    )
    parser.add_argument("--sing-box-bin", type=Path, default=None, help="使用本地 sing-box Linux ELF 二进制覆盖")
    parser.add_argument(
        "--without-sing-box",
        "--lite",
        dest="without_sing_box",
        action="store_true",
        help="构建不包含 bin/sing-box 的轻量包",
    )
    parser.add_argument("--offline", action="store_true", help="离线模式，缺少缓存文件时直接失败而不联网")
    args = parser.parse_args()
    if not re.fullmatch(r"(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}(?:-[A-Za-z0-9.-]+)?", args.version, re.ASCII):
        parser.error("版本号应为 1.0.0 或 1.0.0-beta.1 等格式")
    if args.sing_box_bin and args.without_sing_box:
        parser.error("--sing-box-bin 不能与 --without-sing-box / --lite 同时使用")
    if args.sing_box_bin and args.arch == "all":
        parser.error("使用 --sing-box-bin 时请通过 --arch 指定单一目标架构 (x86 或 arm)")

    include_sing_box = not args.without_sing_box
    npm = "npm.cmd" if os.name == "nt" else "npm"
    for task in ("typecheck", "build"):
        subprocess.run([npm, "run", task], cwd=ROOT / "web", check=True)
    require_webdist()
    commit = "unknown"
    if shutil.which("git"):
        rev = subprocess.run(["git", "rev-parse", "--verify", "HEAD"], cwd=ROOT, capture_output=True, text=True)
        if rev.returncode == 0:
            commit = rev.stdout.strip()
    built = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    flag_parts = [
        "-s", "-w",
        f"-X main.version={args.version}",
        f"-X main.commit={commit}",
        f"-X main.buildTime={built}",
    ]
    # 可选内置网盘 OAuth 应用凭据（支持环境变量或仓库根目录 .env.build，不打印密钥明文）
    drive_env: dict[str, str] = {}
    env_file = ROOT / ".env.build"
    if env_file.is_file():
        for raw_line in env_file.read_text(encoding="utf-8").splitlines():
            line = raw_line.split("#", 1)[0].strip()
            if "=" not in line:
                continue
            k, v = line.split("=", 1)
            drive_env[k.strip()] = v.strip().strip('"').strip("'")
    drive_pkg = "github.com/tg-fnos-dl/tg-fnos-dl/internal/drive"
    injected_providers = []
    for env_key, var_name, label in (
        ("TG_FNOS_GOOGLE_CLIENT_ID", "builtinGoogleClientID", "Google ClientID"),
        ("TG_FNOS_GOOGLE_CLIENT_SECRET", "builtinGoogleClientSecret", "Google Secret"),
        ("TG_FNOS_ONEDRIVE_CLIENT_ID", "builtinOneDriveClientID", "OneDrive ClientID"),
    ):
        val = os.environ.get(env_key) or drive_env.get(env_key, "")
        if val:
            if any(ch.isspace() for ch in val):
                raise SystemExit(f"环境变量 {env_key} 不能包含空白字符")
            flag_parts.append(f"-X {drive_pkg}.{var_name}={val}")
            injected_providers.append(label)
    if injected_providers:
        print("已注入内置网盘 OAuth 凭据: " + ", ".join(injected_providers), flush=True)
    flags = " ".join(flag_parts)
    for arch in TARGETS if args.arch == "all" else [args.arch]:
        goarch = TARGETS[arch]
        stage = DIST / f"stage-{arch}"
        prepare(stage, arch, args.version)
        print(f"编译 Linux {goarch} {args.version}", flush=True)
        subprocess.run(["go", "build", "-trimpath", "-ldflags", flags, "-o",
                        stage / "app/bin/tg-fnos-dl", "./cmd/server"], cwd=ROOT,
                       env=dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0"), check=True)
        components = [
            binary_assets.install_component(
                "tdl", goarch, stage / "app/bin/tdl",
                cache_dir=args.tdl_cache_dir, offline=args.offline, manifest=MANIFEST,
            )
        ]
        if include_sing_box:
            if args.sing_box_bin is not None:
                sb_info = binary_assets.install_local_binary(
                    "sing-box", goarch, args.sing_box_bin, stage / "app/bin/sing-box"
                )
            else:
                sb_info = binary_assets.install_component(
                    "sing-box", goarch, stage / "app/bin/sing-box",
                    cache_dir=args.cache_dir, offline=args.offline, manifest=MANIFEST,
                )
            components.append(sb_info)
        for info in components:
            print(
                f"组件 {info['component']} {info['version']} ({info['source']}) "
                f"{info['size']} 字节 SHA-256 {info['binary_sha256']}",
                flush=True,
            )
        package(stage, arch, args.version, include_sing_box=include_sing_box)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.CalledProcessError) as exc:
        sys.exit(f"构建失败，{exc}")
