param(
    [ValidateSet('x86', 'arm', 'all')]
    [string]$Arch = 'all',
    [Alias('-version')]
    [string]$Version = '2.0.0',
    [Alias('tdl-cache-dir', '-tdl-cache-dir')]
    [string]$TdlCacheDir,
    [Alias('cache-dir', 'proxy-cache-dir', '-cache-dir', '-proxy-cache-dir')]
    [string]$CacheDir,
    [Alias('sing-box-bin', '-sing-box-bin')]
    [string]$SingBoxBin,
    [Alias('Lite', 'without-sing-box', '-without-sing-box', '-lite')]
    [switch]$WithoutSingBox,
    [Alias('-offline')]
    [switch]$Offline
)

$ErrorActionPreference = 'Stop'
$buildArgs = @((Join-Path $PSScriptRoot 'build_fpk.py'), '--arch', $Arch, '--version', $Version)
if ($TdlCacheDir) { $buildArgs += @('--tdl-cache-dir', $TdlCacheDir) }
if ($CacheDir) { $buildArgs += @('--cache-dir', $CacheDir) }
if ($SingBoxBin) { $buildArgs += @('--sing-box-bin', $SingBoxBin) }
if ($WithoutSingBox) { $buildArgs += '--without-sing-box' }
if ($Offline) { $buildArgs += '--offline' }
if (Get-Command python -ErrorAction SilentlyContinue) {
    & python @buildArgs
} else {
    & py -3 @buildArgs
}
exit $LASTEXITCODE
