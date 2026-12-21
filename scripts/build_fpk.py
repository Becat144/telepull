"""Bash 和 PowerShell 共用的双架构构建入口，仅使用 Python 标准库。"""
import argparse
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from datetime import datetime, timezone

ROOT = Path(__file__).resolve().parents[1]
DIST = ROOT / "dist"
TDL = "v0.20.4"
TARGETS = {
    "x86": ("amd64", "tdl_Linux_64bit.tar.gz", "be251adca3ff96c14fd0417f179e9ff119b8073ed3b3c0ac6fe43ec05ebbda77"),
    "arm": ("arm64", "tdl_Linux_arm64.tar.gz", "d51f9f5d018a5dde6e208dbf27f61439aec30fc61b349e1363af5a3a576ec357"),
}


def digest(path, algorithm="sha256"):
    h = hashlib.new(algorithm)
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def install_tdl(cache, target, filename, expected):
    cache.mkdir(parents=True, exist_ok=True)
    archive = cache / filename
    if not archive.exists():
        print(f"下载 iyear/tdl {TDL} {filename}", flush=True)
        with tempfile.TemporaryDirectory(dir=cache) as tmp:
            part = Path(tmp) / filename
            url = f"https://github.com/iyear/tdl/releases/download/{TDL}/{filename}"
            subprocess.run(["curl", "-fsSL", "--retry", "3", "--proto", "=https",
                            "--connect-timeout", "30", "--max-time", "600", "-o", part, url], check=True)
            if digest(part) != expected:
                raise ValueError(f"{filename} 下载校验失败")
            part.replace(archive)
    if digest(archive) != expected:
        raise ValueError(f"{archive} SHA-256 不匹配，请更换缓存文件")
    print(f"{filename} SHA-256 校验通过 {expected}", flush=True)
    with tarfile.open(archive, "r:gz") as tar:
        entry = tar.getmember("tdl")
        if not entry.isfile():
            raise ValueError("tdl 不是普通文件")
        with tar.extractfile(entry) as src, target.open("wb") as dest:
            shutil.copyfileobj(src, dest)
    target.chmod(0o755)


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


def package(stage, arch, version):
    dest = DIST / f"tg-fnos-dl-{version}-{arch}.fpk"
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
                for name in ("bin/tdl", "bin/tg-fnos-dl"):
                    if app.getmember(name).mode & 0o777 != 0o755:
                        raise ValueError(f"{name} 缺少安全执行权限")
                for name in ("NOTICE.txt", "tdl-LICENSE"):
                    app.getmember("THIRD_PARTY_LICENSES/" + name)
        out.replace(dest)
    print(f"{dest.name}  {dest.stat().st_size} 字节  SHA-256 {digest(dest)}", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=[*TARGETS, "all"], default="all")
    parser.add_argument("--version", default="2.0.0")
    parser.add_argument("--tdl-cache-dir", type=Path, default=DIST / "tdl-cache" / TDL)
    args = parser.parse_args()
    if not re.fullmatch(r"(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}(?:-[A-Za-z0-9.-]+)?", args.version, re.ASCII):
        parser.error("版本号应为 1.0.0 或 1.0.0-beta.1 等格式")
    npm = "npm.cmd" if os.name == "nt" else "npm"
    for task in ("typecheck", "build"):
        subprocess.run([npm, "run", task], cwd=ROOT / "web", check=True)
    commit = "unknown"
    if shutil.which("git"):
        rev = subprocess.run(["git", "rev-parse", "--verify", "HEAD"], cwd=ROOT, capture_output=True, text=True)
        if rev.returncode == 0:
            commit = rev.stdout.strip()
    built = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    flags = f"-s -w -X main.version={args.version} -X main.commit={commit} -X main.buildTime={built}"
    for arch in TARGETS if args.arch == "all" else [args.arch]:
        goarch, filename, sha = TARGETS[arch]
        stage = DIST / f"stage-{arch}"
        prepare(stage, arch, args.version)
        print(f"编译 Linux {goarch} {args.version}", flush=True)
        subprocess.run(["go", "build", "-trimpath", "-ldflags", flags, "-o",
                        stage / "app/bin/tg-fnos-dl", "./cmd/server"], cwd=ROOT,
                       env=dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0"), check=True)
        install_tdl(args.tdl_cache_dir, stage / "app/bin/tdl", filename, sha)
        package(stage, arch, args.version)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.CalledProcessError) as exc:
        sys.exit(f"构建失败，{exc}")
