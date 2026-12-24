param(
    [ValidateSet('x86_64', 'arm64', 'x86', 'arm', 'all')]
    [string]$Arch = 'all',
    [string]$Version = '2.0.0',
    [string]$Build = '0001',
    [string]$TdlCacheDir = '',
    [Alias('cache-dir', 'proxy-cache-dir', '-cache-dir', '-proxy-cache-dir')]
    [string]$CacheDir = '',
    [Alias('sing-box-bin', '-sing-box-bin')]
    [string]$SingBoxBin = '',
    [Alias('Lite', 'without-sing-box', '-without-sing-box', '-lite')]
    [switch]$WithoutSingBox,
    [Alias('-offline')]
    [switch]$Offline,
    [switch]$SkipWebBuild
)
$ErrorActionPreference = 'Stop'
$scriptArgs = @(
    (Join-Path $PSScriptRoot 'build_spk.py'),
    '--arch', $Arch,
    '--version', $Version,
    '--build', $Build
)
if ($TdlCacheDir) {
    $scriptArgs += @('--tdl-cache-dir', $TdlCacheDir)
}
if ($CacheDir) {
    $scriptArgs += @('--cache-dir', $CacheDir)
}
if ($SingBoxBin) {
    $scriptArgs += @('--sing-box-bin', $SingBoxBin)
}
if ($WithoutSingBox) {
    $scriptArgs += '--without-sing-box'
}
if ($Offline) {
    $scriptArgs += '--offline'
}
if ($SkipWebBuild) {
    $scriptArgs += '--skip-web-build'
}
$python = if (Get-Command python -ErrorAction SilentlyContinue) { 'python' } else { 'py' }
& $python @scriptArgs
exit $LASTEXITCODE
