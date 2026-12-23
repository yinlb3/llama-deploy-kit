# @author yinlb, kimi-flash, deepseek-flash
# Static regression check for the install-time estimator (no model is launched).
# Uses the actual GGUF files in -ModelsDir (default project models/) so it does not
# depend on hard-coded menu indices or specific pre-existing model files.

param(
    [string]$ModelsDir = '',
    [int]$TestVramMB = 8192
)

$ErrorActionPreference = 'Stop'
$deployDir = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$project = (Resolve-Path (Join-Path $deployDir '..')).Path
if (-not $ModelsDir) { $ModelsDir = Join-Path $project 'models' }

$exe = Join-Path $deployDir 'bin\llm-tool-windows-amd64.exe'
if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) { $exe = Join-Path $deployDir 'bin\llm-tool.exe' }
if (-not (Test-Path -LiteralPath $exe -PathType Leaf)) {
    Write-Output 'FAIL llm-tool binary missing'
    exit 1
}

$models = @(Get-ChildItem -LiteralPath $ModelsDir -Filter *.gguf -File -ErrorAction SilentlyContinue | Sort-Object Name)
if ($models.Count -eq 0) {
    Write-Output ("FAIL no GGUF models found in " + $ModelsDir)
    exit 1
}

$failed = 0
foreach ($m in $models) {
    $j = (& $exe plan --model $m.FullName --vram $TestVramMB) | Out-String | ConvertFrom-Json
    $ok1 = ($j.BlockCount -gt 0 -and $j.Ctx -gt 0 -and @('full','partial','cpu') -contains $j.Offload -and $j.Reason)
    # At generous VRAM (e.g. 64 GiB budget) every model must fit full GPU.
    $jHigh = (& $exe plan --model $m.FullName --vram 65536) | Out-String | ConvertFrom-Json
    $okHigh = ($jHigh.Offload -eq 'full' -and $jHigh.FullGpu -eq $true)
    # Override checks: ctx=4096 and offload=cpu must be honored consistently.
    $jCpu = (& $exe plan --model $m.FullName --vram $TestVramMB --offload cpu --ctx 4096) | Out-String | ConvertFrom-Json
    $okCpu = ($jCpu.Offload -eq 'cpu' -and $jCpu.MaxGpuLayers -eq 0 -and $jCpu.Ctx -eq 4096 -and $jCpu.FullGpu -eq $false)

    if ($ok1 -and $okHigh -and $okCpu) {
        Write-Output ("PASS " + $m.Name + " (ctx=" + $j.Ctx + ", kv=" + $j.Kv + ", offload=" + $j.Offload + ")")
    } else {
        $failed++
        Write-Output ("FAIL " + $m.Name + " ok1=$ok1 okHigh=$okHigh okCpu=$okCpu")
    }
}

# Also verify deploy.ps1 -NonInteractive -DryRun works without menu input and prints ctx from plan.
$targetModel = $models[0]
$out = @(powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $deployDir 'deploy.ps1') -NonInteractive -DryRun -ModelName $targetModel.Name 2>&1) | Out-String
if ($LASTEXITCODE -eq 0 -and $out -match '=== DRY RUN ===' -and $out -match '-c\s+\d+') {
    Write-Output ("PASS deploy.ps1 non-interactive dry run: " + $targetModel.Name)
} else {
    $failed++
    Write-Output ("FAIL deploy.ps1 non-interactive dry run for " + $targetModel.Name)
}

Write-Output ("plan_regression: " + (($models.Count + 1) - $failed) + "/" + ($models.Count + 1) + " passed")
if ($failed -gt 0) { exit 1 } else { exit 0 }
