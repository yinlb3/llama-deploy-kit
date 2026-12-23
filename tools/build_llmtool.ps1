# @author yinlb, kimi-flash, deepseek-flash
# Rebuild llm-tool binaries for all supported platforms using only Go stdlib.
# Builds to a staging directory first and syncs deploy/bin only after every
# platform passes gofmt, cross-platform go vet, unit tests and build.

param(
    [string]$GoExe = ''
)

$ErrorActionPreference = 'Stop'
$project = Split-Path -Parent $PSScriptRoot
if (-not $project) { $project = Split-Path -Parent ((Get-Location).Path) }
$srcDir = Join-Path $project (Join-Path 'tools' 'llmtool')
$outDir = Join-Path $project (Join-Path 'deploy' 'bin')
$cacheRoot = Join-Path $project 'cache'

if (-not $GoExe) {
    $localGo = Join-Path $cacheRoot (Join-Path 'toolchains' (Join-Path 'go' (Join-Path 'bin' 'go.exe')))
    if (Test-Path -LiteralPath $localGo -PathType Leaf) {
        $GoExe = $localGo
    } else {
        $cmd = Get-Command go -ErrorAction SilentlyContinue
        if ($cmd) { $GoExe = $cmd.Source }
    }
}
if (-not $GoExe -or -not (Test-Path -LiteralPath $GoExe -PathType Leaf)) {
    throw 'Go toolchain not found. Pass -GoExe <path-to-go.exe> or place portable Go in cache/toolchains/go.'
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
