# @author yinlb, kimi-flash, deepseek-flash
# Rebuild llm-tool binaries for all supported platforms using only Go stdlib.
# Builds to a staging directory first and syncs deploy/bin only after every
# platform passes gofmt, cross-platform go vet, unit tests and build.

param(
    [string]$GoExe = '',
    [switch]$NonInteractive
)

$ErrorActionPreference = 'Stop'
$project = Split-Path -Parent $PSScriptRoot
if (-not $project) { $project = Split-Path -Parent ((Get-Location).Path) }
$srcDir = Join-Path $project (Join-Path 'tools' 'llmtool')
$outDir = Join-Path $project (Join-Path 'deploy' 'bin')
$cacheRoot = Join-Path $project 'cache'
$toolchainRoot = Join-Path $cacheRoot 'toolchains'
$localGo = Join-Path $toolchainRoot (Join-Path 'go' (Join-Path 'bin' 'go.exe'))

function Read-Prompt([string]$Prompt) {
    # Print non-ASCII prompts via Write-Host and keep Read-Host prompt empty.
    if ($Prompt) { Write-Host ($Prompt.TrimEnd() + ': ') -NoNewline }
    return (Read-Host)
}

function Install-PortableGo {
    param([string]$DestRoot, [string]$ExpectedGoExe)
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    $mirror = 'https://golang.google.cn/dl'
    Write-Host "查询便携版 Go 版本信息：$mirror/?mode=json"
    try {
        $resp = Invoke-WebRequest -Uri "$mirror/?mode=json" -UseBasicParsing -TimeoutSec 30
        $releases = ConvertFrom-Json $resp.Content
        $ver = $releases[0].version
        $pkg = @($releases[0].files | Where-Object { $_.os -eq 'windows' -and $_.arch -eq 'amd64' -and $_.kind -eq 'archive' } | Select-Object -First 1)[0]
        if (-not $pkg -or -not $pkg.filename) { throw '未找到 windows-amd64 zip 包信息' }
    } catch {
        Write-Warning ("获取 Go 下载列表失败：{0}" -f $_.Exception.Message)
        return $null
    }
    New-Item -ItemType Directory -Force -Path $DestRoot | Out-Null
    $zipPath = Join-Path $DestRoot $pkg.filename
    if (Test-Path -LiteralPath $zipPath) {
        $zipPath = Join-Path $DestRoot (('{0}-{1}.zip' -f [System.IO.Path]::GetFileNameWithoutExtension($pkg.filename), (Get-Date -Format 'yyyyMMddHHmmss')))
    }
    Write-Host ("正在下载 {0} 到 {1} ..." -f $pkg.filename, $zipPath)
    try {
        Invoke-WebRequest -Uri "$mirror/$($pkg.filename)" -OutFile $zipPath -UseBasicParsing -TimeoutSec 600
        Write-Host "正在解压到 $DestRoot ..."
        Expand-Archive -LiteralPath $zipPath -DestinationPath $DestRoot -Force
    } catch {
        Write-Warning ("下载或解压失败：{0}" -f $_.Exception.Message)
        return $null
    }
    if (Test-Path -LiteralPath $ExpectedGoExe -PathType Leaf) { return $ExpectedGoExe }
    Write-Warning "解压后仍未找到 $ExpectedGoExe"
    return $null
}

if ($GoExe -and -not (Test-Path -LiteralPath $GoExe -PathType Leaf)) {
    throw "指定的 -GoExe 不存在：$GoExe"
}
while (-not $GoExe) {
    if (Test-Path -LiteralPath $localGo -PathType Leaf) {
        $GoExe = $localGo
        break
    }
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) {
        $GoExe = $cmd.Source
        break
    }
    if ($NonInteractive -or [Console]::IsInputRedirected) {
        throw '未找到 Go 工具链。请用 -GoExe <go.exe路径> 指定，或预先将便携 Go 放到 cache/toolchains/go。'
    }
    Write-Host ''
    Write-Host '=== 首次运行需准备编译组件：未检测到 Go 工具链 ===' -ForegroundColor Cyan
    Write-Host '  部署列表程序 llm-tool 需要在本机编译一次，请选择 Go 的获取方式：'
    Write-Host '  1. 自动下载便携版 Go（仅解压到本项目 cache/toolchains/go，不安装、不改系统 PATH）'
    Write-Host '  2. 本机已安装 Go，手动输入 go.exe 的完整路径（例如 C:\Program Files\Go\bin\go.exe）'
    Write-Host '  q. 退出部署'
    $choice = Read-Prompt '请输入选项编号 (1/2/q)'
    if ($null -eq $choice -or $choice.Trim() -eq 'q') { throw '已取消，未找到 Go 工具链。' }
    switch ($choice.Trim()) {
        '1' { $GoExe = Install-PortableGo -DestRoot $toolchainRoot -ExpectedGoExe $localGo }
        '2' {
            $manual = Read-Prompt '请输入 go.exe 完整路径'
            if ($manual) {
                $manual = $manual.Trim().Trim('"')
                if (Test-Path -LiteralPath $manual -PathType Leaf) { $GoExe = $manual }
                else { Write-Warning "路径不存在：$manual" }
            }
        }
        default { Write-Warning '无效输入，请重新选择。' }
    }
}
$gofmtExe = Join-Path (Split-Path -Parent $GoExe) 'gofmt.exe'
if (-not (Test-Path -LiteralPath $gofmtExe -PathType Leaf)) {
    $gofmtCmd = Get-Command gofmt -ErrorAction SilentlyContinue
    if ($gofmtCmd) { $gofmtExe = $gofmtCmd.Source } else { $gofmtExe = $null }
}

# Save caller environment and restore it in finally so dot-sourcing is safe too.
$savedEnv = @{}
foreach ($name in @('GOCACHE', 'GOTMPDIR', 'GOPATH', 'CGO_ENABLED', 'GOOS', 'GOARCH')) {
    $savedEnv[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}

$stageDir = Join-Path $cacheRoot ('build-staging-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
$targets = @(
    @('windows', 'amd64', '.exe'),
    @('linux', 'amd64', ''),
    @('linux', 'arm64', ''),
    @('darwin', 'amd64', ''),
    @('darwin', 'arm64', '')
)

Push-Location $srcDir
try {
    New-Item -ItemType Directory -Force -Path (Join-Path $cacheRoot 'go-tmp'), (Join-Path $cacheRoot 'go-build'), (Join-Path $cacheRoot 'go-path'), $stageDir | Out-Null
    $env:GOCACHE = Join-Path $cacheRoot 'go-build'
    $env:GOTMPDIR = Join-Path $cacheRoot 'go-tmp'
    $env:GOPATH = Join-Path $cacheRoot 'go-path'
    $env:CGO_ENABLED = '0'

    if ($gofmtExe) {
        $unformatted = @(& $gofmtExe -l .)
        if ($unformatted.Count -gt 0) {
            throw ('gofmt check failed; run gofmt -w on: ' + ($unformatted -join ', '))
        }
    }

    # Cross-platform vet and compile of tests for every target (catches OS-tagged files).
    foreach ($t in $targets) {
        $env:GOOS = $t[0]
        $env:GOARCH = $t[1]
        Write-Output ("[build] go vet {0}/{1}" -f $t[0], $t[1])
        & $GoExe vet . 2>&1 | ForEach-Object { Write-Output $_ }
        if ($LASTEXITCODE -ne 0) { throw "go vet failed for $($t[0])/$($t[1])" }
    }

    # Host unit tests (run native test binary on host GOOS/GOARCH).
    Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue
    Write-Output '[build] go test (host)'
    & $GoExe test -count=1 -v . 2>&1 | ForEach-Object { Write-Output $_ }
    if ($LASTEXITCODE -ne 0) { throw 'go test failed' }

    foreach ($t in $targets) {
        $env:GOOS = $t[0]
        $env:GOARCH = $t[1]
        $name = "llm-tool-{0}-{1}{2}" -f $t[0], $t[1], $t[2]
        $stageOut = Join-Path $stageDir $name
        Write-Output ("[build] go build {0}" -f $name)
        & $GoExe build -trimpath -ldflags='-s -w' -o $stageOut . 2>&1 | ForEach-Object { Write-Output $_ }
        if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $stageOut -PathType Leaf)) {
            throw "build failed for $($t[0])/$($t[1])"
        }
    }

    # All targets succeeded: sync into deploy/bin atomically per file.
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null
    foreach ($t in $targets) {
        $name = "llm-tool-{0}-{1}{2}" -f $t[0], $t[1], $t[2]
        $dst = Join-Path $outDir $name
        $tmpDst = $dst + '.new'
        Copy-Item -LiteralPath (Join-Path $stageDir $name) -Destination $tmpDst -Force
        Move-Item -LiteralPath $tmpDst -Destination $dst -Force
        Write-Output ("built " + $dst)
    }
    $aliasDst = Join-Path $outDir 'llm-tool.exe'
    $aliasTmp = $aliasDst + '.new'
    Copy-Item -LiteralPath (Join-Path $outDir 'llm-tool-windows-amd64.exe') -Destination $aliasTmp -Force
    Move-Item -LiteralPath $aliasTmp -Destination $aliasDst -Force
    Write-Output ("built " + $aliasDst)
} finally {
    Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue
    foreach ($name in $savedEnv.Keys) {
        if ($null -eq $savedEnv[$name]) {
            Remove-Item ("Env:" + $name) -ErrorAction SilentlyContinue
        } else {
            [Environment]::SetEnvironmentVariable($name, $savedEnv[$name], 'Process')
        }
    }
    Pop-Location
}
