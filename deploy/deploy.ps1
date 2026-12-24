# @author yinlb, kimi-flash, deepseek-flash
# Local LLM deployment tool (Windows).
# Thin orchestration over the prebuilt Go llm-tool for planning, model listing, selfcheck and verify.

param(
    [switch]$Execute,
    [switch]$DryRun,
    [string]$UiLang,
    [switch]$Stop,
    [switch]$Status,
    [string]$OfflinePackage,
    [switch]$Verify,
    [switch]$SaveBaseline,
    [int]$Parallel = 1,
    [switch]$IncludeUnqualified,
    [string]$ModelName = '',
    [switch]$NonInteractive,
    [switch]$AllowPartial,
    [int]$ContextOverride = 0
)

$ErrorActionPreference = 'Stop'
if ($Parallel -lt 1) { $Parallel = 1 }
$Root = $PSScriptRoot
$ProjectRoot = Split-Path -Parent $Root
$script:Lang = if ($UiLang) { $UiLang } elseif ($env:LLM_DEPLOY_LANG) { $env:LLM_DEPLOY_LANG } else { 'zh-CN' }
$port = '8080'
if ($env:LLM_DEPLOY_PORT) { $port = [string]$env:LLM_DEPLOY_PORT }
$StateFile = Join-Path $Root 'state.json'
$InterfaceDir = Join-Path $ProjectRoot 'config'
$InterfaceFile = Join-Path $InterfaceDir 'service_interface.json'
$CatalogModels = Join-Path $Root 'catalog_models.tsv'
$CatalogRuntime = Join-Path $Root 'catalog_runtime.tsv'
$HfHosts = @('https://hf-mirror.com', 'https://huggingface.co')

if (-not ('LlamaServerHost' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.Diagnostics;
using System.IO;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;

public class LlamaServerHost {
    private Process proc;
    private StreamWriter writer;
    private IntPtr job = IntPtr.Zero;
    private object syncLock = new object();

    [StructLayout(LayoutKind.Sequential)]
    struct JOBOBJECT_BASIC_LIMIT_INFORMATION {
        public long PerProcessUserTimeLimit;
        public long PerJobUserTimeLimit;
        public uint LimitFlags;
        public UIntPtr MinimumWorkingSetSize;
        public UIntPtr MaximumWorkingSetSize;
        public uint ActiveProcessLimit;
        public UIntPtr Affinity;
        public uint PriorityClass;
        public uint SchedulingClass;
    }
    [StructLayout(LayoutKind.Sequential)]
    struct IO_COUNTERS {
        public ulong ReadOperationCount, WriteOperationCount, OtherOperationCount;
        public ulong ReadTransferCount, WriteTransferCount, OtherTransferCount;
    }
    [StructLayout(LayoutKind.Sequential)]
    struct JOBOBJECT_EXTENDED_LIMIT_INFORMATION {
        public JOBOBJECT_BASIC_LIMIT_INFORMATION BasicLimitInformation;
        public IO_COUNTERS IoInfo;
        public UIntPtr ProcessMemoryLimit;
        public UIntPtr JobMemoryLimit;
        public UIntPtr PeakProcessMemoryUsed;
        public UIntPtr PeakJobMemoryUsed;
    }

    [DllImport("kernel32.dll", SetLastError=true)] static extern IntPtr CreateJobObject(IntPtr lpJobAttributes, string lpName);
    [DllImport("kernel32.dll", SetLastError=true)] static extern bool SetInformationJobObject(IntPtr hJob, int infoClass, IntPtr lpJobObjectInfo, uint cbJobObjectInfoLength);
    [DllImport("kernel32.dll", SetLastError=true)] static extern bool AssignProcessToJobObject(IntPtr hJob, IntPtr hProcess);
    [DllImport("kernel32.dll", SetLastError=true)] static extern bool CloseHandle(IntPtr hObject);

    public static string QuoteArg(string arg) {
        if (arg == null) return "\"\"";
        if (arg.Length > 0 && arg.IndexOfAny(new char[] { ' ', '\t', '\n', '\"' }) < 0) return arg;
        StringBuilder sb = new StringBuilder();
        sb.Append('\"');
        int backslashes = 0;
        foreach (char c in arg) {
            if (c == '\\') {
                backslashes++;
            } else if (c == '\"') {
                sb.Append('\\', backslashes * 2 + 1);
                sb.Append('\"');
                backslashes = 0;
            } else {
                sb.Append('\\', backslashes);
                backslashes = 0;
                sb.Append(c);
            }
        }
        sb.Append('\\', backslashes * 2);
        sb.Append('\"');
        return sb.ToString();
    }

    public static string BuildArguments(string[] args) {
        StringBuilder sb = new StringBuilder();
        for (int i = 0; i < args.Length; i++) {
            if (i > 0) sb.Append(' ');
            sb.Append(QuoteArg(args[i]));
        }
        return sb.ToString();
    }

    private void Pump(StreamReader sr) {
        try {
            string line;
            while ((line = sr.ReadLine()) != null) {
                lock (syncLock) {
                    if (writer != null) writer.WriteLine(line);
                }
            }
        } catch { }
    }

    public static LlamaServerHost Start(string exe, string[] args, string logPath) {
        LlamaServerHost h = new LlamaServerHost();
        string exeDir = Path.GetDirectoryName(exe);
        ProcessStartInfo psi = new ProcessStartInfo();
        psi.FileName = exe;
        psi.Arguments = BuildArguments(args);
        psi.WorkingDirectory = exeDir;
        psi.UseShellExecute = false;
        psi.CreateNoWindow = true;
        psi.RedirectStandardOutput = true;
        psi.RedirectStandardError = true;
        psi.EnvironmentVariables["PATH"] = exeDir + ";" + psi.EnvironmentVariables["PATH"];
        h.writer = new StreamWriter(logPath, false, new UTF8Encoding(false));
        h.writer.AutoFlush = true;
        h.proc = new Process();
        h.proc.StartInfo = psi;
        h.proc.Start();
        Thread tOut = new Thread(delegate() { h.Pump(h.proc.StandardOutput); });
        Thread tErr = new Thread(delegate() { h.Pump(h.proc.StandardError); });
        tOut.IsBackground = true; tErr.IsBackground = true;
        tOut.Start(); tErr.Start();
        try {
            h.job = CreateJobObject(IntPtr.Zero, null);
            if (h.job != IntPtr.Zero) {
                JOBOBJECT_EXTENDED_LIMIT_INFORMATION info = new JOBOBJECT_EXTENDED_LIMIT_INFORMATION();
                info.BasicLimitInformation.LimitFlags = 0x2000; // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
                int size = Marshal.SizeOf(typeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION));
                IntPtr ptr = Marshal.AllocHGlobal(size);
                try {
                    Marshal.StructureToPtr(info, ptr, false);
                    if (SetInformationJobObject(h.job, 9, ptr, (uint)size)) {
                        AssignProcessToJobObject(h.job, h.proc.Handle);
                    }
                } finally {
                    Marshal.FreeHGlobal(ptr);
                }
            }
        } catch { }
        return h;
    }

    public bool HasExited { get { return proc.HasExited; } }
    public int Id { get { return proc.Id; } }
    public int ExitCode { get { return proc.ExitCode; } }
    public void WaitForExit() { proc.WaitForExit(); }

    public void Stop() {
        try { if (!proc.HasExited) { proc.Kill(); } } catch { }
        try { proc.WaitForExit(5000); } catch { }
        CloseResources();
    }

    public void CloseResources() {
        try { if (writer != null) { writer.Flush(); writer.Dispose(); writer = null; } } catch { }
        try { if (job != IntPtr.Zero) { CloseHandle(job); job = IntPtr.Zero; } } catch { }
    }
}
'@
}

if (-not ('WinMemProbeYlb' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class WinMemProbeYlb {
    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Auto)]
    public class MEMORYSTATUSEX {
        public uint dwLength;
        public uint dwMemoryLoad;
        public ulong ullTotalPhys;
        public ulong ullAvailPhys;
        public ulong ullTotalPageFile;
        public ulong ullAvailPageFile;
        public ulong ullTotalVirtual;
        public ulong ullAvailVirtual;
        public ulong ullAvailExtendedVirtual;
        public MEMORYSTATUSEX() { dwLength = (uint)Marshal.SizeOf(typeof(MEMORYSTATUSEX)); }
    }
    [DllImport("kernel32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    public static extern bool GlobalMemoryStatusEx([In, Out] MEMORYSTATUSEX lpBuffer);
    public static ulong TotalPhys() { var s = new MEMORYSTATUSEX(); return GlobalMemoryStatusEx(s) ? s.ullTotalPhys : 0; }
}
'@
}

# ============ Localization ============
$script:Str = @{
    'zh-CN' = @{
        title='本地大模型部署工具'; lang_title='选择语言'; press_enter='按回车继续'; input_prompt='请输入'
        invalid='输入无效'; back='返回'; quit='退出'; cancelled='已取消'
        install_mode='安装方式'; mode_offline='离线安装（只从指定文件夹选择）'; mode_online='在线安装（从官方列表选择，需要联网）'
        model_title='选择模型'; model_path='模型目录'; model_none='没有找到模型文件'
        plan_title='部署方案'; plan_gpu='显卡'; plan_vram='可用显存'; plan_model_size='模型大小'
        plan_ratio='模型/显存比'; plan_offload='卸载方式'; offload_full='全量卸载（模型全部进显存）'
        offload_partial='部分卸载（模型部分进显存）'; offload_cpu='仅 CPU（显存不足）'
        plan_ctx='上下文长度'; plan_kv='KV 缓存类型'; plan_reason='判断依据'
        plan_confirm='按回车接受此方案'; plan_cannot='显存不足，无法部署该模型'; plan_cannot_hint='请换更小的模型，或增加显存'
        custom_title='自定义方案'; custom_kv='改 KV 缓存类型'; custom_ctx='改上下文长度'
        custom_offload='改卸载方式'; custom_done='完成，返回确认'; custom_hint='输入新值'
        model_missing_hint='模型未在本地找到；在线模式请先下载到：{0}'
        deployed='[已部署]'; toolchain_skip='使用预编译二进制，跳过编译工具检查：{0}'; custom_select='选择'
        offline_package='离线部署包（选择含 runtime/ 与 models/ 的目录）'; offline_package_prompt='部署包目录'
        runtime_title='准备推理运行时'; runtime_found='找到运行时：{0}'
        runtime_engine='  引擎：llama.cpp {0}（Windows x64 · CUDA 12.4）'; runtime_source='  来源：{0}'; runtime_dir='  目录：{0}'
        runtime_files='  文件：{0} 个压缩包，共约 {1} MB（校验 SHA-256）'; runtime_pkg='  [{0}/{1}] 正在下载 {2} ({3} MB)'
        download_progress='正在下载 {0} ...'; download_done='下载完成并通过校验：{0}'; download_fail='下载失败：{0}（请检查网络或代理）'
        verify_fail='校验失败：{0}（文件损坏、哈希不匹配或非 GGUF）'
        status_title='服务状态'; status_none='当前没有已部署的服务'
        stop_done='已停止服务（PID {0}）'; stop_none='没有可停止的服务'
        interface_written='接口配置已写入：{0}'; state_written='状态已写入：{0}'
        model_conflict='本地已存在 {0}，但大小与清单（{1} MB）不一致，可能来自不同源。'
        conflict_keep='使用本地文件（保留，推荐）'; conflict_download='下载清单版本（另存为 名称.catalog，不覆盖本地）'
        running_hint='服务运行中；关闭本窗口即停止本服务'
        status_running='状态：运行中'; status_stopped='状态：已停止（进程不在）'
        multi_title='多显卡'; multi_found='检测到 {0} 张显卡'; multi_single='建议使用单卡（单卡显存足够，避免跨卡开销）'
        multi_combine='建议多卡联合（单卡不足，总显存够）'; multi_split='分配比例'; multi_exclude='已排除（核显或带宽不足）'
        summary_title='部署方案确认'; execute_now='执行部署（启动服务）'; dry_run_only='仅查看命令，不执行'
        starting='正在启动服务...'; waiting_ready='等待服务就绪（最多 {0} 秒；GET /health）...'; not_ready='服务在 {0} 秒内未就绪，已停止'
        wait_exited='服务进程在就绪前退出'; log_tail='日志末尾：'
        api_ok='API 验证通过，回复'; api_fail='API 验证失败'; server_missing='找不到 llama-server.exe'
        model_missing='找不到模型文件'; toolchain_title='编译工具检查'
        toolchain_missing='缺少编译工具：{0}（走编译路径时必需）'
        toolchain_hint='有网可安装；无网需从其他机器拷贝，或改用预编译包'
        done='部署完成'; failed='部署失败'; step_vendor='第 1/2 步：厂商'; step_model='第 2/2 步：型号'
        cannot_fit='[装不下]'; tight='[偏紧]'; ok='[可部署]'
        port_busy='端口 {0} 已被占用（请先停止已有服务或用 -Stop 停止本工具服务）'; plan_not_feasible='当前方案超出静态预算，不可直接执行，请调整方案或按 b 返回'
        runtime_missing_warn='未找到本机 llama-server 运行时；DryRun 仅预览命令，正式部署前请准备运行时'
    }
    'en' = @{
        title='Local LLM Deployment Tool'; lang_title='Choose language'; press_enter='Press Enter to continue'; input_prompt='Input'
        invalid='Invalid input'; back='Back'; quit='Quit'; cancelled='Cancelled'
        install_mode='Install mode'; mode_offline='Offline (local folder only)'; mode_online='Online (official list, needs network)'
        model_title='Select model'; model_path='Model folder'; model_none='No model file found'
        plan_title='Deployment plan'; plan_gpu='GPU'; plan_vram='Usable VRAM'; plan_model_size='Model size'
        plan_ratio='Model/VRAM ratio'; plan_offload='Offload'; offload_full='Full offload (all layers in VRAM)'
        offload_partial='Partial offload (some layers in VRAM)'; offload_cpu='CPU only (VRAM insufficient)'
        plan_ctx='Context length'; plan_kv='KV cache type'; plan_reason='Reason'
        plan_confirm='Press Enter to accept'; plan_cannot='VRAM insufficient for this model'; plan_cannot_hint='Pick a smaller model or add VRAM'
        custom_title='Custom plan'; custom_kv='Change KV cache type'; custom_ctx='Change context length'
        custom_offload='Change offload mode'; custom_done='Done, back to confirm'; custom_hint='Enter new value'
        model_missing_hint='Model not found locally; in online mode download it first to: {0}'
        deployed='[deployed]'; toolchain_skip='Prebuilt binary in use, toolchain check skipped: {0}'; custom_select='Select'
        offline_package='Offline package (a dir with runtime/ and models/)'; offline_package_prompt='Package directory'
        runtime_title='Prepare inference runtime'; runtime_found='Runtime found: {0}'
        runtime_engine='  Engine: llama.cpp {0} (Windows x64, CUDA 12.4)'; runtime_source='  Source: {0}'; runtime_dir='  Target: {0}'
        runtime_files='  Files: {0} archives, ~{1} MB total (SHA-256 verified)'; runtime_pkg='  [{0}/{1}] Downloading {2} ({3} MB)'
        download_progress='Downloading {0} ...'; download_done='Downloaded and verified: {0}'; download_fail='Download failed: {0} (check network/proxy)'
        verify_fail='Verify failed: {0} (corrupt, hash mismatch, or not GGUF)'
        status_title='Service status'; status_none='No deployed service'
        stop_done='Stopped service (PID {0})'; stop_none='No service to stop'
        interface_written='Interface written: {0}'; state_written='State written: {0}'
        model_conflict='Local {0} exists but its size differs from the catalog ({1} MB); it may be from a different source.'
        conflict_keep='Keep the local file (recommended)'; conflict_download='Download the catalog version (save as name.catalog, do not overwrite local)'
        running_hint='Service is running; close this window to stop this service'
        status_running='State: running'; status_stopped='State: stopped (process gone)'
        multi_title='Multiple GPUs'; multi_found='{0} GPU(s) detected'; multi_single='Single GPU recommended'
        multi_combine='Multi-GPU recommended'; multi_split='Split ratio'; multi_exclude='Excluded (integrated/low bandwidth)'
        summary_title='Confirm deployment plan'; execute_now='Execute (start the service)'; dry_run_only='Show command only'
        starting='Starting service...'; waiting_ready='Waiting for service (up to {0} s; GET /health)...'; not_ready='Service did not become ready within {0} s, stopped'
        wait_exited='Service process exited before it was ready'; log_tail='Log tail:'
        api_ok='API check passed'; api_fail='API check failed'; server_missing='llama-server.exe not found'
        model_missing='Model file not found'; toolchain_title='Build toolchain'
        toolchain_missing='Missing build tools: {0} (required for compile path)'
        toolchain_hint='Install online, or copy from another machine, or use prebuilt binaries'
        done='Deployment complete'; failed='Deployment failed'; step_vendor='Step 1/2: vendor'; step_model='Step 2/2: model'
        cannot_fit='[cannot fit]'; tight='[tight]'; ok='[ok]'
        port_busy='Port {0} is already in use (stop the existing service first, e.g. -Stop)'; plan_not_feasible='Current plan exceeds static budget and cannot run; adjust plan or press b to go back'
        runtime_missing_warn='llama-server runtime not found locally; DryRun previews the command only'
    }
}
function T { param($k, $a1) $s = $script:Str[$script:Lang]; $v = $s[$k]; if ($a1) { $v -f $a1 } else { $v } }

# ============ Shared helpers ============
function Write-JsonNoBom([string]$Path, $Obj) {
    # Escape non-ASCII characters to \uXXXX so files are pure ASCII and read safely under any ANSI code page.
    $json = $Obj | ConvertTo-Json -Depth 8
    $json = [System.Text.RegularExpressions.Regex]::Replace($json, '[^\x00-\x7F]', {
        param($m)
        $code = [int][char]$m.Value[0]
        ('\u{0:x4}' -f $code)
    })
    $parent = Split-Path -Parent $Path
    if ($parent) { [System.IO.Directory]::CreateDirectory($parent) | Out-Null }
    $tmp = "$Path.tmp.$PID"
    [System.IO.File]::WriteAllText($tmp, ($json + "`n"), (New-Object System.Text.UTF8Encoding($false)))
    Move-Item -LiteralPath $tmp -Destination $Path -Force
}

function Get-LlmtoolExe {
    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
    $candidates = @(
        (Join-Path $Root ("bin\llm-tool-windows-{0}.exe" -f $arch)),
        (Join-Path $Root 'bin\llm-tool-windows-amd64.exe'),
        (Join-Path $Root 'bin\llm-tool.exe')
    )
    foreach ($p in $candidates) {
        if (Test-Path -LiteralPath $p -PathType Leaf) { return $p }
    }
    # Source checkout without prebuilt binaries: build once from the project tools script.
    if (-not $script:LlmtoolBuildTried) {
        $script:LlmtoolBuildTried = $true
        $buildScript = Join-Path $ProjectRoot 'tools\build_llmtool.ps1'
        if (Test-Path -LiteralPath $buildScript -PathType Leaf) {
            $buildArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $buildScript)
            if ($NonInteractive -or $DryRun) { $buildArgs += '-NonInteractive' }
            $prevEap = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            try {
                & powershell @buildArgs 2>&1 | Out-Host
            } finally {
                $ErrorActionPreference = $prevEap
            }
            foreach ($p in $candidates) {
                if (Test-Path -LiteralPath $p -PathType Leaf) { return $p }
            }
        }
    }
    return $null
}

function Read-JsonFile([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return $null }
    try { return (Get-Content -LiteralPath $Path -Raw -Encoding UTF8 | ConvertFrom-Json) } catch { return $null }
}

function Read-Prompt([string]$Prompt) {
    # Print non-ASCII prompts via Write-Host and keep Read-Host prompt empty:
    # avoids PSReadLine cursor/line miscalculation on PowerShell 5.1 under chcp 65001.
    if ($Prompt) { Write-Host ($Prompt.TrimEnd() + ': ') -NoNewline }
    return (Read-Host)
}

function Test-PortBusy([int]$Port) {
    if ($Port -le 0) { return $false }
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $iar = $client.BeginConnect('127.0.0.1', $Port, $null, $null)
        if (-not $iar.AsyncWaitHandle.WaitOne(600, $false)) { return $false }
        $client.EndConnect($iar)
        return $true
    } catch { return $false } finally { $client.Close() }
}

# ============ Environment detection ============
function Get-NvidiaInfo {
    if (-not (Get-Command nvidia-smi -ErrorAction SilentlyContinue)) { return $null }
    $r = [ordered]@{ Available = $true; GPUs = @(); CudaVersion = $null }
    try {
        foreach ($row in (& nvidia-smi --query-gpu=index,name,memory.total,driver_version --format=csv,noheader,nounits 2>$null)) {
            $p = $row.Split(',')
            if ($p.Count -ge 4) {
                $r.GPUs += [ordered]@{ Name = $p[1].Trim(); VRAM_MB = [int]$p[2].Trim(); Driver = $p[3].Trim() }
            }
        }
        foreach ($line in (& nvidia-smi 2>$null)) {
            if ($line -match 'CUDA(?:\s+UMD)?\s+Version:\s*([\d.]+)') { $r.CudaVersion = $Matches[1]; break }
        }
        $r.Nvlink = 'unknown'
        $nvout = & nvidia-smi nvlink -s 2>$null
        if ($LASTEXITCODE -eq 0 -and $nvout) {
            $r.Nvlink = if ("$nvout" -match 'does not have or support') { 'not supported' } else { 'detected' }
        }
    } catch { $r.Available = $false }
    $r
}

function Get-VulkanInfo {
    $vi = Get-Command vulkaninfo -ErrorAction SilentlyContinue
    if (-not $vi) { return [ordered]@{ Available = $false; Devices = @() } }
    try {
        $devices = @()
        foreach ($line in (& vulkaninfo --summary 2>$null)) {
            if ($line -match 'deviceName\s*=\s*(.+)') { $devices += $Matches[1].Trim() }
        }
        return [ordered]@{ Available = $devices.Count -gt 0; Devices = $devices }
    } catch {
        return [ordered]@{ Available = $false; Devices = @() }
    }
}

function Get-EnvInfo {
    $info = [ordered]@{}
    try { $os = Get-CimInstance Win32_OperatingSystem -ErrorAction Stop; $info.OSName = $os.Caption } catch { $info.OSName = [System.Environment]::OSVersion.VersionString }
    $info.OSArch = switch ($env:PROCESSOR_ARCHITECTURE) { 'AMD64' {'x86_64'} 'ARM64' {'arm64'} default { $env:PROCESSOR_ARCHITECTURE } }
    $physBytes = 0
    try { $physBytes = [WinMemProbeYlb]::TotalPhys() } catch { $physBytes = 0 }
    $info.TotalMemGB = if ($physBytes -gt 0) { [math]::Round($physBytes / 1GB, 1) } else { 0 }
    try { $c = Get-CimInstance Win32_Processor -ErrorAction Stop | Select-Object -First 1; $info.CPU = $c.Name.Trim(); $info.Cores = $c.NumberOfCores; $info.LogicalCores = $c.NumberOfLogicalProcessors } catch { $info.CPU = $env:PROCESSOR_IDENTIFIER; $info.Cores = $env:NUMBER_OF_PROCESSORS; $info.LogicalCores = $env:NUMBER_OF_PROCESSORS }
    try { $d = [System.IO.DriveInfo]::new($env:SystemDrive); $info.DiskFreeGB = [math]::Round($d.AvailableFreeSpace/1GB,1); $info.DiskTotalGB = [math]::Round($d.TotalSize/1GB,1) } catch { $info.DiskFreeGB = 0; $info.DiskTotalGB = 0 }
    $nv = Get-NvidiaInfo
    $gpus = @()
    if ($nv -and $nv.Available -and $nv.GPUs.Count -gt 0) {
        foreach ($g in $nv.GPUs) { $gpus += [ordered]@{ Name=$g.Name; VRAM_MB=$g.VRAM_MB; Driver=$g.Driver; Backend='CUDA'; IsIntegrated=$false } }
    } else {
        try {
            foreach ($g in (Get-CimInstance Win32_VideoController -ErrorAction Stop)) {
                $gpus += [ordered]@{ Name=$g.Name; VRAM_MB=[int]($g.AdapterRAM/1MB); Driver=$g.DriverVersion; Backend='Unknown'; IsIntegrated=($g.Name -match 'Intel|UHD|HD Graphics|Iris') }
            }
        } catch { }
    }
    $info.GPUs = $gpus
    $info.Nvidia = $nv
    $info.Nvlink = if ($nv -and $nv.Available) { $nv.Nvlink } else { 'unknown' }
    $info.Vulkan = Get-VulkanInfo
    $info.Tools = [ordered]@{
        gcc = (Get-Command gcc -ErrorAction SilentlyContinue) -ne $null
        gxx = (Get-Command g++ -ErrorAction SilentlyContinue) -ne $null
        cmake = (Get-Command cmake -ErrorAction SilentlyContinue) -ne $null
        make = (Get-Command make -ErrorAction SilentlyContinue) -ne $null
    }
    $info
}

function Show-Env {
    param($E)
    Write-Host ''
    Write-Host '=== Environment ===' -ForegroundColor Cyan
    Write-Host ("  OS     : {0} ({1})" -f $E.OSName, $E.OSArch)
    Write-Host ("  CPU    : {0}  {1}C/{2}T" -f $E.CPU, $E.Cores, $E.LogicalCores)
    Write-Host ("  Memory : {0} GB" -f $E.TotalMemGB)
    Write-Host ("  Disk   : {0} GB free / {1} GB" -f $E.DiskFreeGB, $E.DiskTotalGB)
    Write-Host '  GPU:'
    if ($E.GPUs.Count -eq 0) { Write-Host '    (none)' -ForegroundColor Yellow }
    $i = 0
    foreach ($g in $E.GPUs) {
        $tag = if ($g.IsIntegrated) { 'integrated' } else { $g.Backend }
        Write-Host ("    [{0}] {1}  {2} MB  driver={3}  ({4})" -f $i, $g.Name, $g.VRAM_MB, $g.Driver, $tag)
        $i++
    }
    if ($E.Nvidia -and $E.Nvidia.Available) {
        Write-Host ("  CUDA   : {0}" -f $E.Nvidia.CudaVersion)
        Write-Host ("  NVLink : {0}" -f $E.Nvlink)
    }
    Write-Host ("  Vulkan : {0}" -f $(if ($E.Vulkan.Available) { ($E.Vulkan.Devices -join ', ') } else { 'not available' }))
    Write-Host '  Build tools:'
    foreach ($k in @('gcc','gxx','cmake','make')) {
        $ok = $E.Tools[$k]
        Write-Host ("    {0} {1,-6}" -f $(if ($ok) {'OK  '} else {'MISS'}), $k)
    }
    Write-Host ''
}

# ============ Models via Go llm-tool models ============
function Get-Budget([int]$vram) {
    $r = [math]::Max([int]($vram * 0.12), 512)
    $b = $vram - $r
    if ($b -lt 1024) { $b = [int]($vram * 0.85) }
    $b
}

function Get-TensorSplit($gpus) {
    $v = @($gpus | ForEach-Object { [int]$_.VRAM_MB })
    $min = ($v | Measure-Object -Minimum).Minimum
    if ($min -le 0) { $min = 1 }
    $ratio = @($v | ForEach-Object { [math]::Max(1, [int][math]::Round($_ / $min)) })
    ($ratio -join ',')
}

function Read-ModelTSV([string[]]$lines, [string]$SourceLabel) {
    $out = New-Object System.Collections.ArrayList
    foreach ($line in $lines) {
        if ([string]::IsNullOrWhiteSpace($line)) { continue }
        $p = $line.Split([char]9)
        if ($p.Count -lt 8) { continue }
        $sizeMB = 0
        [void][int]::TryParse($p[1], [ref]$sizeMB)
        [void]$out.Add([ordered]@{
            Name = $p[0]; SizeMB = $sizeMB; Quant = $p[2]; Param = $p[3];
            Vendor = $p[4]; File = $p[5]; Repo = $p[6]; Source = $SourceLabel; Path = $p[7]
        })
    }
    return ,$out.ToArray()
}

function Find-Models([string]$dir) {
    $tool = Get-LlmtoolExe
    if (-not $tool) { return @() }
    $lines = & $tool models --dir $dir 2>$null
    return @(Read-ModelTSV $lines 'local')
}

function Read-ModelCatalog {
    $tool = Get-LlmtoolExe
    if (-not $tool -or -not (Test-Path -LiteralPath $CatalogModels)) { return @() }
    $lines = & $tool models --catalog $CatalogModels 2>$null
    return @(Read-ModelTSV $lines 'online')
}

function Edit-Plan($currentPlan, [string]$modelPath, [int]$vramMB) {
    $kvVal = [string]$currentPlan.Kv
    $ctxVal = [int]$currentPlan.Ctx
    $offVal = [string]$currentPlan.Offload
    while ($true) {
        Write-Host ''
        Write-Host ('=== {0} ===' -f (T 'custom_title')) -ForegroundColor Cyan
        Write-Host ('  {0}: {1}' -f (T 'plan_kv'), $kvVal)
        Write-Host ('  {0}: {1}' -f (T 'plan_ctx'), $ctxVal)
        Write-Host ('  {0}: {1}' -f (T 'plan_offload'), $offVal)
        Write-Host ('  1. {0}' -f (T 'custom_kv'))
        Write-Host ('  2. {0}' -f (T 'custom_ctx'))
        Write-Host ('  3. {0}' -f (T 'custom_offload'))
        Write-Host ('  b. {0}' -f (T 'custom_done'))
        $c = Ask @('1','2','3')
        if ($c -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
        if ($c -eq 'back') {
            $np = Get-Plan -ModelPath $modelPath -VramMB $vramMB -Ctx $ctxVal -Kv $kvVal -Offload $offVal
            if ($np) { return $np }
            return $currentPlan
        }
        switch ($c) {
            '1' {
                Write-Host '    1. F16   2. Q8_0   3. Q4_0'
                $k = Ask @('1','2','3')
                if ($k -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
                if ($k -eq '1') { $kvVal = 'F16' } elseif ($k -eq '2') { $kvVal = 'Q8_0' } elseif ($k -eq '3') { $kvVal = 'Q4_0' }
            }
            '2' {
                Write-Host '    1. 8K   2. 16K   3. 32K   4. 64K   5. 128K   6. 自定义'
                $x = Ask @('1','2','3','4','5','6')
                if ($x -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
                switch ($x) {
                    '1' {$ctxVal=8192} '2' {$ctxVal=16384} '3' {$ctxVal=32768}
                    '4' {$ctxVal=65536} '5' {$ctxVal=131072}
                    '6' {
                        $v = Read-Prompt '    tokens'
                        if ($null -ne $v -and $v.Trim() -match '^\d+$') { $ctxVal = [int]$v.Trim() }
                    }
                }
            }
            '3' {
                Write-Host '    1. full   2. partial   3. cpu'
                $o = Ask @('1','2','3')
                if ($o -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
                switch ($o) { '1' {$offVal='full'} '2' {$offVal='partial'} '3' {$offVal='cpu'} }
            }
        }
        # Recompute immediately through Go llm-tool plan so displayed VRAM/KV match new parameters.
        $np = Get-Plan -ModelPath $modelPath -VramMB $vramMB -Ctx $ctxVal -Kv $kvVal -Offload $offVal
        if ($np) {
            $ctxVal = [int]$np.Ctx
            $kvVal = [string]$np.Kv
            $offVal = [string]$np.Offload
        } else {
            Write-Host ('  ' + (T 'invalid')) -ForegroundColor Yellow
        }
    }
}

# ============ Go plan ============
function Get-Plan([string]$ModelPath, [int]$VramMB, [int]$Ctx = 0, [string]$Kv = '', [string]$Offload = '') {
    $tool = Get-LlmtoolExe
    if (-not $tool) { Write-Host 'llm-tool binary not found in deploy/bin' -ForegroundColor Red; return $null }
    $argsList = @('plan', '--model', $ModelPath, '--vram', "$VramMB")
    if ($Ctx -gt 0) { $argsList += @('--ctx', "$Ctx") }
    if ($Kv) { $argsList += @('--kv', $Kv) }
    if ($Offload) { $argsList += @('--offload', $Offload) }
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $out = & $tool @argsList 2>&1
    $rc = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    if ($rc -eq 0 -and $out) {
        try { return (($out | Out-String) | ConvertFrom-Json) } catch { return $null }
    }
    Write-Host ("  plan error: " + ($out | Out-String).Trim()) -ForegroundColor Yellow
    return $null
}

# ============ Interactive prompts ============
function Ask([string[]]$valid) {
    while ($true) {
        $in = Read-Prompt (T 'input_prompt')
        if ($null -eq $in) { return 'quit' }
        if ($in -eq 'q') { return 'quit' }
        if ($in -eq 'b') { return 'back' }
        if ($valid -contains $in) { return $in }
        Write-Host ('  ' + (T 'invalid')) -ForegroundColor Yellow
    }
}

function Select-Language {
    Write-Host ''
    Write-Host '=== 选择语言 / Select language ===' -ForegroundColor Cyan
    Write-Host ''
    Write-Host '  1. 简体中文'
    Write-Host '  2. English'
    $c = Ask @('1','2')
    if ($c -eq 'quit') { exit 0 }
    if ($c -eq 'back') { $c = '1' }
    $script:Lang = if ($c -eq '1') { 'zh-CN' } else { 'en' }
}

function Select-Vendor($items) {
    # Case-insensitive unique sort matches Go's deterministic vendor ordering.
    $vendors = @($items | ForEach-Object { $_.Vendor } | Sort-Object -Unique { $_.ToLowerInvariant() })
    Write-Host ''
    Write-Host ('=== {0} ===' -f (T 'model_title')) -ForegroundColor Cyan
    Write-Host ('  ' + (T 'step_vendor'))
    for ($i=0; $i -lt $vendors.Count; $i++) {
        $n = @($items | Where-Object { $_.Vendor -eq $vendors[$i] }).Count
        Write-Host ('  {0,2}. {1,-16} ({2} models)' -f ($i+1), $vendors[$i], $n)
    }
    Write-Host ('  b. {0}' -f (T 'back'))
    Write-Host ('  q. {0}' -f (T 'quit'))
    $nums = 1..$vendors.Count | ForEach-Object { "$_" }
    $c = Ask $nums
    if ($c -in @('quit','back')) { return $c }
    $vendors[[int]$c - 1]
}

function Select-ModelInVendor($items, $vendor, [int]$vramMB = 0) {
    $sub = @($items | Where-Object { $_.Vendor -eq $vendor })
    Write-Host ''
    Write-Host ('  ' + (T 'step_model')) -ForegroundColor Cyan
    for ($i=0; $i -lt $sub.Count; $i++) {
        $m = $sub[$i]
        $isFull = $false
        if ($m.Path -and $vramMB -gt 0 -and (Test-Path -LiteralPath $m.Path)) {
            $mp = Get-Plan -ModelPath $m.Path -VramMB $vramMB
            $isFull = ($mp -and $mp.Offload -eq 'full')
        } elseif (-not $m.Path -and $vramMB -gt 0) {
            # Online candidate before download: conservative size cap heuristic.
            $budget = $vramMB - [math]::Max([int][math]::Ceiling($vramMB * 0.18), 1536)
            $sizeCap = [int](($budget - 768) * 0.6)
            $isFull = ([int]$m.SizeMB -le $sizeCap)
        }
        $tag = if ($isFull) { $(if ($script:Lang -eq 'en') { 'full-GPU ready' } else { '全量可装（推荐）' }) } else { $(if ($script:Lang -eq 'en') { 'partial offload - not recommended' } else { '部分卸载·不推荐（须YES）' }) }
        $color = if ($isFull) { 'Green' } else { 'Yellow' }
        $dep = ''
        if ($m.Path -or (Test-Path -LiteralPath (Join-Path $ProjectRoot ('models\' + $m.Name)))) { $dep = ' ' + (T 'deployed') }
        Write-Host ('  {0,2}. {1,-42} {2,7:N2} GB  {3}' -f ($i+1), $m.Name, ($m.SizeMB/1024), $m.Quant) -NoNewline
        Write-Host ('  ' + $tag + $dep) -ForegroundColor $color
    }
    Write-Host ('  b. {0}' -f (T 'back'))
    Write-Host ('  q. {0}' -f (T 'quit'))
    $nums = 1..$sub.Count | ForEach-Object { "$_" }
    $c = Ask $nums
    if ($c -in @('quit','back')) { return $c }
    $sub[[int]$c - 1]
}

# ============ Runtime / model preparation ============
function Read-RuntimeCatalog {
    $rows = @()
    if (-not (Test-Path -LiteralPath $CatalogRuntime)) { return $rows }
    foreach ($line in (Get-Content -LiteralPath $CatalogRuntime -Encoding UTF8)) {
        if (-not $line -or $line.StartsWith("platform$([char]9)")) { continue }
        $p = $line.Split([char]9)
        if ($p.Count -lt 6) { continue }
        $rows += [ordered]@{ Platform=$p[0]; Component=$p[1]; Url=$p[2]; Size=[long]$p[3]; Sha256=$p[4]; Dest=$p[5] }
    }
    $rows
}

function Download-File {
    param([string]$Url, [string]$Out)
    $curl = Get-Command curl.exe -ErrorAction SilentlyContinue
    if ($curl) {
        $prev = $ProgressPreference; $ProgressPreference = 'SilentlyContinue'
        $prevEap = $ErrorActionPreference; $ErrorActionPreference = 'Continue'
        & curl.exe --progress-bar -L -C - --connect-timeout 15 --retry 2 -o $Out $Url
        $rc = $LASTEXITCODE
        $ErrorActionPreference = $prevEap
        $ProgressPreference = $prev
        if ($rc -eq 0 -and (Test-Path -LiteralPath $Out)) { return $true }
        return $false
    }
    try {
        $prev = $ProgressPreference; $ProgressPreference = 'SilentlyContinue'
        Invoke-WebRequest -Uri $Url -OutFile $Out -UseBasicParsing -TimeoutSec 60
        $ProgressPreference = $prev
        return (Test-Path -LiteralPath $Out)
    } catch { return $false }
}

function Test-GgufFile {
    param([string]$Path, [long]$ExpectMB = 0)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return $false }
    try {
        $fs = [System.IO.File]::OpenRead($Path)
        $buf = New-Object byte[] 4
        $null = $fs.Read($buf, 0, 4)
        $fs.Close()
        if ([System.Text.Encoding]::ASCII.GetString($buf) -ne 'GGUF') { return $false }
    } catch { return $false }
    if ($ExpectMB -gt 0) {
        $mb = [double]((Get-Item -LiteralPath $Path).Length) / 1MB
        if ([math]::Abs($mb - $ExpectMB) -gt [math]::Max(2, $ExpectMB * 0.02)) { return $false }
    }
    return $true
}

function Find-LocalRuntime([string]$OfflineDir) {
    $cands = New-Object System.Collections.ArrayList
    if ($OfflineDir -and (Test-Path -LiteralPath $OfflineDir)) {
        [void]$cands.Add((Join-Path $OfflineDir 'runtime\bundled\llama-server.exe'))
        [void]$cands.Add((Join-Path $OfflineDir 'runtime\llama-server.exe'))
        [void]$cands.Add((Join-Path $OfflineDir 'llama-server.exe'))
        $subDirs = @((Join-Path $OfflineDir 'runtime'), (Join-Path $OfflineDir 'cache')) | Where-Object { Test-Path -LiteralPath $_ }
        if ($subDirs.Count -gt 0) {
            $found = @(Get-ChildItem -LiteralPath $subDirs -Recurse -Depth 3 -Filter 'llama-server.exe' -File -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName })
            foreach ($f in $found) { [void]$cands.Add($f) }
        }
    }
    foreach ($base in @($ProjectRoot, $Root)) {
        [void]$cands.Add((Join-Path $base 'runtime\bundled\llama-server.exe'))
        [void]$cands.Add((Join-Path $base 'runtime\windows-x64-cuda\llama-server.exe'))
        [void]$cands.Add((Join-Path $base 'runtime\windows-x64-vulkan\llama-server.exe'))
        [void]$cands.Add((Join-Path $base 'runtime\windows-x64-cpu\llama-server.exe'))
    }
    foreach ($cacheDir in @(Get-ChildItem -LiteralPath (Join-Path $ProjectRoot 'cache') -Directory -Filter 'llama-*' -ErrorAction SilentlyContinue)) {
        [void]$cands.Add((Join-Path $cacheDir.FullName 'llama-server.exe'))
    }
    foreach ($c in $cands) {
        if ($c -and (Test-Path -LiteralPath $c -PathType Leaf)) { return $c }
    }
    return $null
}

function Ensure-Runtime {
    param([string]$OfflineDir = '', [bool]$AllowDownload = $false)
    $local = Find-LocalRuntime $OfflineDir
    if ($local) { return $local }
    if (-not $AllowDownload -or $OfflineDir) { return $null }

    $rows = @(Read-RuntimeCatalog)
    $llama = $rows | Where-Object { $_.Platform -eq 'windows-x64-cuda' -and $_.Component -eq 'llama' } | Select-Object -First 1
    if (-not $llama) { return $null }
    $cuda = $rows | Where-Object { $_.Component -eq 'cudart' -and $_.Platform -eq 'windows-x64-cuda' } | Select-Object -First 1
    $dest = Join-Path $Root $llama.Dest
    $tag = ([uri]$llama.Url).AbsolutePath -replace '.*/releases/download/([^/]+)/.*$', '$1'
    $pkgCount = 1; if ($cuda) { $pkgCount = 2 }
    $mb1 = [math]::Round([double]$llama.Size / 1MB)
    $totalMB = [math]::Round(([double]$llama.Size + $(if ($cuda) { [double]$cuda.Size } else { 0 })) / 1MB)
    Write-Host ''
    Write-Host ('=== {0} ===' -f (T 'runtime_title')) -ForegroundColor Cyan
    Write-Host (T 'runtime_engine' $tag)
    Write-Host (T 'runtime_source' "https://github.com/ggml-org/llama.cpp/releases/tag/$tag")
    Write-Host (T 'runtime_dir' $dest)
    Write-Host (T 'runtime_files' @($pkgCount, $totalMB))
    [System.IO.Directory]::CreateDirectory($dest) | Out-Null
    # Fixed .part path next to the target enables cross-process resume via curl -C -.
    # Keep .part on incomplete download; delete only after successful extract or failed integrity check.
    $zip = Join-Path $dest ((Split-Path -Leaf $llama.Url) + '.part')
    Write-Host (T 'runtime_pkg' @(1, $pkgCount, (Split-Path -Leaf $llama.Url), $mb1)) -ForegroundColor Cyan
    if (-not (Download-File $llama.Url $zip)) {
        Write-Host ('  ' + (T 'download_fail' $llama.Url)) -ForegroundColor Yellow
        return $null
    }
    try {
        if ($llama.Size -gt 0 -and ([long]((Get-Item -LiteralPath $zip).Length) - $llama.Size) -ne 0) { throw 'size mismatch' }
        if ($llama.Sha256 -and (Get-FileHash -LiteralPath $zip -Algorithm SHA256).Hash -ne $llama.Sha256) { throw 'sha256 mismatch' }
        Expand-Archive -LiteralPath $zip -DestinationPath $dest -Force -ErrorAction Stop
        Remove-Item -LiteralPath $zip -Force -ErrorAction SilentlyContinue
    } catch {
        Write-Host ('  ' + (T 'verify_fail' $zip) + ' ' + $_.Exception.Message) -ForegroundColor Yellow
        Remove-Item -LiteralPath $zip -Force -ErrorAction SilentlyContinue
        return $null
    }

    if ($cuda) {
        $zip2 = Join-Path $dest ((Split-Path -Leaf $cuda.Url) + '.part')
        Write-Host (T 'runtime_pkg' @(2, $pkgCount, (Split-Path -Leaf $cuda.Url), [math]::Round([double]$cuda.Size / 1MB))) -ForegroundColor Cyan
        if (Download-File $cuda.Url $zip2) {
            $ok = $true
            try {
                if ($cuda.Size -gt 0 -and ([long]((Get-Item -LiteralPath $zip2).Length) - $cuda.Size) -ne 0) { $ok = $false }
                if ($ok -and $cuda.Sha256 -and (Get-FileHash -LiteralPath $zip2 -Algorithm SHA256).Hash -ne $cuda.Sha256) { $ok = $false }
                if ($ok) { Expand-Archive -LiteralPath $zip2 -DestinationPath $dest -Force -ErrorAction Stop }
            } catch { $ok = $false }
            Remove-Item -LiteralPath $zip2 -Force -ErrorAction SilentlyContinue
            if (-not $ok) { Write-Host ('  ' + (T 'verify_fail' $zip2)) -ForegroundColor Yellow }
        } else {
            Write-Host ('  ' + (T 'download_fail' $cuda.Url)) -ForegroundColor Yellow
        }
    }
    $exe = Find-LocalRuntime ''
    if (-not $exe) { $exe = (Get-ChildItem -LiteralPath $dest -Recurse -Filter 'llama-server.exe' -File -ErrorAction SilentlyContinue | Select-Object -First 1).FullName }
    return $exe
}

function Ensure-Model {
    param([string]$Name, [string]$File, [string]$Repo, [int]$SizeMB, [string]$ModelsDir, [string]$InteractiveDir = '')
    [System.IO.Directory]::CreateDirectory($ModelsDir) | Out-Null
    $local = Join-Path $ModelsDir $Name
    if (Test-GgufFile $local $SizeMB) { return $local }

    # Local GGUF is valid but size differs: possible different source, never overwrite.
    if (Test-GgufFile $local 0) {
        if (-not $Repo) { return $local }
        Write-Host ('  ' + (T 'model_conflict' $Name, $SizeMB)) -ForegroundColor Yellow
        Write-Host ('  1. ' + (T 'conflict_keep'))
        Write-Host ('  2. ' + (T 'conflict_download'))
        Write-Host ('  b. ' + (T 'back'))
        $c = Ask @('1','2')
        if ($c -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
        if ($c -eq 'back') { return '' }
        if ($c -eq '1') { return $local }
        $alt = Join-Path $ModelsDir ($Name + '.catalog')
        if (Test-GgufFile $alt $SizeMB) { Write-Host ('  ' + (T 'download_done' $alt)) -ForegroundColor Green; return $alt }
        $urlFile = [uri]::EscapeDataString($File)
        $tmp = $alt + '.part'
        foreach ($hf in $HfHosts) {
            $url = "$hf/$Repo/resolve/main/$urlFile"
            Write-Host ('  ' + (T 'download_progress' $Name)) -ForegroundColor Cyan
            if (Download-File $url $tmp) {
                if (Test-GgufFile $tmp $SizeMB) {
                    Move-Item -LiteralPath $tmp -Destination $alt -Force
                    Write-Host ('  ' + (T 'download_done' $alt)) -ForegroundColor Green
                    return $alt
                }
                Write-Host ('  ' + (T 'verify_fail' $Name)) -ForegroundColor Yellow
                Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
            }
        }
        Write-Host ('  ' + (T 'download_fail' $Name)) -ForegroundColor Yellow
        return ''
    }

    if (-not $Repo) { Write-Host ('  ' + (T 'download_fail' 'no repo')); return '' }
    $urlFile = [uri]::EscapeDataString($File)
    $tmp = $local + '.part'
    foreach ($hf in $HfHosts) {
        $url = "$hf/$Repo/resolve/main/$urlFile"
        Write-Host ('  ' + (T 'download_progress' $Name)) -ForegroundColor Cyan
        if (Download-File $url $tmp) {
            if (Test-GgufFile $tmp $SizeMB) {
                Move-Item -LiteralPath $tmp -Destination $local -Force
                Write-Host ('  ' + (T 'download_done' $local)) -ForegroundColor Green
                return $local
            }
            Write-Host ('  ' + (T 'verify_fail' $Name)) -ForegroundColor Yellow
            Remove-Item -LiteralPath $tmp -Force -ErrorAction SilentlyContinue
        }
    }
    Write-Host ('  ' + (T 'download_fail' $Name)) -ForegroundColor Yellow
    return ''
}

function Read-ServiceState {
    return (Read-JsonFile $StateFile)
}

function Write-ServiceState {
    param([object]$State)
    Write-JsonNoBom $StateFile $State
}

function Stop-ServiceState {
    $s = Read-ServiceState
    if (-not $s) { Write-Host ('  ' + (T 'status_none')); return }
    if ($s.pid) {
        $targetPid = [int]$s.pid
        # Only stop the exact recorded PID and only if it is a llama-server process.
        $sp = Get-Process -Id $targetPid -ErrorAction SilentlyContinue
        if ($sp -and $sp.ProcessName -eq 'llama-server') {
            Stop-Process -Id $targetPid -Force -ErrorAction SilentlyContinue
            Write-Host ('  ' + (T 'stop_done' $targetPid))
        } else {
            Write-Host ('  ' + (T 'stop_none'))
        }
    }
    $s | Add-Member -NotePropertyName stopped -NotePropertyValue $true -Force
    $s | Add-Member -NotePropertyName phase -NotePropertyValue 'stopped' -Force
    Write-ServiceState $s
}

function Confirm-PartialUse([string]$Reason) {
    Write-Host ''
    if ($script:Lang -eq 'en') {
        Write-Host '  WARNING: this model cannot fit entirely in GPU VRAM.' -ForegroundColor Yellow
        Write-Host '  The overflow layers will run from system RAM on the CPU. Model loading, time-to-first-token and token generation will become noticeably slower, degrading interactive responsiveness.' -ForegroundColor Yellow
        Write-Host '  It remains an installable fallback, not a recommended interactive model.' -ForegroundColor Yellow
        Write-Host ('  Reason: ' + $Reason) -ForegroundColor Yellow
    } else {
        Write-Host '  警告：该模型无法全量放入显存。' -ForegroundColor Yellow
        Write-Host '  强行安装后，超出显存的部分会放到内存（CPU/RAM）运行，加载时间、首字延迟和持续生成速度都会明显变差，交互体验随之下降。' -ForegroundColor Yellow
        Write-Host '  它可以作为备用方案安装，但不属于全量显存推荐模型。' -ForegroundColor Yellow
        Write-Host ('  原因：' + $Reason) -ForegroundColor Yellow
    }
    if ($NonInteractive) {
        if ($AllowPartial -or $IncludeUnqualified) { return $true }
        Write-Host '  [NonInteractive] 未指定 -AllowPartial，拒绝非全量部署，不等待输入。' -ForegroundColor Yellow
        return $false
    }
    if ($IncludeUnqualified) {
        Write-Host '  [内部测试开关 -IncludeUnqualified：跳过二次确认]' -ForegroundColor DarkGray
        return $true
    }
    if ($DryRun) { return $true }
    while ($true) {
        $c = Read-Prompt $(if ($script:Lang -eq 'en') { 'Continue anyway? Type YES to continue, N or blank to cancel' } else { '仍要强行继续吗？输入 YES 继续；输入 N 或直接回车取消' })
        if ($null -eq $c) { return $false }
        $t = $c.Trim().ToUpperInvariant()
        if ($t -eq 'YES') { return $true }
        if ($t -eq 'N' -or $t -eq 'NO' -or $t -eq '') { return $false }
        Write-Host '  请输入 YES 或 N。' -ForegroundColor Yellow
    }
}

# ============ Special modes ============
if ($Verify) {
    $vs = Read-ServiceState
    $verifyBase = if ($vs -and $vs.port) { 'http://127.0.0.1:' + $vs.port } else { 'http://127.0.0.1:' + $port }
    $verifyScript = Join-Path $Root 'verify.ps1'
    if (-not (Test-Path -LiteralPath $verifyScript -PathType Leaf)) { Write-Host 'verify.ps1 not found' -ForegroundColor Red; exit 1 }
    $psExe = (Get-Process -Id $PID).Path
    $verifyArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $verifyScript, '-BaseUrl', $verifyBase)
    if ($vs -and $vs.model_path) { $verifyArgs += @('-ModelPath', [string]$vs.model_path) }
    if ($SaveBaseline) { $verifyArgs += '-SaveBaseline' }
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & $psExe @verifyArgs
    $verifyCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    exit $verifyCode
}
if ($SaveBaseline) {
    Write-Host '-SaveBaseline is only valid together with -Verify' -ForegroundColor Red
    exit 1
}
if ($UiLang) { $script:Lang = $UiLang } elseif (-not $env:LLM_DEPLOY_LANG -and -not ($NonInteractive -or $Status -or $Stop)) { Select-Language }
if ($Status) {
    $s = Read-ServiceState
    if (-not $s) { Write-Host ('  ' + (T 'status_none')) }
    else {
        Write-Host ('=== {0} ===' -f (T 'status_title')) -ForegroundColor Cyan
        Write-Host ('  model    : {0}' -f $s.model)
        Write-Host ('  port     : {0}' -f $s.port)
        Write-Host ('  pid      : {0}' -f $s.pid)
        Write-Host ('  base_url : {0}' -f $s.base_url)
        Write-Host ('  log      : {0}' -f $s.log)
        Write-Host ('  started  : {0}' -f $s.started_at)
        Write-Host ('  phase    : {0}' -f $(if ($s.phase) { $s.phase } else { 'unknown' }))
        if ($s.failed_reason) { Write-Host ('  failed   : {0}' -f $s.failed_reason) }
        $alive = $false
        try { $r = Invoke-WebRequest -Uri "http://127.0.0.1:$($s.port)/health" -UseBasicParsing -TimeoutSec 3; if ($r.StatusCode -eq 200) { $alive = $true } } catch { }
        Write-Host ('  {0}' -f $(if ($alive) { T 'status_running' } else { T 'status_stopped' }))
        if (-not $alive -and -not $s.stopped) {
            $s | Add-Member -NotePropertyName stopped -NotePropertyValue $true -Force
            Write-ServiceState $s
        }
    }
    exit 0
}
if ($Stop) { Stop-ServiceState; exit 0 }

Write-Host ''
Write-Host '========================================' -ForegroundColor Cyan
Write-Host ('  ' + (T 'title')) -ForegroundColor Cyan
Write-Host '========================================' -ForegroundColor Cyan
$envInfo = Get-EnvInfo
Show-Env $envInfo

$OfflinePackageArg = $OfflinePackage
$ContextOverrideArg = $ContextOverride

:deployFlow while ($true) {
    $mode = $null
    $OfflineDir = ''
    $script:OfflineMode = $false
    if ($NonInteractive) {
        $mode = 'offline'
        $OfflineDir = if ($OfflinePackageArg) { $OfflinePackageArg } else { $ProjectRoot }
        $script:OfflineMode = $true
    } else {
        while (-not $mode) {
            Write-Host ''
            Write-Host ('=== {0} ===' -f (T 'install_mode')) -ForegroundColor Cyan
            Write-Host ('  1. {0}' -f (T 'offline_package'))
            Write-Host ('  2. {0}' -f (T 'mode_online'))
            Write-Host ('  q. {0}' -f (T 'quit'))
            $c = Ask @('1','2')
            if ($c -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
            if ($c -eq 'back') { continue }
            $mode = if ($c -eq '1') { 'offline' } else { 'online' }
        }
        if ($mode -eq 'offline') {
            $defaultDir = if ($OfflinePackageArg) { $OfflinePackageArg } elseif (Test-Path -LiteralPath (Join-Path $ProjectRoot 'models')) { $ProjectRoot } else { '' }
            $OfflineDir = ''
            while (-not $OfflineDir) {
                if ($defaultDir) {
                    $promptText = '  {0} [default: {1}] (b={2}, q={3})' -f (T 'offline_package_prompt'), $defaultDir, (T 'back'), (T 'quit')
                } else {
                    $promptText = '  {0} (b={1}, q={2})' -f (T 'offline_package_prompt'), (T 'back'), (T 'quit')
                }
                $inDir = Read-Prompt $promptText
                if ($null -eq $inDir) { Write-Host ('  ' + (T 'cancelled')); exit 0 }
                $inDir = $inDir.Trim()
                if ($inDir -eq 'q') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
                if ($inDir -eq 'b') { $OfflineDir = ''; break }
                if ($inDir -eq '') {
                    if ($defaultDir) { $inDir = $defaultDir } else { $OfflineDir = ''; break }
                }
                if (Test-Path -LiteralPath $inDir) { $OfflineDir = $inDir; break }
                Write-Host ('  ' + (T 'model_none')) -ForegroundColor Yellow
            }
            if (-not $OfflineDir) { continue deployFlow }
        }
    }

    if ($mode -eq 'offline' -and (-not $OfflineDir -or -not (Test-Path -LiteralPath $OfflineDir))) {
        Write-Host ('  ' + (T 'model_none')) -ForegroundColor Red
        if ($NonInteractive) { exit 1 }
        continue deployFlow
    }
    $items = if ($mode -eq 'offline') {
        $dir = Join-Path $OfflineDir 'models'
        if (-not (Test-Path -LiteralPath $dir)) { $dir = $OfflineDir }
        Write-Host ("  {0}: {1}" -f (T 'model_path'), $dir)
        @(Find-Models $dir)
    } else { @(Read-ModelCatalog) }

    if ($items.Count -eq 0) {
        if (-not (Get-LlmtoolExe)) {
            Write-Host '  缺少 llm-tool 组件且未能自动构建（需先准备 Go 工具链），无法读取模型列表' -ForegroundColor Red
        } else {
            Write-Host ('  ' + (T 'model_none')) -ForegroundColor Yellow
        }
        if ($NonInteractive) { exit 1 }
        continue deployFlow
    }

    $gpus = @($envInfo.GPUs | Where-Object { -not $_.IsIntegrated })
    if ($gpus.Count -eq 0) { $gpus = @($envInfo.GPUs) }
    $useSplit = $false
    $tensorSplit = $null
    if ($gpus.Count -gt 1 -and -not $NonInteractive) {
        Write-Host ''
        Write-Host ('=== {0} ===' -f (T 'multi_title')) -ForegroundColor Cyan
        Write-Host ('  ' + (T 'multi_found' $gpus.Count))
        for ($i = 0; $i -lt $gpus.Count; $i++) {
            Write-Host ('    [{0}] {1}  {2} MB' -f $i, $gpus[$i].Name, $gpus[$i].VRAM_MB)
        }
        Write-Host ('  1. {0}' -f (T 'multi_single'))
        Write-Host ('  2. {0}' -f (T 'multi_combine'))
        Write-Host ('  b. {0}' -f (T 'back'))
        Write-Host ('  q. {0}' -f (T 'quit'))
        $mc = Ask @('1','2')
        if ($mc -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
        if ($mc -eq 'back') { continue deployFlow }
        if ($mc -eq '2') { $useSplit = $true }
    }
    if ($gpus.Count -eq 0) {
        $gpus = @([ordered]@{ Name = 'CPU'; VRAM_MB = 0; Driver = ''; Backend = 'Unknown'; IsIntegrated = $false })
    }
    $gpu = $gpus[0]
    $budget = if ($useSplit) { ($gpus | ForEach-Object { Get-Budget $_.VRAM_MB } | Measure-Object -Sum).Sum } else { Get-Budget $gpu.VRAM_MB }
    if ($useSplit) { $tensorSplit = Get-TensorSplit $gpus }
    $planVram = if ($useSplit) { [int](($gpus | Measure-Object -Property VRAM_MB -Sum).Sum) } else { [int]$gpu.VRAM_MB }

    $model = $null
    if ($NonInteractive) {
        if ($ModelName) {
            $model = @($items | Where-Object { $_.Name -eq $ModelName -or $_.File -eq $ModelName -or $_.Name -like ('*' + $ModelName + '*') } | Select-Object -First 1)[0]
        } elseif ($items.Count -eq 1) {
            $model = $items[0]
        } else {
            foreach ($cand in $items) {
                if ($cand.Path -and $planVram -gt 0) {
                    $mp = Get-Plan -ModelPath $cand.Path -VramMB $planVram
                    if ($mp -and $mp.Offload -eq 'full') { $model = $cand; break }
                }
            }
            if (-not $model) { $model = $items[0] }
        }
        if (-not $model) { Write-Host ('  Model not found for -ModelName: ' + $ModelName) -ForegroundColor Red; exit 1 }
        Write-Host ('  [NonInteractive] selected model: ' + $model.Name)
    } else {
        while (-not $model) {
            $vendor = Select-Vendor $items
            if ($vendor -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
            if ($vendor -eq 'back') { continue deployFlow }
            $model = Select-ModelInVendor $items $vendor $planVram
            if ($model -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
            if ($model -eq 'back') { $model = $null }
        }
    }

    $partialConfirmed = $false
    if ($mode -eq 'online') {
        $filterVram = if ($useSplit) { [int](($gpus | ForEach-Object { $_.VRAM_MB } | Measure-Object -Sum).Sum) } else { [int]$gpu.VRAM_MB }
        $fb = [math]::Max(0, ($filterVram - [math]::Max([int][math]::Ceiling($filterVram * 0.18), 1536)))
        $sizeCap = [int](($fb - 768) * 0.6)
        if ([int]$model.SizeMB -gt $sizeCap) {
            if (-not (Confirm-PartialUse '模型大小已超过全量显存预算，下载后预计只能部分卸载运行')) {
                Write-Host ('  ' + (T 'cancelled')); exit 0
            }
            $partialConfirmed = $true
        }
    }

    # Runtime preparation (offline reuse / runtime check; download only in interactive online mode).
    $exe = Ensure-Runtime $OfflineDir ($mode -eq 'online' -and -not $NonInteractive -and -not $DryRun)
    if (-not $exe -and -not $DryRun) {
        Write-Host ('  ' + (T 'server_missing')) -ForegroundColor Red
        if ($NonInteractive) { exit 1 }
        continue deployFlow
    }
    if (-not $exe) {
        Write-Host ('  ' + (T 'runtime_missing_warn')) -ForegroundColor Yellow
        $exe = Join-Path $Root 'runtime\llama-server.exe'
    }

    # Model preparation (download and verify if missing in interactive online mode).
    $modelsDir = if ($mode -eq 'offline') { $dir } else { Join-Path $ProjectRoot 'models' }
    if ($mode -eq 'online') {
        $modelPath = Ensure-Model $model.Name $model.File $model.Repo $model.SizeMB $modelsDir
        if (-not $modelPath) {
            if ($NonInteractive) { Write-Host ('  ' + (T 'model_missing')) -ForegroundColor Red; exit 1 }
            continue deployFlow
        }
    } else {
        $modelPath = $model.Path
    }

    Write-Host ''
    Write-Host ('=== {0} ===' -f (T 'toolchain_title')) -ForegroundColor Cyan
    Write-Host ('  ' + (T 'toolchain_skip' $exe)) -ForegroundColor DarkGray

    $plan = Get-Plan -ModelPath $modelPath -VramMB $planVram -Ctx $ContextOverrideArg
    if (-not $plan) {
        Write-Host ('  ' + (T 'plan_cannot')) -ForegroundColor Red
        if ($NonInteractive) { exit 1 }
        continue deployFlow
    }
    if (-not $plan.Feasible) {
        Write-Host ('  ' + (T 'plan_cannot')) -ForegroundColor Red
        Write-Host ('  ' + (T 'plan_cannot_hint')) -ForegroundColor Yellow
        Write-Host ('  ' + $plan.Reason) -ForegroundColor Yellow
        if ($NonInteractive) { exit 1 }
        continue deployFlow
    }
    if ($plan.Offload -ne 'full' -and -not $partialConfirmed) {
        if (-not (Confirm-PartialUse $plan.Reason)) {
            Write-Host ('  ' + (T 'cancelled'))
            if ($NonInteractive) { exit 1 }
            continue deployFlow
        }
        $partialConfirmed = $true
    }

    $buildCmdArgs = {
        param($p)
        $ngl = switch ($p.Offload) { 'full' {'99'} 'partial' {'auto'} default {'0'} }
        $kv = ([string]$p.Kv).ToLower()
        $list = @('-m', $modelPath, '-c', [string]$p.Ctx, '-ngl', $ngl, '--cache-type-k', $kv, '--cache-type-v', $kv, '--flash-attn', 'on', '--parallel', [string]$Parallel, '--host', '127.0.0.1', '--port', $port)
        if ($tensorSplit) { $list += @('--tensor-split', $tensorSplit) }
        Write-Output $list
    }

    $ans = ''
    while ($ans -notin @('1','2')) {
        $curArgs = @(& $buildCmdArgs $plan)

        Write-Host ''
        Write-Host ('=== {0} ===' -f (T 'plan_title')) -ForegroundColor Cyan
        Write-Host ('  {0}: {1}' -f (T 'plan_gpu'), $gpu.Name)
        Write-Host ('  {0}: {1} MB (usable {2} MB)' -f (T 'plan_vram'), $planVram, $plan.Budget)
        Write-Host ('  {0}: {1} MB' -f (T 'plan_model_size'), $plan.WeightsMB)
        Write-Host ('  {0}: {1}' -f (T 'plan_ratio'), $plan.Ratio)
        Write-Host ('  {0}: {1}' -f (T 'plan_offload'), $(switch ($plan.Offload) {'full' {T 'offload_full'} 'partial' {T 'offload_partial'} default {T 'offload_cpu'}}))
        Write-Host ('  {0}: {1}' -f (T 'plan_ctx'), $plan.Ctx)
        Write-Host ('  {0}: {1}' -f (T 'plan_kv'), $plan.Kv)
        Write-Host ('  Static budget : GPU {0} MB (total {1} - reserve {2}); RAM {3} MB (total {4} - reserve {5})' -f $plan.Budget, $planVram, $plan.VramReserve, $plan.RamBudgetMB, $plan.RamTotalMB, $plan.RamReserveMB)
        Write-Host ('  Static estimate: weights {0} MB + KV {1} MB + runtime {2} MB = {3} MB; GPU layers ~{4}/{5}; CPU/RAM need {6} MB' -f $plan.WeightsMB, $plan.KvMB, $plan.RuntimeMB, $plan.FullGpuNeedMB, $plan.MaxGpuLayers, $plan.BlockCount, $plan.CpuNeedMB)
        Write-Host ('  {0}:' -f (T 'plan_reason'))
        Write-Host ('    - ' + $plan.Reason) -ForegroundColor DarkGray

        Write-Host ''
        Write-Host ('=== {0} ===' -f (T 'summary_title')) -ForegroundColor Cyan
        Write-Host ('  1. {0}' -f (T 'execute_now'))
        Write-Host ('  2. {0}' -f (T 'dry_run_only'))
        Write-Host ('  3. {0}' -f (T 'custom_title'))
        Write-Host ('  b. {0}' -f (T 'back'))
        Write-Host ('  q. {0}' -f (T 'quit'))
        if ($DryRun) { $ans = '2' } elseif ($Execute -or $NonInteractive) { $ans = '1' } else {
            $ans = Ask @('1','2','3')
            if ($ans -eq 'quit') { Write-Host ('  ' + (T 'cancelled')); exit 0 }
            if ($ans -eq 'back') { break }
        }
        if ($ans -eq '1' -and -not $plan.Feasible) {
            Write-Host ('  ' + (T 'plan_not_feasible')) -ForegroundColor Yellow
            $ans = ''
            continue
        }
        if ($ans -eq '3') {
            $plan = Edit-Plan $plan $modelPath $planVram
            if ($plan.Offload -ne 'full' -and -not $partialConfirmed) {
                if (-not (Confirm-PartialUse '自定义方案改为非全量卸载')) {
                    Write-Host ('  ' + (T 'cancelled'))
                    exit 0
                }
                $partialConfirmed = $true
            }
        }
    }
    if ($ans -eq 'back') { continue deployFlow }

    $serverArgs = @(& $buildCmdArgs $plan)
    $ngl = $serverArgs[[Array]::IndexOf($serverArgs, '-ngl') + 1]
    $kv = $serverArgs[[Array]::IndexOf($serverArgs, '--cache-type-k') + 1]

    if ($ans -eq '2') {
        Write-Host ''
        Write-Host '=== DRY RUN ===' -ForegroundColor Magenta
        Write-Host ('  ' + $exe + ' ' + [LlamaServerHost]::BuildArguments([string[]]$serverArgs))
        exit 0
    }

    if (-not (Test-Path -LiteralPath $modelPath -PathType Leaf)) {
        Write-Host ('  ' + (T 'model_missing')) -ForegroundColor Red
        Write-Host ('    ' + (T 'model_missing_hint' $modelPath)) -ForegroundColor DarkGray
        exit 1
    }

    # Port conflict pre-check BEFORE touching state.json or interface files.
    if (Test-PortBusy ([int]$port)) {
        Write-Host ('  ' + (T 'port_busy' $port)) -ForegroundColor Red
        if ($NonInteractive) { exit 1 }
        continue deployFlow
    }

    $outDir = Join-Path $Root 'out'
    [System.IO.Directory]::CreateDirectory($outDir) | Out-Null
    $log = Join-Path $outDir ('server-{0}.log' -f (Get-Date -Format 'yyyyMMdd-HHmmss'))
    Write-Host ('  ' + (T 'starting')) -ForegroundColor Cyan

    $hostObj = [LlamaServerHost]::Start($exe, [string[]]$serverArgs, $log)
    $bindPid = $hostObj.Id
    Write-Host ('  pid={0} log={1}' -f $bindPid, $log)

    $timeoutSec = 300
    if ($env:LLM_DEPLOY_START_TIMEOUT -match '^\d+$' -and [int]$env:LLM_DEPLOY_START_TIMEOUT -gt 0) { $timeoutSec = [int]$env:LLM_DEPLOY_START_TIMEOUT }
    $startedAt = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
    $State = [ordered]@{
        model = $model.Name
        model_path = $modelPath
        port = [int]$port
        pid = $bindPid
        base_url = "http://127.0.0.1:$port"
        log = $log
        started_at = $startedAt
        platform = 'windows'
        stopped = $false
        phase = 'starting'
        failed_reason = ''
        checked_at = ''
        checks = @()
        ctx = [int]$plan.Ctx
        kv = $kv
        ngl = $ngl
        offload = $plan.Offload
        parallel = [int]$Parallel
    }
    if (Test-Path -LiteralPath $InterfaceFile) { Remove-Item -LiteralPath $InterfaceFile -Force }
    Write-ServiceState $State

    $failStartup = {
        param([string]$Reason, [object[]]$Checks = @())
        Write-Host ('[selfcheck][FAIL] ' + $Reason) -ForegroundColor Red
        $hostObj.Stop()
        $State.phase = 'failed'
        $State.stopped = $true
        $State.failed_reason = $Reason
        $State.checked_at = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
        $State.checks = @($Checks)
        Write-ServiceState $State
        exit 1
    }

    Write-Host ('  ' + (T 'waiting_ready' $timeoutSec))
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    $ready = $false
    while ((Get-Date) -lt $deadline) {
        if ($hostObj.HasExited) { break }
        try {
            $hr = Invoke-WebRequest -Uri "http://127.0.0.1:$port/health" -UseBasicParsing -TimeoutSec 5
            if ($hr.StatusCode -eq 200) {
                $hj = $null
                try { $hj = ([string]$hr.Content) | ConvertFrom-Json } catch { }
                if ($hj -and ([string]$hj.status -eq 'ok')) { $ready = $true; break }
            }
        } catch { }
        Start-Sleep -Milliseconds 2000
    }
    if (-not $ready) {
        if (Test-Path -LiteralPath $log) {
            Write-Host ('  ' + (T 'log_tail')) -ForegroundColor DarkGray
            Get-Content -LiteralPath $log -Tail 20 -ErrorAction SilentlyContinue | ForEach-Object { Write-Host ('    ' + $_) -ForegroundColor DarkGray }
        }
        if ($hostObj.HasExited) { & $failStartup (T 'wait_exited') @() }
        & $failStartup (T 'not_ready' $timeoutSec) @()
    }

    $checkScript = Join-Path $Root 'selfcheck.ps1'
    if (-not (Test-Path -LiteralPath $checkScript -PathType Leaf)) {
        & $failStartup 'missing deploy/selfcheck.ps1' @()
    }
    $checkResult = $log + '.check.json'
    $psExe = (Get-Process -Id $PID).Path
    $checkArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $checkScript,
        '-BaseUrl', "http://127.0.0.1:$port", '-ModelPath', $modelPath, '-Context', [string]$plan.Ctx,
        '-ResultFile', $checkResult)
    $prevEap = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    & $psExe @checkArgs
    $checkCode = $LASTEXITCODE
    $ErrorActionPreference = $prevEap
    $checkData = Read-JsonFile $checkResult
    $checks = @()
    if ($checkData -and $checkData.checks) { $checks = @($checkData.checks) }
    if ($checkCode -ne 0 -or $null -eq $checkData -or $checkData.ok -ne $true) {
        $failedId = ''
        $failedActual = ''
        foreach ($c in $checks) {
            if (-not $c.ok -and -not $failedId) { $failedId = [string]$c.id; $failedActual = [string]$c.actual }
        }
        $reason = if ($failedId) { 'selfcheck failed: ' + $failedId + ' (' + $failedActual + ')' } else { 'selfcheck failed (exit ' + $checkCode + ')' }
        & $failStartup $reason $checks
    }

    # Write ready state and service interface config only after readiness checks pass.
    $State.phase = 'ready'
    $State.checked_at = if ($checkData.checked_at) { [string]$checkData.checked_at } else { (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ') }
    $State.checks = @($checks)
    $State.failed_reason = ''
    Write-ServiceState $State
    $iface = [ordered]@{
        base_url = "http://127.0.0.1:$port"
        port = [int]$port
        api_key = ''
        model = $model.Name
        sampling = [ordered]@{ temperature = 0; top_p = 1.0; seed = 0 }
        openai_compatible = $true
        chat_path = '/v1/chat/completions'
        models_path = '/v1/models'
    }
    Write-JsonNoBom $InterfaceFile $iface
    Write-Host ('  ' + (T 'interface_written' $InterfaceFile)) -ForegroundColor Green
    Write-Host ('  ' + (T 'state_written' $StateFile)) -ForegroundColor Green

    Write-Host ''
    Write-Host ('  base_url : http://127.0.0.1:{0}/v1' -f $port) -ForegroundColor Green
    Write-Host ('  model    : {0}' -f $model.Name)
    Write-Host ('  stop     : deploy.ps1 -Stop')
    Write-Host ('  ' + (T 'running_hint')) -ForegroundColor Cyan
    Write-Host ('  ' + (T 'done')) -ForegroundColor Green

    try {
        $hostObj.WaitForExit()
    } finally {
        $hostObj.CloseResources()
        $cur = Read-ServiceState
        if ($cur -and [int]$cur.pid -eq $bindPid -and -not $cur.stopped) {
            $cur | Add-Member -NotePropertyName stopped -NotePropertyValue $true -Force
            $cur | Add-Member -NotePropertyName phase -NotePropertyValue 'stopped' -Force
            Write-ServiceState $cur
        }
    }
    exit 0
}
