<#
.SYNOPSIS
    打包飞牛 FPK 并通过 SSH 免密原地热更新到飞牛 NAS（保留应用中心文件夹权限与全部数据）。

.DESCRIPTION
    1. 调用 scripts/build-fpk.ps1 生成标准 .fpk 安装包；
    2. 使用 scp -O 将 .fpk 上传到目标 NAS；
    3. 不卸载应用，仅停止服务 -> 原地替换二进制/脚本/清单版本 -> 重启服务；
       完整保留飞牛应用中心里配置的文件夹权限（TRIM_DATA_ACCESSIBLE_PATHS / ACL）、数据库与登录态。

.EXAMPLE
    .\scripts\deploy-fnos.ps1 -Version 2.0.6
    .\scripts\deploy-fnos.ps1 -HostAlias fnos -Version 2.0.6 -SkipBuild
#>
param(
    [string]$HostAlias = 'fnos',
    [ValidateSet('x86', 'arm')]
    [string]$Arch = 'x86',
    [string]$Version = '',
    [switch]$SkipBuild,
    [switch]$Online,
    [switch]$KeepRemoteFpk
)

$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
$distDir = Join-Path $repoRoot 'dist'

function Get-NextVersion {
    $latest = Get-ChildItem -Path $distDir -Filter "tg-fnos-dl-*-$Arch.fpk" -ErrorAction SilentlyContinue |
        ForEach-Object {
            if ($_.Name -match '^tg-fnos-dl-(\d+)\.(\d+)\.(\d+)-') {
                [pscustomobject]@{
                    Major = [int]$Matches[1]
                    Minor = [int]$Matches[2]
                    Patch = [int]$Matches[3]
                }
            }
        } |
        Sort-Object Major, Minor, Patch -Descending |
        Select-Object -First 1

    if ($latest) {
        return "$($latest.Major).$($latest.Minor).$($latest.Patch + 1)"
    }
    return '2.0.5'
}

if (-not $Version) {
    if ($SkipBuild) {
        $existing = Get-ChildItem -Path $distDir -Filter "tg-fnos-dl-*-$Arch.fpk" -ErrorAction SilentlyContinue |
            Sort-Object LastWriteTime -Descending |
            Select-Object -First 1
        if (-not $existing -or $existing.Name -notmatch '^tg-fnos-dl-([0-9.]+)-') {
            throw "未在 dist/ 中找到可部署的 $Arch FPK 包，请指定 -Version 或去掉 -SkipBuild"
        }
        $Version = $Matches[1]
    } else {
        $Version = Get-NextVersion
    }
}

$fpkName = "tg-fnos-dl-$Version-$Arch.fpk"
$fpkPath = Join-Path $distDir $fpkName

if (-not $SkipBuild) {
    Write-Host "==> [1/3] 打包 $fpkName ..." -ForegroundColor Cyan
    $buildArgs = @{
        Arch    = $Arch
        Version = $Version
    }
    if (-not $Online) {
        $buildArgs['Offline'] = $true
    }
    & (Join-Path $PSScriptRoot 'build-fpk.ps1') @buildArgs
    if ($LASTEXITCODE -ne 0) {
        throw "FPK 打包失败 (exit $LASTEXITCODE)"
    }
}

if (-not (Test-Path $fpkPath)) {
    throw "未找到打包产物：$fpkPath"
}

$remoteFpk = if ($KeepRemoteFpk) { "/home/Bryece/$fpkName" } else { "/tmp/$fpkName" }

Write-Host "==> [2/3] 上传 $fpkName 到 $HostAlias ($remoteFpk) ..." -ForegroundColor Cyan
& scp -O -o BatchMode=yes $fpkPath "${HostAlias}:${remoteFpk}"
if ($LASTEXITCODE -ne 0) {
    throw "上传 FPK 失败 (exit $LASTEXITCODE)"
}

Write-Host "==> [3/3] 在 $HostAlias 原地热更新（保留文件夹权限与数据）..." -ForegroundColor Cyan

# 通过 stdin 传入 bash 脚本，避免 Windows OpenSSH 转义引号问题。
$remoteScript = @'
set -euo pipefail
FPK_PATH="$1"
KEEP_FPK="$2"
APP="tg-fnos-dl"
APP_ROOT="/var/apps/$APP"
TARGET="$APP_ROOT/target"

if [[ ! -d "$TARGET/bin" ]]; then
    echo "[ERROR] 未检测到已安装的 $APP，请先在飞牛应用中心手动安装一次 .fpk" >&2
    exit 1
fi

TMP_DIR=$(mktemp -d /tmp/tg-hotupdate.XXXXXX)
cleanup() {
    rm -rf "$TMP_DIR"
    if [[ "$KEEP_FPK" != "1" ]]; then
        rm -f "$FPK_PATH"
    fi
}
trap cleanup EXIT

tar -xzf "$FPK_PATH" -C "$TMP_DIR"
mkdir -p "$TMP_DIR/app"
tar -xzf "$TMP_DIR/app.tgz" -C "$TMP_DIR/app"

if [[ ! -x "$TMP_DIR/app/bin/$APP" ]]; then
    echo "[ERROR] FPK 内未找到可执行文件 bin/$APP" >&2
    exit 1
fi

echo "--> 停止服务 $APP ..."
sudo -n appcenter-cli stop "$APP" || true

echo "--> 原地替换二进制、脚本与清单（不动 shares 与文件夹权限）..."
OWNER=$(stat -c '%u:%g' "$TARGET/bin/$APP" 2>/dev/null || echo 'tg-fnos-dl:tg-fnos-dl')
sudo -n install -o "${OWNER%:*}" -g "${OWNER#*:}" -m 0755 "$TMP_DIR/app/bin/$APP" "$TARGET/bin/$APP.new"
sudo -n mv -f "$TARGET/bin/$APP.new" "$TARGET/bin/$APP"

if [[ -f "$TMP_DIR/cmd/main" ]]; then
    sudo -n install -o root -g root -m 0755 "$TMP_DIR/cmd/main" "$APP_ROOT/cmd/main"
fi
if [[ -f "$TMP_DIR/manifest" ]]; then
    sudo -n install -o root -g root -m 0644 "$TMP_DIR/manifest" "$APP_ROOT/manifest"
fi

echo "--> 启动服务 $APP ..."
sudo -n appcenter-cli start "$APP"

STATUS=$(sudo -n appcenter-cli status "$APP" | tr -d '\r\n')
VER=$(grep '^version' "$APP_ROOT/manifest" | head -n 1)
CODE=$(curl -k -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:18880/ || echo '000')
echo "--> 验证完成：status=$STATUS | $VER | HTTP=$CODE"
if [[ "$STATUS" != "running" || "$CODE" != "200" ]]; then
    echo "[WARN] 服务状态或端口响应异常，请查看 /vol2/@appdata/$APP/logs/app.log" >&2
    exit 1
fi
exit 0
'@ -replace "`r`n", "`n"

$keepFlag = if ($KeepRemoteFpk) { '1' } else { '0' }
$remoteScript | & ssh -o BatchMode=yes $HostAlias "tr -d '\r' | bash -s -- '$remoteFpk' '$keepFlag'"
if ($LASTEXITCODE -ne 0) {
    throw "远端热更新失败 (exit $LASTEXITCODE)"
}

Write-Host "==> 完成：$fpkName 已原地更新到 $HostAlias，文件夹权限与数据完好保留。" -ForegroundColor Green
