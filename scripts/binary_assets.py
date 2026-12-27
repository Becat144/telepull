"""第三方二进制资产（tdl / sing-box）的公共下载、缓存、校验与安全解压模块。

仅依赖 Python 3.9+ 标准库。
"""
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import struct
import subprocess
import tarfile
import tempfile
from typing import Any, BinaryIO, Optional
import zipfile

MANIFEST_PATH = Path(__file__).resolve().parent / "third_party_assets.json"
MAX_ARCHIVE_BYTES = 200 * 1024 * 1024
MAX_BINARY_BYTES = 200 * 1024 * 1024

# 兼容旧调用：短架构名默认映射到既有 Linux 平台（fnOS / 群晖 / Docker 构建脚本共用）。
ARCH_TO_PLATFORM = {
    "x86": "linux-amd64",
    "x86_64": "linux-amd64",
    "amd64": "linux-amd64",
    "arm": "linux-arm64",
    "arm64": "linux-arm64",
    "aarch64": "linux-arm64",
}

SUPPORTED_PLATFORMS = (
    "linux-amd64",
    "linux-arm64",
    "darwin-amd64",
    "darwin-arm64",
    "windows-amd64",
    "windows-arm64",
)

PLATFORM_ELF_MACHINE = {
    "linux-amd64": 62,   # EM_X86_64
    "linux-arm64": 183,  # EM_AARCH64
}

PLATFORM_PE_MACHINE = {
    "windows-amd64": 0x8664,  # IMAGE_FILE_MACHINE_AMD64
    "windows-arm64": 0xAA64,  # IMAGE_FILE_MACHINE_ARM64
}

PLATFORM_MACHO_CPUTYPE = {
    "darwin-amd64": 0x01000007,  # CPU_TYPE_X86_64
    "darwin-arm64": 0x0100000C,  # CPU_TYPE_ARM64
}

_MACHO_MAGIC_64_LE = b"\xcf\xfa\xed\xfe"  # 0xFEEDFACF 小端
_MACHO_MAGIC_FAT = b"\xca\xfe\xba\xbe"    # 0xCAFEBABE 大端 Fat Universal
_MACHO_MAGIC_FAT64 = b"\xca\xfe\xba\xbf"  # 0xCAFEBABF 大端 Fat64 Universal
_MACHO_LC_SEGMENT_64 = 0x19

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
    key = arch.strip().lower().replace("\\", "/")
    # 支持 "windows/amd64" 等 GOOS/GOARCH 斜杠写法。
    if "/" in key:
        os_name, _, cpu = key.partition("/")
        if os_name and cpu and "/" not in cpu:
            key = f"{os_name}-{cpu}"
    if key in SUPPORTED_PLATFORMS:
        return key
    if key in ARCH_TO_PLATFORM:
        return ARCH_TO_PLATFORM[key]
    raise ValueError(f"不支持的目标架构: {arch}")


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
    if platform not in PLATFORM_ELF_MACHINE:
        raise ValueError(f"目标平台 {platform} 不是 Linux ELF 平台")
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


def validate_pe(binary_path: Path, platform_key: str) -> int:
    """校验 Windows PE32+ 头、COFF 节表边界与目标架构字段。"""
    platform = normalize_platform(platform_key)
    if platform not in PLATFORM_PE_MACHINE:
        raise ValueError(f"目标平台 {platform} 不是 Windows PE 平台")
    want = PLATFORM_PE_MACHINE[platform]
    file_size = binary_path.stat().st_size
    if file_size < 512:
        raise ValueError(
            f"{binary_path} 不是合法的 Windows PE 文件（文件过短: {file_size} 字节，至少需要 512 字节）"
        )
    with binary_path.open("rb") as f:
        dos_header = f.read(64)
        if len(dos_header) < 64 or dos_header[:2] != b"MZ":
            raise ValueError(f"{binary_path} 不是合法的 Windows PE 文件（缺少 MZ 头）")
        pe_offset = struct.unpack_from("<I", dos_header, 0x3C)[0]
        if pe_offset < 64:
            raise ValueError(f"{binary_path} PE 头偏移非法: e_lfanew={pe_offset}")
        if pe_offset + 24 > file_size:
            raise ValueError(
                f"{binary_path} PE 头超出文件范围: e_lfanew={pe_offset}, 文件大小={file_size}"
            )
        f.seek(pe_offset)
        pe_header = f.read(24)
        if len(pe_header) < 24 or pe_header[:4] != b"PE\x00\x00":
            raise ValueError(f"{binary_path} 不是合法的 Windows PE 文件（缺少 PE 签名）")
        machine, num_sections = struct.unpack_from("<HH", pe_header, 4)
        opt_hdr_size = struct.unpack_from("<H", pe_header, 20)[0]
        if machine != want:
            raise ValueError(
                f"{binary_path} PE 架构不匹配: machine=0x{machine:04X}, "
                f"目标平台 {platform} 期望 0x{want:04X}"
            )
        if num_sections < 1 or num_sections > 96:
            raise ValueError(
                f"{binary_path} PE 节数量异常: NumberOfSections={num_sections}（要求 1..96）"
            )
        if opt_hdr_size < 112:
            raise ValueError(
                f"{binary_path} PE Optional Header 过短: SizeOfOptionalHeader={opt_hdr_size}（至少 112 字节）"
            )
        optional_offset = pe_offset + 24
        f.seek(optional_offset)
        optional_magic_raw = f.read(2)
        if len(optional_magic_raw) < 2:
            raise ValueError(f"{binary_path} PE Optional Header 不完整")
        optional_magic = struct.unpack("<H", optional_magic_raw)[0]
        if optional_magic != 0x20B:
            raise ValueError(
                f"{binary_path} 不是 64 位 PE32+ 文件: OptionalHeader.Magic=0x{optional_magic:04X}，期望 0x020B"
            )
        section_table_offset = optional_offset + opt_hdr_size
        section_table_end = section_table_offset + num_sections * 40
        if section_table_end > file_size:
            raise ValueError(
                f"{binary_path} PE 节表超出文件范围: 节表末尾={section_table_end}, 文件大小={file_size}"
            )
        f.seek(optional_offset + 60)
        headers_size = struct.unpack("<I", f.read(4))[0]
        if not section_table_end <= headers_size <= file_size:
            raise ValueError(f"{binary_path} PE 文件头长度无效")
        f.seek(section_table_offset)
        section_table = f.read(num_sections * 40)
    if len(section_table) < num_sections * 40:
        raise ValueError(f"{binary_path} PE 节表数据不完整")
    nonempty_sections = 0
    for index in range(num_sections):
        entry_offset = index * 40
        raw_size = struct.unpack_from("<I", section_table, entry_offset + 16)[0]
        raw_pointer = struct.unpack_from("<I", section_table, entry_offset + 20)[0]
        if raw_size == 0:
            continue
        nonempty_sections += 1
        if raw_pointer < headers_size or raw_pointer + raw_size > file_size:
            raise ValueError(
                f"{binary_path} PE 节数据越界: 节 #{index} "
                f"PointerToRawData={raw_pointer}, SizeOfRawData={raw_size}, 文件大小={file_size}"
            )
    if nonempty_sections < 1:
        raise ValueError(f"{binary_path} PE 文件不包含任何有效节数据（所有节 SizeOfRawData 均为 0）")
    return machine


def _validate_macho_thin_slice(
    f: BinaryIO,
    base_offset: int,
    slice_size: int,
    platform: str,
    want: int,
    label: str,
) -> int:
    """校验单个 64 位小端 Thin Mach-O 切片结构、load command 与段边界。"""
    if slice_size < 32:
        raise ValueError(f"{label} 的 64 位 Mach-O 切片过短: {slice_size} 字节（至少 32 字节）")
    f.seek(base_offset)
    header = f.read(32)
    if len(header) < 32:
        raise ValueError(f"{label} 的 64 位 Mach-O 头部不完整")
    magic = header[:4]
    if magic != _MACHO_MAGIC_64_LE:
        raise ValueError(f"{label} 不是合法的 64 位小端 Mach-O 文件 (magic={magic.hex()})")
    cputype, _cpusubtype, _filetype, ncmds, sizeofcmds = struct.unpack_from("<IIIII", header, 4)
    if cputype != want:
        raise ValueError(
            f"{label} Mach-O 架构不匹配: cputype=0x{cputype:08X}, "
            f"目标平台 {platform} 期望 0x{want:08X}"
        )
    if ncmds < 1:
        raise ValueError(f"{label} Mach-O load command 数量必须大于 0")
    if sizeofcmds < 16:
        raise ValueError(f"{label} Mach-O sizeofcmds 过小: {sizeofcmds}（至少 16 字节）")
    if 32 + sizeofcmds > slice_size:
        raise ValueError(
            f"{label} Mach-O load command 区域超出切片范围: 32+sizeofcmds={32 + sizeofcmds}, 切片大小={slice_size}"
        )
    f.seek(base_offset + 32)
    commands = f.read(sizeofcmds)
    if len(commands) < sizeofcmds:
        raise ValueError(f"{label} Mach-O load command 数据不完整")
    command_offset = 0
    has_nonempty_segment = False
    for index in range(ncmds):
        if command_offset + 8 > sizeofcmds:
            raise ValueError(f"{label} 第 {index} 个 Mach-O load command 头部越界")
        cmd, cmdsize = struct.unpack_from("<II", commands, command_offset)
        if cmdsize < 8:
            raise ValueError(f"{label} 第 {index} 个 Mach-O load command cmdsize 非法: {cmdsize}")
        if 32 + command_offset + cmdsize > 32 + sizeofcmds:
            raise ValueError(
                f"{label} 第 {index} 个 Mach-O load command 越界: cmdsize={cmdsize}, sizeofcmds={sizeofcmds}"
            )
        if cmd == _MACHO_LC_SEGMENT_64:
            if cmdsize < 72:
                raise ValueError(
                    f"{label} 第 {index} 个 LC_SEGMENT_64 头过短: cmdsize={cmdsize}（至少 72 字节）"
                )
            fileoff, filesize = struct.unpack_from("<QQ", commands, command_offset + 40)
            if fileoff + filesize > slice_size:
                raise ValueError(
                    f"{label} LC_SEGMENT_64 段数据越界: fileoff={fileoff}, filesize={filesize}, 切片大小={slice_size}"
                )
            if filesize > 0:
                has_nonempty_segment = True
        command_offset += cmdsize
    if not has_nonempty_segment:
        raise ValueError(f"{label} Mach-O 缺少包含有效文件数据的 LC_SEGMENT_64 段")
    return cputype


def validate_macho(binary_path: Path, platform_key: str) -> int:
    """校验 macOS Mach-O：64 位小端 Thin 或大端 Fat Universal，并核验架构与完整结构。"""
    platform = normalize_platform(platform_key)
    if platform not in PLATFORM_MACHO_CPUTYPE:
        raise ValueError(f"目标平台 {platform} 不是 macOS Mach-O 平台")
    want = PLATFORM_MACHO_CPUTYPE[platform]
    file_size = binary_path.stat().st_size
    if file_size < 32:
        raise ValueError(f"{binary_path} 不是合法的 Mach-O 二进制文件（文件过短: {file_size} 字节）")
    with binary_path.open("rb") as f:
        header = f.read(8)
        if len(header) < 8:
            raise ValueError(f"{binary_path} 不是合法的 Mach-O 二进制文件")
        magic = header[:4]
        if magic == _MACHO_MAGIC_64_LE:
            return _validate_macho_thin_slice(f, 0, file_size, platform, want, str(binary_path))
        if magic not in (_MACHO_MAGIC_FAT, _MACHO_MAGIC_FAT64):
            raise ValueError(f"{binary_path} 不是合法的 64 位 Mach-O 或 Fat Universal 二进制文件")
        nfat_arch = struct.unpack_from(">I", header, 4)[0]
        if nfat_arch < 1 or nfat_arch > 16:
            raise ValueError(
                f"{binary_path} Mach-O Fat 头中的架构数量异常: {nfat_arch}（要求 1..16）"
            )
        entry_size = 32 if magic == _MACHO_MAGIC_FAT64 else 20
        table_size = 8 + nfat_arch * entry_size
        if table_size > file_size:
            raise ValueError(
                f"{binary_path} Mach-O Fat 架构表超出文件范围: 表末尾={table_size}, 文件大小={file_size}"
            )
        f.seek(8)
        table = f.read(nfat_arch * entry_size)
        if len(table) < nfat_arch * entry_size:
            raise ValueError(f"{binary_path} Mach-O Fat 架构表不完整")
        matched_slices: list[tuple[int, int]] = []
        for idx in range(nfat_arch):
            entry = idx * entry_size
            cputype = struct.unpack_from(">I", table, entry)[0]
            if magic == _MACHO_MAGIC_FAT64:
                offset = struct.unpack_from(">Q", table, entry + 8)[0]
                size = struct.unpack_from(">Q", table, entry + 16)[0]
            else:
                offset = struct.unpack_from(">I", table, entry + 8)[0]
                size = struct.unpack_from(">I", table, entry + 12)[0]
            if offset < table_size:
                raise ValueError(
                    f"{binary_path} Mach-O Fat 切片 #{idx} 起始偏移非法: offset={offset}, 架构表末尾={table_size}"
                )
            if size < 32:
                raise ValueError(
                    f"{binary_path} Mach-O Fat 切片 #{idx} 体积过小: size={size}（至少 32 字节）"
                )
            if offset + size > file_size:
                raise ValueError(
                    f"{binary_path} Mach-O Fat 切片 #{idx} 超出文件范围: "
                    f"offset={offset}, size={size}, 文件大小={file_size}"
                )
            if cputype == want:
                matched_slices.append((offset, size))
        if not matched_slices:
            actual = ", ".join(
                f"0x{struct.unpack_from('>I', table, idx * entry_size)[0]:08X}"
                for idx in range(nfat_arch)
            )
            raise ValueError(
                f"{binary_path} Mach-O Fat 架构不匹配: 包含 [{actual}], "
                f"目标平台 {platform} 期望 0x{want:08X}"
            )
        for offset, size in matched_slices:
            _validate_macho_thin_slice(
                f,
                offset,
                size,
                platform,
                want,
                f"{binary_path} (Fat 切片 @ {offset})",
            )
    return want


def validate_binary(binary_path: Path, platform_key: str) -> int:
    """按目标平台统一分发到底层二进制头校验，返回实际架构标识值。"""
    platform = normalize_platform(platform_key)
    if platform.startswith("linux-"):
        return validate_elf(binary_path, platform)
    if platform.startswith("windows-"):
        return validate_pe(binary_path, platform)
    if platform.startswith("darwin-"):
        return validate_macho(binary_path, platform)
    raise ValueError(f"不支持的平台: {platform_key}")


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


def _write_limited_stream(
    src: BinaryIO,
    target: Path,
    member_label: str,
    max_binary_bytes: int,
) -> None:
    """将流式内容写入目标临时文件，限制解压体积并原子替换目标。"""
    target.parent.mkdir(parents=True, exist_ok=True)
    tmp = tempfile.NamedTemporaryFile(dir=target.parent, delete=False)
    tmp_path = Path(tmp.name)
    try:
        copied = 0
        with tmp:
            while True:
                chunk = src.read(1 << 20)
                if not chunk:
                    break
                copied += len(chunk)
                if copied > max_binary_bytes:
                    raise ValueError(f"{member_label} 解压体积超过安全上限")
                tmp.write(chunk)
        if copied <= 0:
            raise ValueError(f"{member_label} 内容为空")
        tmp_path.chmod(0o755)
        tmp_path.replace(target)
    except BaseException:
        tmp_path.unlink(missing_ok=True)
        raise


def _safe_extract_tar(
    archive: Path,
    member_name: str,
    expected_norm: str,
    target: Path,
    max_binary_bytes: int,
) -> None:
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
        with src:
            _write_limited_stream(src, target, member_name, max_binary_bytes)


def _safe_extract_zip(
    archive: Path,
    member_name: str,
    expected_norm: str,
    target: Path,
    max_binary_bytes: int,
) -> None:
    try:
        zf = zipfile.ZipFile(archive, "r")
    except zipfile.BadZipFile as exc:
        raise ValueError(f"{archive} 不是合法的 ZIP 归档: {exc}") from exc
    with zf:
        matched = None
        for info in zf.infolist():
            norm = _normalize_archive_member(info.filename)
            if info.flag_bits & 0x1:
                raise ValueError(f"归档包含加密条目: {info.filename}")
            # 检查 Unix external_attr 文件类型位，拒绝符号链接与特殊文件。
            mode = info.external_attr >> 16
            file_type = stat.S_IFMT(mode)
            if file_type == stat.S_IFLNK:
                if norm == expected_norm:
                    raise ValueError(f"目标条目 {member_name} 不能为链接")
                raise ValueError(f"归档包含不允许的符号链接条目: {info.filename}")
            if file_type not in (0, stat.S_IFREG, stat.S_IFDIR):
                raise ValueError(f"归档包含不允许的特殊文件条目: {info.filename}")
            if norm == expected_norm:
                if matched is not None:
                    raise ValueError(f"归档存在重复目标条目: {member_name}")
                matched = info
        if matched is None:
            raise ValueError(f"归档 {archive.name} 中未找到目标文件: {member_name}")
        if matched.is_dir():
            raise ValueError(f"{member_name} 不是普通文件")
        if matched.file_size <= 0 or matched.file_size > max_binary_bytes:
            raise ValueError(f"{member_name} 大小异常: {matched.file_size} 字节")
        try:
            with zf.open(matched, "r") as src:
                _write_limited_stream(src, target, member_name, max_binary_bytes)
        except (zipfile.BadZipFile, RuntimeError, NotImplementedError) as exc:
            raise ValueError(f"解压 ZIP 条目 {member_name} 失败: {exc}") from exc


def safe_extract_binary(
    archive: Path,
    member_name: str,
    target: Path,
    *,
    max_binary_bytes: int = MAX_BINARY_BYTES,
) -> None:
    expected_norm = _normalize_archive_member(member_name)
    if not archive.is_file():
        raise ValueError(f"归档不存在或不是普通文件: {archive}")
    if archive.stat().st_size > MAX_ARCHIVE_BYTES:
        raise ValueError(f"归档体积超过安全上限: {archive}")
    lower_name = archive.name.lower()
    if lower_name.endswith(".zip"):
        _safe_extract_zip(archive, member_name, expected_norm, target, max_binary_bytes)
    elif lower_name.endswith((".tar.gz", ".tgz")):
        _safe_extract_tar(archive, member_name, expected_norm, target, max_binary_bytes)
    else:
        raise ValueError(f"不支持的归档格式（需要 .zip / .tar.gz / .tgz）: {archive.name}")


def _machine_field_for_platform(platform: str) -> str:
    if platform.startswith("linux-"):
        return "elf_machine"
    if platform.startswith("windows-"):
        return "pe_machine"
    if platform.startswith("darwin-"):
        return "macho_cputype"
    return "binary_machine"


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
    platform = asset["platform"]
    archive = download_and_verify(asset, cache_dir, offline=offline)
    safe_extract_binary(archive, asset["archive_member"], target)
    machine = validate_binary(target, platform)
    # 核对清单声明字段，防止清单与二进制头不一致。
    if platform.startswith("linux-"):
        declared_machine = asset.get("elf_machine")
        if declared_machine is not None and int(declared_machine) != machine:
            raise ValueError(
                f"{component} ({platform}) 清单 elf_machine={declared_machine} 与二进制 {machine} 不一致"
            )
    elif platform.startswith("windows-"):
        declared_machine = asset.get("pe_machine")
        if declared_machine is not None and int(declared_machine) != machine:
            raise ValueError(
                f"{component} ({platform}) 清单 pe_machine={declared_machine} 与二进制 {machine} 不一致"
            )
    elif platform.startswith("darwin-"):
        declared_arch = str(asset.get("cpu_arch", "")).strip().lower()
        expected_arch = platform.split("-", 1)[1]
        if declared_arch and declared_arch != expected_arch:
            raise ValueError(
                f"{component} ({platform}) 清单 cpu_arch={declared_arch} 与目标架构 {expected_arch} 不一致"
            )
    target.chmod(0o755)
    result = {
        "component": component,
        "version": asset["version"],
        "platform": platform,
        "source": "release",
        "filename": asset["filename"],
        "archive_sha256": asset["sha256"],
        "binary_sha256": digest(target),
        "size": target.stat().st_size,
        _machine_field_for_platform(platform): machine,
    }
    return result


def install_local_binary(component: str, arch: str, src: Path, target: Path) -> dict[str, Any]:
    platform = normalize_platform(arch)
    resolved = src.expanduser().resolve()
    if not resolved.is_file():
        raise ValueError(f"本地 {component} 二进制不存在或不是普通文件: {src}")
    size = resolved.stat().st_size
    if size <= 0 or size > MAX_BINARY_BYTES:
        raise ValueError(f"本地 {component} 二进制大小异常: {size} 字节")
    machine = validate_binary(resolved, platform)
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
        "platform": platform,
        "source": "local",
        "filename": str(resolved),
        "binary_sha256": digest(target),
        "size": target.stat().st_size,
        _machine_field_for_platform(platform): machine,
    }
