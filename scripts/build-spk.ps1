param(
    [ValidateSet('x86_64', 'arm64', 'x86', 'arm', 'all')]
    [string]$Arch = 'all',
    [string]$Version = '2.0.0',
    [string]$Build = '0001',
    [string]$TdlCacheDir = ''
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
$python = if (Get-Command python -ErrorAction SilentlyContinue) { 'python' } else { 'py' }
& $python @scriptArgs
exit $LASTEXITCODE
