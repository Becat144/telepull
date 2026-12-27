"""跨平台（Windows / Linux）群晖 DSM 7 双架构原生 .spk 安装包构建入口，仅依赖 Python 3.9+ 标准库。"""
import argparse
from datetime import datetime, timezone
import hashlib
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import zlib

SCRIPT_DIR = Path(__file__).resolve().parent
if str(SCRIPT_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPT_DIR))

import binary_assets

ROOT = SCRIPT_DIR.parent
DIST = ROOT / "dist"
MANIFEST = binary_assets.load_manifest()
TDL = MANIFEST["tdl"]["version"]
SING_BOX = MANIFEST["sing-box"]["version"]

X86_64_SYNO_ARCH = (
    "x86_64 apollolake avoton braswell broadwell broadwellnk broadwellnkv2 "
    "broadwellntbap bromolow cedarview coffeelake denverton epyc7002 "
    "geminilake geminilakenk grantley icelaked kvmx64 purley r1000 r1000nk "
    "skylaked v1000 v1000nk"
)
ARM64_SYNO_ARCH = "aarch64 armv8 armada37xx rtd1296 rtd1619 rtd1619b"

TARGETS = {
    "x86_64": ("amd64", X86_64_SYNO_ARCH),
    "arm64": ("arm64", ARM64_SYNO_ARCH),
}
ARCH_ALIASES = {"x86": "x86_64", "amd64": "x86_64", "arm": "arm64", "aarch64": "arm64"}
ICON_SIZES = (16, 24, 32, 48, 64, 72, 256)
REQUIRED_SCRIPTS = (
    "preinst",
    "postinst",
    "preuninst",
    "postuninst",
    "preupgrade",
    "postupgrade",
    "start-stop-status",
)
REQUIRED_LICENSES = (
    "NOTICE.txt",
    "tdl-LICENSE",
    "sing-box-LICENSE",
    "GPL-3.0.txt",
    "tg-fnos-dl-LICENSE",
)


def digest(path: Path, algorithm: str = "sha256") -> str:
    return binary_assets.digest(path, algorithm=algorithm)


def require_webdist() -> Path:
    """强制校验前端构建产物非空，防止打出返回 HTTP 503 的空壳安装包。"""
    webdist = ROOT / "internal" / "server" / "webdist"
    index_file = webdist / "index.html"
    if not index_file.is_file() or index_file.is_symlink():
        raise ValueError(
            f"缺少前端构建产物 {index_file}，请先构建 web 前端（--skip-web-build 仅在产物已存在时可用）"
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


def decode_rgba_png(data: bytes) -> tuple[int, int, bytearray]:
    if not data.startswith(b"\x89PNG\r\n\x1a\n"):
        raise ValueError("图标不是合法的 PNG 文件")
    pos = 8
    width = height = 0
    idat = bytearray()
    while pos < len(data):
        length = struct.unpack(">I", data[pos:pos + 4])[0]
        ctype = data[pos + 4:pos + 8]
        chunk = data[pos + 8:pos + 8 + length]
        pos += 12 + length
        if ctype == b"IHDR":
            width, height, bit_depth, color_type, comp, filt, interlace = struct.unpack(">IIBBBBB", chunk)
            if bit_depth != 8 or color_type != 6 or comp != 0 or filt != 0 or interlace != 0:
                raise ValueError("源图标必须为非交错 8 位 RGBA PNG")
        elif ctype == b"IDAT":
            idat.extend(chunk)
        elif ctype == b"IEND":
            break
    raw = zlib.decompress(bytes(idat))
    stride = width * 4
    if len(raw) != height * (1 + stride):
        raise ValueError("PNG 扫描线长度异常")
    pixels = bytearray(width * height * 4)
    prev = bytearray(stride)
    src = 0
    for y in range(height):
        ftype = raw[src]
        src += 1
        row = bytearray(raw[src:src + stride])
        src += stride
        if ftype == 1:
            for i in range(4, stride):
                row[i] = (row[i] + row[i - 4]) & 0xFF
        elif ftype == 2:
            for i in range(stride):
                row[i] = (row[i] + prev[i]) & 0xFF
        elif ftype == 3:
            for i in range(stride):
                left = row[i - 4] if i >= 4 else 0
                row[i] = (row[i] + ((left + prev[i]) >> 1)) & 0xFF
        elif ftype == 4:
            for i in range(stride):
                a = row[i - 4] if i >= 4 else 0
                b = prev[i]
                c = prev[i - 4] if i >= 4 else 0
                p = a + b - c
                pa, pb, pc = abs(p - a), abs(p - b), abs(p - c)
                pr = a if (pa <= pb and pa <= pc) else (b if pb <= pc else c)
                row[i] = (row[i] + pr) & 0xFF
        elif ftype != 0:
            raise ValueError(f"不支持的 PNG 滤波器类型 {ftype}")
        pixels[y * stride:(y + 1) * stride] = row
        prev = row
    return width, height, pixels


def encode_rgba_png(width: int, height: int, pixels: bytes) -> bytes:
    def chunk(ctype: bytes, body: bytes) -> bytes:
        crc = zlib.crc32(ctype + body) & 0xFFFFFFFF
        return struct.pack(">I", len(body)) + ctype + body + struct.pack(">I", crc)

    stride = width * 4
    raw = bytearray()
    for y in range(height):
        raw.append(0)
        raw.extend(pixels[y * stride:(y + 1) * stride])
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(bytes(raw), 9))
        + chunk(b"IEND", b"")
    )


def resize_rgba_box(src_w: int, src_h: int, pixels: bytearray, dst_size: int) -> bytes:
    out = bytearray(dst_size * dst_size * 4)
    for dy in range(dst_size):
        y0 = (dy * src_h) // dst_size
        y1 = max(y0 + 1, ((dy + 1) * src_h) // dst_size)
        for dx in range(dst_size):
            x0 = (dx * src_w) // dst_size
            x1 = max(x0 + 1, ((dx + 1) * src_w) // dst_size)
            r = g = b = a = count = 0
            for sy in range(y0, y1):
                for sx in range(x0, x1):
                    idx = (sy * src_w + sx) * 4
                    alpha = pixels[idx + 3]
                    r += pixels[idx] * alpha
                    g += pixels[idx + 1] * alpha
                    b += pixels[idx + 2] * alpha
                    a += alpha
                    count += 1
            oidx = (dy * dst_size + dx) * 4
            if a > 0:
                out[oidx] = min(255, round(r / a))
                out[oidx + 1] = min(255, round(g / a))
                out[oidx + 2] = min(255, round(b / a))
                out[oidx + 3] = min(255, round(a / count))
    return encode_rgba_png(dst_size, dst_size, bytes(out))


def generate_icons(stage: Path) -> None:
    icon64 = (ROOT / "fpk/ICON.PNG").read_bytes()
    icon256 = (ROOT / "fpk/ICON_256.PNG").read_bytes()
    w, h, px = decode_rgba_png(icon256)
    if (w, h) != (256, 256):
        raise ValueError("ICON_256.PNG 尺寸必须为 256x256")
    w64, h64, _ = decode_rgba_png(icon64)
    if (w64, h64) != (64, 64):
        raise ValueError("ICON.PNG 尺寸必须为 64x64")

    (stage / "PACKAGE_ICON.PNG").write_bytes(icon64)
    (stage / "PACKAGE_ICON_256.PNG").write_bytes(icon256)
    img_dir = stage / "app/ui/images"
    img_dir.mkdir(parents=True, exist_ok=True)
    for sz in ICON_SIZES:
        target = img_dir / f"icon_{sz}.png"
        if sz == 64:
            target.write_bytes(icon64)
        elif sz == 256:
            target.write_bytes(icon256)
        else:
            target.write_bytes(resize_rgba_box(w, h, px, sz))


def prepare(stage: Path, arch: str, spk_version: str, syno_arch: str) -> None:
    if stage.resolve() != (ROOT / "dist" / f"stage-spk-{arch}").resolve():
        raise ValueError("暂存目录路径无效")
    if stage.exists():
        shutil.rmtree(stage)
    shutil.copytree(ROOT / "spk", stage, ignore=shutil.ignore_patterns(".DS_Store", "Thumbs.db"))
    (stage / "app/bin").mkdir(parents=True, exist_ok=True)
    (stage / "app/conf").mkdir(parents=True, exist_ok=True)
    shutil.copy2(stage / "conf/tg-syno-dl.sc", stage / "app/conf/tg-syno-dl.sc")
    (stage / "conf/tg-syno-dl.sc").unlink()
    shutil.copytree(ROOT / "fpk/THIRD_PARTY_LICENSES", stage / "app/THIRD_PARTY_LICENSES")
    root_license = ROOT / "LICENSE"
    if not root_license.is_file():
        raise ValueError(f"缺少根目录许可文件: {root_license}")
    shutil.copy2(root_license, stage / "app/THIRD_PARTY_LICENSES/tg-fnos-dl-LICENSE")
    generate_icons(stage)

    text_files = [
        stage / "INFO",
        stage / "LICENSE",
        stage / "conf/privilege",
        stage / "conf/resource",
        stage / "app/conf/tg-syno-dl.sc",
        stage / "app/ui/config",
        stage / "WIZARD_UIFILES/install_uifile",
        *[stage / "scripts" / s for s in REQUIRED_SCRIPTS],
    ]
    for path in text_files:
        data = path.read_bytes()
        if b"\r" in data:
            raise ValueError(f"{path} 包含 CRLF 换行符，必须为 LF")
        if path.parent.name == "scripts":
            if not data.startswith(b"#!/bin/bash\n"):
                raise ValueError(f"{path} 脚本解释器必须为 #!/bin/bash")
            path.chmod(0o755)

    info_path = stage / "INFO"
    text = info_path.read_text(encoding="utf-8")
    for key, value in {"arch": syno_arch, "version": spk_version}.items():
        text, n = re.subn(rf'(?m)^{key}=".*"$', f'{key}="{value}"', text)
        if n != 1:
            raise ValueError(f"INFO 字段缺失或重复: {key}")
    info_path.write_bytes(text.encode("utf-8"))


def inner_mode(info: tarfile.TarInfo) -> tarfile.TarInfo:
    info.mode = 0o755 if info.isdir() or info.name.startswith("bin/") else 0o644
    info.uid = info.gid = 0
    info.uname = info.gname = ""
    return info


def outer_mode(info: tarfile.TarInfo) -> tarfile.TarInfo:
    is_exec = info.isdir() or (info.name.startswith("scripts/") and info.name != "scripts")
    info.mode = 0o755 if is_exec else 0o644
    info.uid = info.gid = 0
    info.uname = info.gname = ""
    return info


def package_spk(stage: Path, arch: str, version: str, *, include_sing_box: bool = True) -> Path:
    suffix = "" if include_sing_box else "-lite"
    dest = DIST / f"tg-syno-dl-{version}-{arch}{suffix}.spk"
    with tempfile.TemporaryDirectory(dir=DIST) as tmp_str:
        tmp = Path(tmp_str)
        payload = tmp / "package.tgz"
        with tarfile.open(payload, "w:gz", compresslevel=6, format=tarfile.GNU_FORMAT) as tar:
            for path in sorted((stage / "app").iterdir(), key=lambda p: p.name):
                tar.add(path, path.name, filter=inner_mode)

        md5_sum = digest(payload, "md5")
        info_file = tmp / "INFO"
        info_bytes = (stage / "INFO").read_bytes().rstrip() + f'\nchecksum="{md5_sum}"\n'.encode("utf-8")
        info_file.write_bytes(info_bytes)

        out = tmp / dest.name
        # 群晖 .spk 外层必须为未压缩 GNU/POSIX tar，且 INFO 位于首个归档条目。
        with tarfile.open(out, "w", format=tarfile.GNU_FORMAT) as tar:
            tar.add(info_file, "INFO", filter=outer_mode)
            tar.add(stage / "PACKAGE_ICON.PNG", "PACKAGE_ICON.PNG", filter=outer_mode)
            tar.add(stage / "PACKAGE_ICON_256.PNG", "PACKAGE_ICON_256.PNG", filter=outer_mode)
            tar.add(stage / "LICENSE", "LICENSE", filter=outer_mode)
            tar.add(stage / "WIZARD_UIFILES", "WIZARD_UIFILES", filter=outer_mode)
            tar.add(stage / "conf", "conf", filter=outer_mode)
            tar.add(stage / "scripts", "scripts", filter=outer_mode)
            tar.add(payload, "package.tgz", filter=outer_mode)

        verify_spk(out, include_sing_box=include_sing_box)
        if dest.exists():
            dest.unlink()
        out.replace(dest)
    print(f"{dest.name}  {dest.stat().st_size} 字节  SHA-256 {digest(dest)}", flush=True)
    return dest


def verify_spk(spk_path: Path, *, include_sing_box: bool = True) -> None:
    head = spk_path.read_bytes()[:4]
    if head.startswith(b"\x1f\x8b"):
        raise ValueError(".spk 外层不能使用 gzip 压缩")
    with tarfile.open(spk_path, "r:") as outer:
        names = outer.getnames()
        if not names or names[0] != "INFO":
            raise ValueError(f".spk 首个条目必须为 INFO，当前为 {names[:3]}")
        if any("PaxHeader" in n for n in names):
            raise ValueError(".spk 不应包含 PAX 扩展头")
        for s in REQUIRED_SCRIPTS:
            m = outer.getmember(f"scripts/{s}")
            if m.mode & 0o777 != 0o755:
                raise ValueError(f"scripts/{s} 权限异常: {oct(m.mode)}")
        for req in (
            "conf/privilege",
            "conf/resource",
            "WIZARD_UIFILES/install_uifile",
            "PACKAGE_ICON.PNG",
            "PACKAGE_ICON_256.PNG",
            "LICENSE",
            "package.tgz",
        ):
            outer.getmember(req)
        info_text = outer.extractfile("INFO").read().decode("utf-8")
        pkg_bytes = outer.extractfile("package.tgz").read()
        actual_md5 = hashlib.md5(pkg_bytes).hexdigest()
        if f'checksum="{actual_md5}"' not in info_text:
            raise ValueError("INFO checksum 与 package.tgz MD5 不一致")
        with tarfile.open(fileobj=outer.extractfile("package.tgz"), mode="r:gz") as inner:
            expected_bins = ["bin/tdl", "bin/tg-fnos-dl"]
            if include_sing_box:
                expected_bins.append("bin/sing-box")
            for bin_name in expected_bins:
                if inner.getmember(bin_name).mode & 0o777 != 0o755:
                    raise ValueError(f"{bin_name} 缺少 0755 可执行权限")
            if not include_sing_box and "bin/sing-box" in inner.getnames():
                raise ValueError("Lite 包不应包含 bin/sing-box")
            for asset in ("conf/tg-syno-dl.sc", "ui/config"):
                inner.getmember(asset)
            for lic in REQUIRED_LICENSES:
                inner.getmember(f"THIRD_PARTY_LICENSES/{lic}")
            for sz in ICON_SIZES:
                inner.getmember(f"ui/images/icon_{sz}.png")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", choices=[*TARGETS, *ARCH_ALIASES, "all"], default="all")
    parser.add_argument("--version", default="2.0.0")
    parser.add_argument("--build", default="0001")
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
    parser.add_argument("--skip-web-build", action="store_true", help="前端产物已最新时跳过重复构建")
    args = parser.parse_args()

    if not re.fullmatch(r"(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2}(?:-[A-Za-z0-9.-]+)?", args.version, re.ASCII):
        parser.error("版本号应为 2.0.0 或 2.0.0-beta.1 等格式")
    if not re.fullmatch(r"\d{4}", args.build, re.ASCII):
        parser.error("build 编号应为 4 位数字，如 0001")
    if args.sing_box_bin and args.without_sing_box:
        parser.error("--sing-box-bin 不能与 --without-sing-box / --lite 同时使用")
    if args.sing_box_bin and args.arch == "all":
        parser.error("使用 --sing-box-bin 时请通过 --arch 指定单一目标架构 (x86_64 或 arm64)")

    include_sing_box = not args.without_sing_box
    spk_version = f"{args.version.split('-', 1)[0]}-{args.build}"
    DIST.mkdir(parents=True, exist_ok=True)

    if not args.skip_web_build:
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
    flags = f"-s -w -X main.version={args.version} -X main.commit={commit} -X main.buildTime={built}"

    selected = list(TARGETS) if args.arch == "all" else [ARCH_ALIASES.get(args.arch, args.arch)]
    for arch in selected:
        goarch, syno_arch = TARGETS[arch]
        stage = DIST / f"stage-spk-{arch}"
        prepare(stage, arch, spk_version, syno_arch)
        print(f"编译群晖 DSM 7 Linux {goarch} ({arch}) {spk_version}", flush=True)
        subprocess.run(
            ["go", "build", "-trimpath", "-ldflags", flags, "-o", str(stage / "app/bin/tg-fnos-dl"), "./cmd/server"],
            cwd=ROOT,
            env=dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0"),
            check=True,
        )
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
        package_spk(stage, arch, args.version, include_sing_box=include_sing_box)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.CalledProcessError) as exc:
        sys.exit(f"群晖 .spk 构建失败：{exc}")
