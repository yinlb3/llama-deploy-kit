# @author yinlb, kimi-flash, deepseek-flash
# Windows wrapper for the dependency-free Go acceptance tool (llm-tool).

param(
    [string]$BaseUrl = 'http://127.0.0.1:8080',
    [string]$ModelPath = '',
    [int]$Context = 0,
    [int]$Parallel = 1,
    [string]$OutDir = '',
    [string]$Tag = '',
    [string]$Concurrency = 'auto',
    [int]$Requests = 30,
    [int]$MaxTokens = 128,
    [double]$Timeout = 300,
    [int]$SoakSeconds = 180,
    [int]$SoakConcurrency = 2,
    [string]$QualityFile = '',
    [int]$QualityLimit = 30,
    [switch]$QualityRandom,
    [int]$QualitySeed = 0,
    [int]$QualityMaxTokens = 512,
    [string]$LlamaBench = '',
    [string]$ServerExe = '',
    [string]$InterfaceFile = '',
    [int]$KernelTimeout = 900,
    [string]$BenchGens = '128,512',
    [string]$BenchDepths = '0,4096',
    [int]$KernelReps = 5,
    [int]$BenchPrompt = 512,
    [string]$BenchCtk = '',
    [string]$BenchCtv = '',
    [int]$BenchFitMiB = 0,
    [switch]$SkipContract,
    [switch]$SkipKernel,
    [switch]$SkipLoad,
    [switch]$SkipSoak,
    [switch]$SkipQuality
)

$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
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

$cli = @('assess', '--base-url', $BaseUrl, '--parallel', "$Parallel",
    '--concurrency', $Concurrency, '--requests', "$Requests",
    '--max-tokens', "$MaxTokens", '--timeout', "$Timeout",
    '--soak-seconds', "$SoakSeconds",
    '--soak-concurrency', "$SoakConcurrency", '--quality-limit', "$QualityLimit",
    '--quality-seed', "$QualitySeed", '--quality-max-tokens', "$QualityMaxTokens",
    '--kernel-timeout', "$KernelTimeout")
if ($ModelPath) { $cli += @('--model-path', $ModelPath) }
if ($Context -gt 0) { $cli += @('--context', "$Context") }
if ($OutDir) { $cli += @('--out-dir', $OutDir) }
if ($Tag) { $cli += @('--tag', $Tag) }
if ($QualityFile) { $cli += @('--quality-file', $QualityFile) }
if ($QualityRandom) { $cli += '--quality-random' }
if ($LlamaBench) { $cli += @('--llama-bench', $LlamaBench) }
if ($ServerExe) { $cli += @('--server-exe', $ServerExe) }
if ($InterfaceFile) { $cli += @('--interface-file', $InterfaceFile) }
$cli += @('--bench-gens', $BenchGens, '--bench-depths', $BenchDepths,
    '--kernel-reps', "$KernelReps", '--bench-prompt', "$BenchPrompt")
if ($BenchCtk) { $cli += @('--bench-ctk', $BenchCtk) }
if ($BenchCtv) { $cli += @('--bench-ctv', $BenchCtv) }
if ($BenchFitMiB -gt 0) { $cli += @('--bench-fit-mib', "$BenchFitMiB") }
if ($SkipContract) { $cli += '--skip-contract' }
if ($SkipKernel) { $cli += '--skip-kernel' }
if ($SkipLoad) { $cli += '--skip-load' }
if ($SkipSoak) { $cli += '--skip-soak' }
if ($SkipQuality) { $cli += '--skip-quality' }

Write-Host ("[assess.ps1] go binary: " + $exe)
& $exe @cli
exit $LASTEXITCODE
