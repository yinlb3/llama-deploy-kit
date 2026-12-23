# @author yinlb, kimi-flash, deepseek-flash
# Thin wrapper around the Go regression smoke engine in llm-tool.
# Exit codes: 0 completed (no regression candidate), 3 regression candidate(s), 1 error.

param(
    [string]$BaseUrl = 'http://127.0.0.1:8080',
    [string]$ModelPath = '',
    [string]$BaselineDir = '',
    [switch]$SaveBaseline,
    [switch]$AllowFailedBaseline
)

$ErrorActionPreference = 'Stop'
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$exe = $null
foreach ($c in @(
    (Join-Path $PSScriptRoot ("bin\llm-tool-windows-{0}.exe" -f $arch)),
    (Join-Path $PSScriptRoot 'bin\llm-tool-windows-amd64.exe'),
    (Join-Path $PSScriptRoot 'bin\llm-tool.exe')
)) {
    if (Test-Path -LiteralPath $c -PathType Leaf) { $exe = $c; break }
}
if (-not $exe) {
    Write-Error "llm-tool binary not found in $PSScriptRoot\bin"
    exit 1
}

$cli = @('verify', '--base-url', $BaseUrl)
if ($ModelPath) { $cli += @('--model-path', $ModelPath) }
if ($BaselineDir) { $cli += @('--baseline-dir', $BaselineDir) }
if ($SaveBaseline) { $cli += '--save-baseline' }
if ($AllowFailedBaseline) { $cli += '--allow-failed-baseline' }
& $exe @cli
exit $LASTEXITCODE
