# @author yinlb, kimi-flash, deepseek-flash
# Thin wrapper around the Go selfcheck engine in llm-tool.

param(
    [string]$BaseUrl = 'http://127.0.0.1:8080',
    [string]$ModelPath = '',
    [int]$Context = 0,
    [string]$ResultFile = ''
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

$cli = @('selfcheck', '--base-url', $BaseUrl, '--context', "$Context")
if ($ModelPath) { $cli += @('--model-path', $ModelPath) }
if ($ResultFile) { $cli += @('--result-file', $ResultFile) }
& $exe @cli
exit $LASTEXITCODE
