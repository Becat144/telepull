param(
    [ValidateSet('x86', 'arm', 'all')]
    [string]$Arch = 'all',
    [Alias('-version')]
    [string]$Version = '2.0.0',
    [Alias('tdl-cache-dir', '-tdl-cache-dir')]
    [string]$TdlCacheDir
)

$ErrorActionPreference = 'Stop'
$buildArgs = @((Join-Path $PSScriptRoot 'build_fpk.py'), '--arch', $Arch, '--version', $Version)
if ($TdlCacheDir) { $buildArgs += @('--tdl-cache-dir', $TdlCacheDir) }
if (Get-Command python -ErrorAction SilentlyContinue) {
    & python @buildArgs
} else {
    & py -3 @buildArgs
}
exit $LASTEXITCODE
