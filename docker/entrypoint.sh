#!/bin/bash
set -euo pipefail

APP_BIN="/usr/local/bin/tg-fnos-dl"

if [[ $# -eq 0 ]]; then
    set -- serve
elif [[ "$1" == "${APP_BIN}" || "$1" == "tg-fnos-dl" ]]; then
    shift
    if [[ $# -eq 0 ]]; then
        set -- serve
    fi
fi

is_app_subcommand() {
    case "${1:-}" in
        serve|healthcheck|reorg|reset-password|verify-tdl|version|--version|help|-h|--help|-*)
            return 0
            ;;
        *)
            return 1
            ;;
    esac
}

# 非 tg-fnos-dl 子命令（例如调试 shell bash / sh）原样直通执行
if ! is_app_subcommand "$1"; then
    exec "$@"
fi

# 无状态只读子命令无需修改目录属主，直接执行
case "$1" in
    healthcheck|version|--version|help|-h|--help)
        exec "${APP_BIN}" "$@"
        ;;
esac

normalize_safe_abs_dir() {
    local raw="$1"
    local label="$2"
    if [[ -z "${raw}" || "${raw}" != /* ]]; then
        echo "错误: ${label} (${raw}) 必须为以 / 开头的绝对路径" >&2
        return 1
    fi
    if [[ "/${raw}/" == *"/../"* || "/${raw}/" == *"/./"* ]]; then
        echo "错误: ${label} (${raw}) 不能包含相对跳转路径段 (. 或 ..)" >&2
        return 1
    fi
    local clean
    clean="$(realpath -ms -- "${raw}")"
    case "${clean}" in
        "/"|"/bin"|"/bin/"*|"/sbin"|"/sbin/"*|"/usr"|"/usr/"*|"/etc"|"/etc/"*|"/lib"|"/lib/"*|"/lib64"|"/lib64/"*|"/proc"|"/proc/"*|"/sys"|"/sys/"*|"/dev"|"/dev/"*|"/run"|"/run/"*)
            echo "错误: ${label} (${clean}) 不能指向容器根文件系统或系统受保护目录" >&2
            return 1
            ;;
    esac
    printf '%s' "${clean}"
}

assert_no_symlink_chain() {
    local dir="$1"
    local label="$2"
    if [[ -L "${dir}" ]]; then
        echo "错误: ${label} (${dir}) 不能是符号链接" >&2
        return 1
    fi
    local logical physical current="" part
    logical="$(realpath -ms -- "${dir}")"
    if ! physical="$(realpath -mP -- "${dir}" 2>/dev/null)"; then
        echo "错误: ${label} (${dir}) 路径链无法解析（可能存在符号链接环或非法路径）" >&2
        return 1
    fi
    if [[ "${logical}" != "${physical}" ]]; then
        echo "错误: ${label} (${dir}) 路径链中包含符号链接 (${physical})" >&2
        return 1
    fi
    # 逐级核对已存在组件，防止末尾路径尚不存在时漏判父级符号链接。
    local -a path_parts=()
    IFS='/' read -r -a path_parts <<< "${logical}"
    for part in "${path_parts[@]}"; do
        [[ -z "${part}" ]] && continue
        current="${current}/${part}"
        if [[ -L "${current}" ]]; then
            echo "错误: ${label} (${current}) 路径链中包含符号链接" >&2
            return 1
        fi
    done
    return 0
}

scan_state_symlinks() {
    local link link_name link_target
    while IFS= read -r -d '' link; do
        link_name="$(basename -- "${link}")"
        if [[ -d "${link}" ]]; then
            echo "错误: 状态目录包含目录类型的符号链接: ${link}" >&2
            return 1
        fi
        link_target="$(readlink -- "${link}" 2>/dev/null || true)"
        # 仅允许 Linux tdl 运行时创建的日志链接 latest.log -> /proc/self/fd/2。
        if [[ "${link_name}" == "latest.log" && "${link_target}" == "/proc/self/fd/2" ]]; then
            continue
        fi
        echo "错误: 状态目录包含非法符号链接: ${link} -> ${link_target:-未知}" >&2
        return 1
    done < <(find -P "${DATA_DIR}" -xdev -type l -print0)
    return 0
}

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
UMASK_VAL="${UMASK:-022}"
TZ_VAL="${TZ:-Asia/Shanghai}"
DATA_DIR="$(normalize_safe_abs_dir "${TRIM_PKGVAR:-/data}" "TRIM_PKGVAR")"

if [[ ! "${PUID}" =~ ^[0-9]+$ ]] || [[ ! "${PGID}" =~ ^[0-9]+$ ]]; then
    echo "错误: PUID (${PUID}) 与 PGID (${PGID}) 必须为非负整数" >&2
    exit 1
fi

if [[ "${UMASK_VAL}" =~ ^[0-7]{1,4}$ ]] && (( 8#${UMASK_VAL} <= 8#077 )); then
    umask "${UMASK_VAL}"
    export UMASK="${UMASK_VAL}"
else
    echo "警告: UMASK=${UMASK_VAL} 非法或剥夺了属主权限，已回退为 022" >&2
    umask 022
    export UMASK="022"
fi

if [[ -n "${TZ_VAL}" ]]; then
    export TZ="${TZ_VAL}"
    zone_file="/usr/share/zoneinfo/${TZ_VAL}"
    if [[ "$(id -u)" == "0" && -f "${zone_file}" ]]; then
        resolved_zone="$(realpath "${zone_file}" 2>/dev/null || true)"
        if [[ "${resolved_zone}" == /usr/share/zoneinfo/* ]]; then
            ln -snf "${resolved_zone}" /etc/localtime 2>/dev/null || true
            printf '%s\n' "${TZ_VAL}" > /etc/timezone 2>/dev/null || true
        fi
    fi
fi

# 两份配置分别归一化，只在检查挂载时取并集。
declare -a DOWNLOAD_DIRS=()
normalize_downloads() {
    local raw="$1" output="$2" item dir
    local -a items=() normalized=()
    if [[ "$raw" == *$'\n'* || "$raw" == *$'\r'* ]]; then
        echo "错误: 下载目录不得包含换行" >&2
        return 1
    fi
    IFS=: read -r -a items <<< "$raw"
    for item in "${items[@]}"; do
        [[ -z "$item" ]] && continue
        dir="$(normalize_safe_abs_dir "$item" "下载目录")"
        if [[ "$DATA_DIR" == "$dir" || "$DATA_DIR" == "$dir/"* || "$dir" == "$DATA_DIR/"* ]]; then
            echo "错误: 状态目录与下载目录不能重叠" >&2
            return 1
        fi
        assert_no_symlink_chain "$dir" "下载目录"
        normalized+=("$dir")
        DOWNLOAD_DIRS+=("$dir")
    done
    if (( ${#normalized[@]} == 0 )); then
        echo "错误: 没有有效下载目录" >&2
        return 1
    fi
    local IFS=:
    printf -v "$output" '%s' "${normalized[*]}"
    export "$output"
}
normalize_downloads "${TRIM_DATA_SHARE_PATHS:-/downloads}" TRIM_DATA_SHARE_PATHS
normalize_downloads "${TRIM_DATA_ACCESSIBLE_PATHS:-$TRIM_DATA_SHARE_PATHS}" TRIM_DATA_ACCESSIBLE_PATHS

assert_no_symlink_chain "$DATA_DIR" "状态目录"
if [[ "$(id -u)" == "0" ]]; then
    # 通过逐级打开的目录句柄创建私有目录，避免按路径递归修改挂载卷。
    /usr/local/bin/telepull-volume state "$DATA_DIR" "$PUID" "$PGID"
    if [[ "${PGID}" != "0" ]] && ! getent group "${PGID}" >/dev/null 2>&1; then
        groupadd -g "${PGID}" telepull 2>/dev/null || true
    fi
    if [[ "${PUID}" != "0" ]] && ! getent passwd "${PUID}" >/dev/null 2>&1; then
        useradd -u "${PUID}" -g "${PGID}" -d "${DATA_DIR}/tdl_home" -M -s /usr/sbin/nologin telepull 2>/dev/null || true
    fi
else
    if [[ ! -w "${DATA_DIR}" ]]; then
        echo "错误: 当前非 root 容器用户 ($(id -u):$(id -g)) 对状态目录 ${DATA_DIR} 无写入权限" >&2
        exit 1
    fi
fi
assert_no_symlink_chain "$DATA_DIR" "状态目录"
scan_state_symlinks

# 下载目录非递归安全可写检测：绝不对既有媒体库执行 chown -R
for dl_dir in "${DOWNLOAD_DIRS[@]}"; do
    if ! assert_no_symlink_chain "${dl_dir}" "下载目录"; then
        exit 1
    fi
    if [[ "$(id -u)" == "0" ]]; then
        if ! gosu "$PUID:$PGID" test -w "$dl_dir"; then
            # 只读或权限受限的媒体目录允许只读挂载用于浏览，telepull-volume 失败不应阻止容器启动。
            /usr/local/bin/telepull-volume media "$dl_dir" "$PUID" "$PGID" || echo "警告: 无法调整下载目录属主（只读挂载或权限受限）: $dl_dir" >&2
        fi
        if ! gosu "$PUID:$PGID" test -w "$dl_dir"; then
            echo "警告: UID:GID (${PUID}:${PGID}) 对下载目录 ${dl_dir} 无写权限，请核对宿主机目录权限或 PUID/PGID 配置" >&2
        fi
    else
        mkdir -p "$dl_dir" 2>/dev/null || true
        if [[ ! -w "${dl_dir}" ]]; then
            echo "警告: 当前容器用户 ($(id -u):$(id -g)) 对下载目录 ${dl_dir} 无写权限" >&2
        fi
    fi
    assert_no_symlink_chain "$dl_dir" "下载目录"
done

export APP_PLATFORM="${APP_PLATFORM:-docker}"
export TRIM_PKGVAR="${DATA_DIR}"
export HOME="${DATA_DIR}/tdl_home"

if [[ "$(id -u)" == "0" ]] && [[ "${PUID}" != "0" || "${PGID}" != "0" ]]; then
    exec gosu "${PUID}:${PGID}" "${APP_BIN}" "$@"
fi

exec "${APP_BIN}" "$@"
