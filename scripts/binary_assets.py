"""第三方二进制资产（tdl / sing-box）的公共下载、缓存、校验与安全解压模块。

仅依赖 Python 3.9+ 标准库。
"""
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import struct
import subprocess
import tarfile
import tempfile
from typing import Any, Optional

MANIFEST_PATH = Path(__file__).resolve().parent / "third_party_assets.json"
MAX_ARCHIVE_BYTES = 200 * 1024 * 1024
MAX_BINARY_BYTES = 200 * 1024 * 1024

ARCH_TO_PLATFORM = {
    "x86": "linux-amd64",
    "x86_64": "linux-amd64",
    "amd64": "linux-amd64",
    "arm": "linux-arm64",
    "arm64": "linux-arm64",
    "aarch64": "linux-arm64",
}

PLATFORM_ELF_MACHINE = {
    "linux-amd64": 62,   # EM_X86_64
    "linux-arm64": 183,  # EM_AARCH64
}

_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")


def digest(path: Path, algorithm: str = "sha256") -> str:
    h = hashlib.new(algorithm)
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def load_manifest(manifest_path: Path = MANIFEST_PATH) -> dict[str, Any]:
    data = json.loads(manifest_path.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError(f"资产清单格式无效: {manifest_path}")
    return data


def normalize_platform(arch: str) -> str:
    key = arch.strip().lower()
    if key not in ARCH_TO_PLATFORM:
        raise ValueError(f"不支持的目标架构: {arch}")
    return ARCH_TO_PLATFORM[key]


def get_asset(component: str, arch: str, manifest: Optional[dict[str, Any]] = None) -> dict[str, Any]:
    data = manifest if manifest is not None else load_manifest()
    if component not in data:
        raise KeyError(f"资产清单中缺少组件: {component}")
    comp = data[component]
    platform = normalize_platform(arch)
    assets = comp.get("assets", {})
    if platform not in assets:
        raise KeyError(f"组件 {component} 缺少平台 {platform} 的资产定义")
    item = dict(assets[platform])
    item["component"] = component
    item["version"] = comp["version"]
    item["repository"] = comp.get("repository", "")
    item["license"] = comp.get("license", "")
    item["platform"] = platform
    item["binary_name"] = comp.get("binary_name", component)
    sha = str(item.get("sha256", "")).strip().lower()
    if not _SHA256_RE.fullmatch(sha):
        raise ValueError(f"{component} ({platform}) 的 SHA-256 摘要格式不合法: {sha!r}")
    item["sha256"] = sha
    return item


def _normalize_archive_member(name: str) -> str:
    cleaned = name.replace("\\", "/")
    while cleaned.startswith("./"):
        cleaned = cleaned[2:]
    if not cleaned or cleaned.startswith("/"):
        raise ValueError(f"归档路径不安全: {name!r}")
    parts = PurePosixPath(cleaned).parts
    if any(p in ("", ".", "..") for p in parts):
        raise ValueError(f"归档路径包含非法跳转: {name!r}")
    return "/".join(parts)


def validate_elf(path: Path, arch: str, expected_machine: Optional[int] = None) -> int:
    platform = normalize_platform(arch)
    want = expected_machine if expected_machine is not None else PLATFORM_ELF_MACHINE[platform]
    with path.open("rb") as f:
        header = f.read(20)
    if len(header) < 20 or header[:4] != b"\x7fELF":
        raise ValueError(f"{path} 不是合法的 ELF 二进制文件")
    elf_class = header[4]
    if elf_class != 2:
        raise ValueError(f"{path} 不是 64 位 ELF 文件 (EI_CLASS={elf_class})")
    endian = header[5]
    if endian == 1:
        e_machine = struct.unpack_from("<H", header, 18)[0]
    elif endian == 2:
        e_machine = struct.unpack_from(">H", header, 18)[0]
    else:
        raise ValueError(f"{path} ELF 字节序非法 (EI_DATA={endian})")
    if e_machine != want:
        raise ValueError(
            f"{path} ELF 架构不匹配: e_machine={e_machine}, 目标平台 {platform} 期望 {want}"
        )
    return e_machine


def download_and_verify(asset: dict[str, Any], cache_dir: Path, *, offline: bool = False) -> Path:
    filename = str(asset["filename"])
    expected = str(asset["sha256"]).lower()
    url = str(asset["url"])
    archive = cache_dir / filename

    if not archive.exists():
        if offline:
            raise ValueError(
                f"离线模式缺少缓存文件: {archive}（请预先下载 {url} 并校验 SHA-256 {expected}）"
            )
        if not url.startswith("https://"):
            raise ValueError(f"拒绝通过非 HTTPS 地址下载资产: {url}")
        cache_dir.mkdir(parents=True, exist_ok=True)
        print(f"下载 {asset['repository']} {asset['version']} {filename}", flush=True)
        with tempfile.TemporaryDirectory(dir=cache_dir) as tmp:
            part = Path(tmp) / filename
            subprocess.run(
                [
                    "curl",
                    "-fsSL",
                    "--retry",
                    "3",
                    "--proto",
                    "=https",
                    "--connect-timeout",
                    "30",
                    "--max-time",
                    "600",
                    "-o",
                    str(part),
                    url,
                ],
                check=True,
            )
            if part.stat().st_size > MAX_ARCHIVE_BYTES:
                raise ValueError(f"{filename} 归档体积超过安全上限 ({MAX_ARCHIVE_BYTES} 字节)")
            actual = digest(part)
            if actual != expected:
                raise ValueError(f"{filename} 下载校验失败: 实际 {actual}, 期望 {expected}")
            part.replace(archive)

    if not archive.is_file() or archive.is_symlink():
        raise ValueError(f"缓存文件必须是普通文件且不能为符号链接: {archive}")
    if archive.stat().st_size > MAX_ARCHIVE_BYTES:
        raise ValueError(f"{archive} 归档体积超过安全上限 ({MAX_ARCHIVE_BYTES} 字节)")
    actual = digest(archive)
    if actual != expected:
        raise ValueError(f"{archive} SHA-256 不匹配: 实际 {actual}, 期望 {expected}，请更换缓存文件")
    print(f"{filename} SHA-256 校验通过 {expected}", flush=True)
    return archive


def safe_extract_binary(
    archive: Path,
    member_name: str,
    target: Path,
    *,
    max_binary_bytes: int = MAX_BINARY_BYTES,
) -> None:
    expected_norm = _normalize_archive_member(member_name)
    if archive.stat().st_size > MAX_ARCHIVE_BYTES:
        raise ValueError(f"归档体积超过安全上限: {archive}")

    target.parent.mkdir(parents=True, exist_ok=True)
    with tarfile.open(archive, "r:gz") as tar:
        matched = None
        for entry in tar.getmembers():
            # 逐项校验路径，防止 tar slip 或符号链接遍历。
            norm = _normalize_archive_member(entry.name)
            if entry.issym() or entry.islnk():
                if norm == expected_norm:
                    raise ValueError(f"目标条目 {member_name} 不能为链接")
                raise ValueError(f"归档包含不允许的链接条目: {entry.name}")
            if entry.isdev() or entry.isfifo():
                raise ValueError(f"归档包含不允许的设备/FIFO 条目: {entry.name}")
            if norm == expected_norm:
                if matched is not None:
                    raise ValueError(f"归档存在重复目标条目: {member_name}")
                matched = entry
        if matched is None:
            raise ValueError(f"归档 {archive.name} 中未找到目标文件: {member_name}")
        if not matched.isfile():
            raise ValueError(f"{member_name} 不是普通文件")
        if matched.size <= 0 or matched.size > max_binary_bytes:
            raise ValueError(f"{member_name} 大小异常: {matched.size} 字节")

        src = tar.extractfile(matched)
        if src is None:
            raise ValueError(f"无法读取归档条目: {member_name}")

        tmp = tempfile.NamedTemporaryFile(dir=target.parent, delete=False)
        tmp_path = Path(tmp.name)
        try:
            with tmp, src:
                copied = 0
                while True:
                    chunk = src.read(1 << 20)
                    if not chunk:
                        break
                    copied += len(chunk)
                    if copied > max_binary_bytes:
                        raise ValueError(f"{member_name} 解压体积超过安全上限")
                    tmp.write(chunk)
            tmp_path.chmod(0o755)
            tmp_path.replace(target)
        except BaseException:
            tmp_path.unlink(missing_ok=True)
            raise


def install_component(
    component: str,
    arch: str,
    target: Path,
    *,
    cache_dir: Path,
    offline: bool = False,
    manifest: Optional[dict[str, Any]] = None,
) -> dict[str, Any]:
    asset = get_asset(component, arch, manifest=manifest)
    archive = download_and_verify(asset, cache_dir, offline=offline)
    safe_extract_binary(archive, asset["archive_member"], target)
    elf_machine = validate_elf(target, arch, expected_machine=asset.get("elf_machine"))
    target.chmod(0o755)
    return {
        "component": component,
        "version": asset["version"],
        "platform": asset["platform"],
        "source": "release",
        "filename": asset["filename"],
        "archive_sha256": asset["sha256"],
        "binary_sha256": digest(target),
        "size": target.stat().st_size,
        "elf_machine": elf_machine,
    }


def install_local_binary(component: str, arch: str, src: Path, target: Path) -> dict[str, Any]:
    resolved = src.expanduser().resolve()
    if not resolved.is_file():
        raise ValueError(f"本地 {component} 二进制不存在或不是普通文件: {src}")
    size = resolved.stat().st_size
    if size <= 0 or size > MAX_BINARY_BYTES:
        raise ValueError(f"本地 {component} 二进制大小异常: {size} 字节")
    elf_machine = validate_elf(resolved, arch)
    target.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=target.parent, delete=False) as tmp:
        tmp_path = Path(tmp.name)
    try:
        shutil.copyfile(resolved, tmp_path)
        tmp_path.chmod(0o755)
        tmp_path.replace(target)
    except BaseException:
        tmp_path.unlink(missing_ok=True)
        raise
    return {
        "component": component,
        "version": "local",
        "platform": normalize_platform(arch),
        "source": "local",
        "filename": str(resolved),
        "binary_sha256": digest(target),
        "size": target.stat().st_size,
        "elf_machine": elf_machine,
    }
