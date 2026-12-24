#!/bin/sh
# @author yinlb, kimi-flash, deepseek-flash
# Local LLM deployment tool (Linux/macOS POSIX shell).
# Thin orchestration over the prebuilt Go llm-tool for planning, model listing and selfcheck.
#
# Usage:
#   ./start.sh                 Interactive mode
#   ./start.sh --execute       Execute directly after interactive menu
#   ./start.sh --dry-run       Print launch command only
#   ./start.sh --lang=zh-CN    Set UI language (or LLM_DEPLOY_LANG)
#   ./start.sh --package=DIR   Offline package directory
#   ./start.sh --context=N     Context length override (default 0 = plan default)
#   ./start.sh --verify        Optional 10-prompt regression smoke check (not model quality benchmark)
#   ./start.sh --verify --save-baseline  Save this regression smoke result as baseline

set -u

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PROJECT_ROOT=$(CDPATH= cd -- "$ROOT/.." && pwd)
LANG_CODE="${LLM_DEPLOY_LANG:-}"
EXECUTE=0
DRY_RUN=0
STOP=0
STATUS=0
VERIFY=0
SAVE_BASELINE=0
OFFLINE_PACKAGE=""
NON_INTERACTIVE=0
MODEL_NAME=""
ALLOW_PARTIAL=0
CTX_OVERRIDE=0
MODELS_DIR="${MODELS_DIR:-$PROJECT_ROOT/models}"
STATE_FILE="$ROOT/state.json"
INTERFACE_DIR="$PROJECT_ROOT/config"
INTERFACE_FILE="$INTERFACE_DIR/service_interface.json"
CATALOG_MODELS="$ROOT/catalog_models.tsv"
CATALOG_RUNTIME="$ROOT/catalog_runtime.tsv"
HF_HOSTS="https://hf-mirror.com https://huggingface.co"
TAB=$(printf '\t')

for arg in "$@"; do
    case "$arg" in
        --execute) EXECUTE=1 ;;
        --dry-run) DRY_RUN=1 ;;
        --lang=*) LANG_CODE="${arg#--lang=}" ;;
        --models=*) MODELS_DIR="${arg#--models=}" ;;
        --stop) STOP=1 ;;
        --status) STATUS=1 ;;
        --verify) VERIFY=1 ;;
        --save-baseline) SAVE_BASELINE=1 ;;
        --package=*) OFFLINE_PACKAGE="${arg#--package=}" ;;
        --non-interactive) NON_INTERACTIVE=1 ;;
        --model=*) MODEL_NAME="${arg#--model=}" ;;
        --allow-partial) ALLOW_PARTIAL=1 ;;
        --context=*|--ctx=*) CTX_OVERRIDE="${arg#*=}" ;;
        -h|--help) sed -n '1,18p' "$0"; exit 0 ;;
    esac
done

case "$CTX_OVERRIDE" in ''|*[!0-9]*) CTX_OVERRIDE=0 ;; esac

if [ -z "$LANG_CODE" ]; then
    case "${LANG:-}${LC_ALL:-}" in
        zh*) LANG_CODE="zh-CN" ;;
        *)   LANG_CODE="en" ;;
    esac
fi
PORT="${LLM_DEPLOY_PORT:-8080}"

find_plan_tool() {
    _os=$(uname -s | tr 'A-Z' 'a-z')
    case "$_os" in
        darwin*) _os=darwin ;;
        mingw*|msys*|cygwin*) _os=windows ;;
    esac
    case "$(uname -m)" in
        x86_64|amd64) _arch=amd64 ;;
        arm64|aarch64) _arch=arm64 ;;
        *) _arch=amd64 ;;
    esac
    for c in "$ROOT/bin/llm-tool-${_os}-${_arch}" "$ROOT/bin/llm-tool-${_os}-${_arch}.exe" "$ROOT/bin/llm-tool.exe"; do
        if [ -f "$c" ]; then
            [ -x "$c" ] || chmod +x "$c" 2>/dev/null || true
            echo "$c"; return
        fi
    done
    echo ""
}
LLM_TOOL=$(find_plan_tool)

# ============ Localization ============
t() {
    _tv="${2:-}"
    if [ "$LANG_CODE" = "zh-CN" ]; then
        case "$1" in
            title) echo "本地大模型部署工具" ;;
            input_prompt) echo "请输入" ;;
            invalid) echo "输入无效" ;;
            back) echo "返回" ;;
            quit) echo "退出" ;;
            cancelled) echo "已取消" ;;
            install_mode) echo "安装方式" ;;
            mode_offline) echo "离线安装（只从指定文件夹选择）" ;;
            mode_online) echo "在线安装（从官方列表选择，需要联网）" ;;
            model_title) echo "选择模型" ;;
            model_path) echo "模型目录" ;;
            model_none) echo "没有找到模型文件" ;;
            step_vendor) echo "第 1/2 步：厂商" ;;
            step_model) echo "第 2/2 步：型号" ;;
            plan_title) echo "部署方案" ;;
            plan_gpu) echo "显卡" ;;
            plan_vram) echo "可用显存" ;;
            plan_model_size) echo "模型大小" ;;
            plan_ratio) echo "模型/显存比" ;;
            plan_offload) echo "卸载方式" ;;
            offload_full) echo "全量卸载（模型全部进显存）" ;;
            offload_partial) echo "部分卸载（模型部分进显存）" ;;
            offload_cpu) echo "仅 CPU（显存不足）" ;;
            plan_ctx) echo "上下文长度" ;;
            plan_kv) echo "KV 缓存类型" ;;
            plan_reason) echo "判断依据" ;;
            plan_cannot) echo "显存不足或方案超出预算，无法部署该模型" ;;
            plan_cannot_hint) echo "请换更小的模型、降低上下文，或增加显存" ;;
            custom_title) echo "自定义方案" ;;
            custom_kv) echo "改 KV 缓存类型" ;;
            custom_ctx) echo "改上下文长度" ;;
            custom_offload) echo "改卸载方式" ;;
            custom_done) echo "完成，返回确认" ;;
            offline_package) echo "离线部署包（选择含 runtime/ 与 models/ 的目录）" ;;
            offline_package_prompt) echo "部署包目录" ;;
            runtime_download) echo "未找到运行时，正在下载预编译包..." ;;
            download_progress) echo "正在下载 $_tv ..." ;;
            download_done) echo "下载完成并通过校验：$_tv" ;;
            download_fail) echo "下载失败：$_tv（请检查网络或代理）" ;;
            verify_fail) echo "校验失败：$_tv（哈希/大小不符或非 GGUF）" ;;
            status_title) echo "服务状态" ;;
            status_none) echo "当前没有已部署的服务" ;;
            stop_done) echo "已停止服务（PID $_tv）" ;;
            stop_none) echo "没有可停止的服务" ;;
            interface_written) echo "接口配置已写入：$_tv" ;;
            state_written) echo "状态已写入：$_tv" ;;
            model_conflict) echo "本地已存在 $_tv，但大小与清单不一致，可能来自不同源。" ;;
            conflict_keep) echo "使用本地文件（保留，推荐）" ;;
            conflict_download) echo "下载清单版本（另存为 名称.catalog，不覆盖本地）" ;;
            deployed) echo "[已部署]" ;;
            toolchain_skip) echo "使用预编译二进制，跳过编译工具检查：$_tv" ;;
            multi_title) echo "多显卡" ;;
            multi_found) echo "检测到 $_tv 张显卡" ;;
            multi_single) echo "只用 GPU 0（推荐，单卡够）" ;;
            multi_combine) echo "多卡联合（按显存比例分配）" ;;
            summary_title) echo "部署方案确认" ;;
            execute_now) echo "执行部署（启动服务）" ;;
            dry_run_only) echo "仅查看命令，不执行" ;;
            starting) echo "正在启动服务..." ;;
            waiting_ready) echo "等待服务就绪（最多 $_tv 秒；GET /health）..." ;;
            not_ready) echo "服务在 $_tv 秒内未就绪，已停止" ;;
            wait_exited) echo "服务进程在就绪前退出" ;;
            log_tail) echo "日志末尾：" ;;
            server_missing) echo "找不到 llama-server" ;;
            model_missing) echo "找不到模型文件" ;;
            model_missing_hint) echo "模型未在本地找到；在线模式请先下载到：$_tv" ;;
            toolchain_title) echo "编译工具检查" ;;
            toolchain_missing) echo "缺少编译工具：$_tv（走编译路径时必需）" ;;
            done) echo "部署完成" ;;
            full_ready) echo "全量可装（推荐）" ;;
            partial_warn) echo "部分卸载·不推荐（须YES）" ;;
            port_busy) echo "端口 $_tv 已被占用或已有服务运行（请先 --stop 停止）" ;;
            plan_not_feasible) echo "当前方案超出静态预算，不可直接执行，请调整方案或按 b 返回" ;;
            runtime_missing_warn) echo "未找到本机 llama-server 运行时；DryRun 仅预览命令" ;;
            *) echo "" ;;
        esac
    else
        case "$1" in
            title) echo "Local LLM Deployment Tool" ;;
            input_prompt) echo "Input" ;;
            invalid) echo "Invalid input" ;;
            back) echo "Back" ;;
            quit) echo "Quit" ;;
            cancelled) echo "Cancelled" ;;
            install_mode) echo "Install mode" ;;
            mode_offline) echo "Offline (local folder only)" ;;
            mode_online) echo "Online (official list, needs network)" ;;
            model_title) echo "Select model" ;;
            model_path) echo "Model folder" ;;
            model_none) echo "No model file found" ;;
            step_vendor) echo "Step 1/2: vendor" ;;
            step_model) echo "Step 2/2: model" ;;
            plan_title) echo "Deployment plan" ;;
            plan_gpu) echo "GPU" ;;
            plan_vram) echo "Usable VRAM" ;;
            plan_model_size) echo "Model size" ;;
            plan_ratio) echo "Model/VRAM ratio" ;;
            plan_offload) echo "Offload" ;;
            offload_full) echo "Full offload (all layers in VRAM)" ;;
            offload_partial) echo "Partial offload (some layers in VRAM)" ;;
            offload_cpu) echo "CPU only (VRAM insufficient)" ;;
            plan_ctx) echo "Context length" ;;
            plan_kv) echo "KV cache type" ;;
            plan_reason) echo "Reason" ;;
            plan_cannot) echo "VRAM insufficient or plan exceeds budget" ;;
            plan_cannot_hint) echo "Pick a smaller model, lower context, or add VRAM" ;;
            custom_title) echo "Custom plan" ;;
            custom_kv) echo "Change KV cache type" ;;
            custom_ctx) echo "Change context length" ;;
            custom_offload) echo "Change offload mode" ;;
            custom_done) echo "Done, back to confirm" ;;
            offline_package) echo "Offline package (a dir with runtime/ and models/)" ;;
            offline_package_prompt) echo "Package directory" ;;
            runtime_download) echo "Runtime not found, downloading prebuilt..." ;;
            download_progress) echo "Downloading $_tv ..." ;;
            download_done) echo "Downloaded and verified: $_tv" ;;
            download_fail) echo "Download failed: $_tv (check network/proxy)" ;;
            verify_fail) echo "Verify failed: $_tv (size/hash mismatch or not GGUF)" ;;
            status_title) echo "Service status" ;;
            status_none) echo "No deployed service" ;;
            stop_done) echo "Stopped service (PID $_tv)" ;;
            stop_none) echo "No service to stop" ;;
            interface_written) echo "Interface written: $_tv" ;;
            state_written) echo "State written: $_tv" ;;
            model_conflict) echo "Local $_tv exists but its size differs from the catalog." ;;
            conflict_keep) echo "Keep the local file (recommended)" ;;
            conflict_download) echo "Download the catalog version (save as name.catalog, do not overwrite local)" ;;
            deployed) echo "[deployed]" ;;
            toolchain_skip) echo "Prebuilt binary in use, toolchain check skipped: $_tv" ;;
            multi_title) echo "Multiple GPUs" ;;
            multi_found) echo "$_tv GPU(s) detected" ;;
            multi_single) echo "Use GPU 0 only (recommended)" ;;
            multi_combine) echo "Combine GPUs (split by VRAM ratio)" ;;
            summary_title) echo "Confirm deployment plan" ;;
            execute_now) echo "Execute (start the service)" ;;
            dry_run_only) echo "Show command only" ;;
            starting) echo "Starting service..." ;;
            waiting_ready) echo "Waiting for service (up to $_tv s; GET /health)..." ;;
            not_ready) echo "Service did not become ready within $_tv s, stopped" ;;
            wait_exited) echo "Service process exited before it was ready" ;;
            log_tail) echo "Log tail:" ;;
            server_missing) echo "llama-server not found" ;;
            model_missing) echo "Model file not found" ;;
            model_missing_hint) echo "Model not found locally; in online mode download it first to: $_tv" ;;
            toolchain_title) echo "Build toolchain" ;;
            toolchain_missing) echo "Missing build tools: $_tv (required for compile path)" ;;
            done) echo "Deployment complete" ;;
            full_ready) echo "full-GPU ready" ;;
            partial_warn) echo "partial offload - not recommended" ;;
            port_busy) echo "Port $_tv is in use or service already running (stop it with --stop first)" ;;
            plan_not_feasible) echo "Current plan exceeds static budget and cannot run; adjust or press b" ;;
            runtime_missing_warn) echo "llama-server runtime not found locally; DryRun previews command only" ;;
            *) echo "" ;;
        esac
    fi
}

# ============ Environment detection ============
detect_os() {
    if [ -r /etc/os-release ]; then
        . /etc/os-release 2>/dev/null
        echo "${PRETTY_NAME:-$NAME $VERSION_ID}"
    elif command -v sw_vers >/dev/null 2>&1; then
        echo "macOS $(sw_vers -productVersion 2>/dev/null)"
    else
        uname -srm
    fi
}
detect_arch() {
    case "$(uname -m)" in
        x86_64|amd64) echo "x86_64" ;;
        aarch64|arm64) echo "arm64" ;;
        *) uname -m ;;
    esac
}
detect_mem_mb() {
    _v=$(awk '/MemTotal/ {printf "%d", $2/1024}' /proc/meminfo 2>/dev/null)
    if [ -z "$_v" ]; then _b=$(sysctl -n hw.memsize 2>/dev/null) && _v=$((_b / 1048576)); fi
    echo "${_v:-0}"
}
detect_cpu() {
    _v=$(awk -F': ' '/model name/ {print $2; exit}' /proc/cpuinfo 2>/dev/null)
    if [ -z "$_v" ]; then _v=$(sysctl -n machdep.cpu.brand_string 2>/dev/null); fi
    echo "${_v:-$(uname -p)}"
}
detect_cores() {
    _v=$(awk '/^processor/ {n++} END {print n+0}' /proc/cpuinfo 2>/dev/null)
    if [ -z "$_v" ]; then _v=$(sysctl -n hw.ncpu 2>/dev/null); fi
    echo "${_v:-0}"
}
detect_disk_free_gb() { df -P "$ROOT" 2>/dev/null | awk 'NR==2 {printf "%.1f", $4/1048576}'; }
detect_disk_total_gb() { df -P "$ROOT" 2>/dev/null | awk 'NR==2 {printf "%.1f", $2/1048576}'; }
detect_nvlink() {
    if command -v nvidia-smi >/dev/null 2>&1; then
        out=$(nvidia-smi nvlink -s 2>/dev/null)
        case "$out" in
            *"does not have or support"*|"") echo "not supported" ;;
            *) echo "detected" ;;
        esac
    else
        echo "unknown"
    fi
}
detect_vulkan() {
    if command -v vulkaninfo >/dev/null 2>&1; then
        vulkaninfo --summary 2>/dev/null | sed -n 's/.*deviceName *= *//p' | head -5 | tr '\n' ',' | sed 's/,$//'
    else
        echo ""
    fi
}

detect_gpu() {
    if command -v nvidia-smi >/dev/null 2>&1; then
        nvidia-smi --query-gpu=index,name,memory.total,driver_version --format=csv,noheader,nounits 2>/dev/null | while IFS=, read -r i n m d; do
            i=$(echo "$i" | tr -d ' '); n=$(echo "$n" | sed 's/^ *//;s/ *$//'); m=$(echo "$m" | tr -d ' '); d=$(echo "$d" | tr -d ' ')
            echo "$i|$n|$m|$d|CUDA"
        done
        return
    fi
    if command -v lspci >/dev/null 2>&1; then
        lspci 2>/dev/null | grep -Ei 'vga|3d|display' | sed 's/^[^:]*:[^:]*: *//' | while read -r n; do
            echo "?|$n|0||unknown"
        done
        return
    fi
    echo "?|unknown|0||unknown"
}

detect_cuda() {
    command -v nvidia-smi >/dev/null 2>&1 && nvidia-smi 2>/dev/null | sed -n 's/.*CUDA Version: *\([0-9.]*\).*/\1/p' | head -1
}

show_env() {
    echo ""
    echo "=== Environment ==="
    printf '  OS     : %s (%s)\n' "$(detect_os)" "$(detect_arch)"
    printf '  CPU    : %s  %sC\n' "$(detect_cpu)" "$(detect_cores)"
    printf '  Memory : %s MB\n' "$(detect_mem_mb)"
    printf '  Disk   : %s GB free / %s GB\n' "$(detect_disk_free_gb)" "$(detect_disk_total_gb)"
    echo "  GPU:"
    detect_gpu | while IFS='|' read -r i n m d b; do
        printf '    [%s] %s  %s MB  driver=%s  (%s)\n' "$i" "$n" "$m" "$d" "$b"
    done
    _cv=$(detect_cuda); [ -n "$_cv" ] && printf '  CUDA   : %s\n' "$_cv"
    printf '  NVLink : %s\n' "$(detect_nvlink)"
    _vk=$(detect_vulkan); if [ -n "$_vk" ]; then printf '  Vulkan : %s\n' "$_vk"; else echo "  Vulkan : not available"; fi
    echo "  Build tools:"
    for _t in gcc g++ cmake make; do
        if command -v "$_t" >/dev/null 2>&1; then printf '    OK   %-6s\n' "$_t"; else printf '    MISS %-6s\n' "$_t"; fi
    done
    echo ""
}

vram_budget() {
    _t="$1"; _r=$((_t * 18 / 100 + 1)); [ "$_r" -lt 1536 ] && _r=1536; _b=$((_t - _r))
    [ "$_b" -lt 0 ] && _b=0
    echo "$_b"
}

# decide_plan MODEL_PATH VRAM [CTX] [KV] [OFFLOAD] -> line format from llm-tool plan
decide_plan() {
    _mp="$1"; _v="$2"; _ctx="${3:-0}"; _kv="${4:-}"; _off="${5:-}"
    if [ -z "$LLM_TOOL" ]; then echo "0|99|cpu||0|llm-tool binary not found in deploy/bin"; return; fi
    set -- plan --model "$_mp" --vram "$_v" --format line
    if [ "$_ctx" -gt 0 ] 2>/dev/null; then set -- "$@" --ctx "$_ctx"; fi
    if [ -n "$_kv" ]; then set -- "$@" --kv "$_kv"; fi
    if [ -n "$_off" ]; then set -- "$@" --offload "$_off"; fi
    "$LLM_TOOL" "$@" 2>/dev/null || echo "0|99|cpu||0|static plan failed"
}

confirm_partial_use() {
    _why="$1"
    echo "" >&2
    echo "  $(t partial_warn)" >&2
    echo "  Reason: $_why" >&2
    if [ "$NON_INTERACTIVE" = "1" ]; then
        [ "$ALLOW_PARTIAL" = "1" ] && return 0
        echo "  [non-interactive] --allow-partial not given; refusing partial offload" >&2
        return 1
    fi
    [ "$DRY_RUN" = "1" ] && return 0
    printf '  YES / N: ' >&2
    IFS= read -r _c || return 1
    case "$(echo "$_c" | tr 'a-z' 'A-Z')" in YES) return 0 ;; *) return 1 ;; esac
}

# ============ Interactive prompts ============
ask() {
    [ "$NON_INTERACTIVE" = "1" ] && { echo quit; return; }
    while :; do
        printf '%s: ' "$(t input_prompt)" >&2
        if ! read -r line; then echo quit; return; fi
        case "$line" in
            q|Q) echo quit; return ;;
            b|B) echo back; return ;;
        esac
        for v in "$@"; do [ "$line" = "$v" ] && { echo "$line"; return; }; done
        echo "  $(t invalid)" >&2
    done
}

# LIST is a tab-separated 8-column file produced by `llm-tool models`:
# name, sizeMB, quant, param, vendor, file, repo, path.
select_vendor() {
    _f="$1"
    _vs=$(cut -f5 "$_f" | LC_ALL=C sort -u)
    echo "" >&2
    echo "=== $(t model_title) ===" >&2
    echo "  $(t step_vendor)" >&2
    _i=0; _map=""
    for v in $_vs; do
        _i=$((_i+1)); _n=$(awk -F'\t' -v vv="$v" '$5==vv {n++} END {print n+0}' "$_f")
        printf '  %2d. %-16s (%s models)\n' "$_i" "$v" "$_n" >&2
        _map="$_map $_i:$v"
    done
    printf '  b. %s\n' "$(t back)" >&2
    printf '  q. %s\n' "$(t quit)" >&2
    _c=$(ask $(seq 1 $_i))
    [ "$_c" = quit ] && { echo quit; return; }
    [ "$_c" = back ] && { echo back; return; }
    for p in $_map; do
        [ "${p%%:*}" = "$_c" ] && { echo "${p#*:}"; return; }
    done
    echo back
}

select_model() {
    _f="$1"; _v="$2"; _vram="$3"
    echo "" >&2
    echo "  $(t step_model)" >&2
    _i=0
    while IFS="$TAB" read -r _n _mb _q _p _vd _fl _rp _pa; do
        [ "$_vd" = "$_v" ] || continue
        _i=$((_i + 1))
        _tag="$(t partial_warn)"
        if [ -n "$_pa" ] && [ -f "$_pa" ]; then
            _pl=$(decide_plan "$_pa" "$_vram")
            _off=$(printf '%s' "$_pl" | cut -d'|' -f3)
            [ "$_off" = "full" ] && _tag="$(t full_ready)"
        else
            _fb=$(vram_budget "$_vram")
            _scap=$(( (_fb - 768) * 6 / 10 ))
            [ "$_mb" -le "$_scap" ] && _tag="$(t full_ready)"
        fi
        _col_txt="$_tag"
        printf '  %2d. %-42s %6.2f GB  %-8s %s\n' "$_i" "$_n" "$(awk -v m="$_mb" 'BEGIN{printf "%.2f", m/1024}')" "$_q" "$_col_txt" >&2
    done < "$_f"
    printf '  b. %s\n' "$(t back)" >&2
    printf '  q. %s\n' "$(t quit)" >&2
    [ "$_i" -gt 0 ] || { echo quit; return; }
    _c=$(ask $(seq 1 $_i))
    [ "$_c" = quit ] && { echo quit; return; }
    [ "$_c" = back ] && { echo back; return; }
    _j=0
    while IFS= read -r _line2; do
        _vd2=$(printf '%s' "$_line2" | cut -f5)
        [ "$_vd2" = "$_v" ] || continue
        _j=$((_j + 1))
        if [ "$_j" = "$_c" ]; then printf '%s\n' "$_line2"; break; fi
    done < "$_f"
}

# ============ Runtime / model / state ============
sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}';
    elif command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | awk '{print $1}';
    elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 "$1" | awk '{print $NF}';
    else echo ""; fi
}

file_size_bytes() {
    stat -c %s "$1" 2>/dev/null || stat -f %z "$1" 2>/dev/null || echo 0
}

download_file() {
    curl -L -C - --connect-timeout 15 --retry 2 --progress-bar -o "$2" "$1"
}

find_local_runtime() {
    _off="$1"
    for _c in \
        "${_off:+$_off/runtime/bundled/llama-server}" \
        "$PROJECT_ROOT/runtime/bundled/llama-server" \
        "$ROOT/runtime/bundled/llama-server" \
        "$PROJECT_ROOT/runtime/linux-$(detect_arch)-cuda/llama-server" \
        "$PROJECT_ROOT/runtime/linux-amd64/llama-server" \
        "$PROJECT_ROOT/runtime/linux-arm64/llama-server" \
        "$PROJECT_ROOT/runtime/linux-$(detect_arch)-vulkan/llama-server" \
        "$PROJECT_ROOT/runtime/linux-amd64-cuda/llama-server" \
        "$PROJECT_ROOT/runtime/macos-arm64/llama-server" \
        "$PROJECT_ROOT/runtime/darwin-arm64-cuda/llama-server" \
        "$PROJECT_ROOT/runtime/darwin-amd64/llama-server"; do
        if [ -n "$_c" ] && [ -f "$_c" ]; then
            chmod +x "$_c" 2>/dev/null || true
            [ -x "$_c" ] && { echo "$_c"; return; }
        fi
    done
    for _base in "$PROJECT_ROOT/runtime" "$ROOT/runtime" "${_off:+$_off/runtime}"; do
        [ -n "$_base" ] && [ -d "$_base" ] || continue
        _s=$(find "$_base" -maxdepth 4 -type f -name 'llama-server' 2>/dev/null | head -1)
        if [ -n "$_s" ]; then chmod +x "$_s" 2>/dev/null || true; [ -x "$_s" ] && { echo "$_s"; return; }; fi
    done
    for _cd in "$PROJECT_ROOT"/cache/llama-*; do
        [ -d "$_cd" ] || continue
        _s=$(find "$_cd" -maxdepth 3 -type f -name 'llama-server' 2>/dev/null | head -1)
        if [ -n "$_s" ]; then chmod +x "$_s" 2>/dev/null || true; [ -x "$_s" ] && { echo "$_s"; return; }; fi
    done
    echo ""
}

ensure_runtime() {
    _off="$1"; _allow_dl="$2"
    _loc=$(find_local_runtime "$_off")
    if [ -n "$_loc" ]; then echo "$_loc"; return; fi
    if [ "$_allow_dl" != "1" ] || [ -n "$_off" ]; then echo ""; return; fi

    _platform=""
    case "$(uname -s)-$(uname -m)" in
        Linux-x86_64) _platform="linux-x64-cuda" ;;
        Darwin-arm64) _platform="macos-arm64" ;;
    esac
    if [ -z "$_platform" ] || [ ! -r "$CATALOG_RUNTIME" ]; then echo ""; return; fi
    echo "  $(t runtime_download)" >&2
    _dest="$PROJECT_ROOT/runtime/$_platform"
    mkdir -p "$_dest" >&2 || { echo ""; return; }
    while IFS="$TAB" read -r _p _c _url _sz _sha _d; do
        [ "$_p" = "platform" ] && continue
        [ "$_p" = "$_platform" ] || continue
        _base=$(basename "$_url")
        case "$_base" in *.tar.gz) ;; *) continue ;; esac
        # Fixed .part path next to the target enables cross-process resume via curl -C -.
        # Keep .part on incomplete download; delete only after full download (extracted or corrupt).
        _tmp="$_dest/${_base}.part"
        if download_file "$_url" "$_tmp" >&2; then
            _ok=1
            if [ -n "$_sz" ] && [ "$(file_size_bytes "$_tmp")" != "$_sz" ]; then _ok=0; fi
            if [ -n "$_sha" ]; then
                _h=$(sha256_of "$_tmp")
                [ "$_h" = "$_sha" ] || _ok=0
            fi
            if [ "$_ok" = "1" ]; then
                tar -xzf "$_tmp" -C "$_dest" >&2 2>/dev/null || true
            else
                echo "  $(t verify_fail "$_base")" >&2
            fi
            rm -f "$_tmp"
        fi
    done < "$CATALOG_RUNTIME"
    find_local_runtime ""
}

test_gguf() {
    [ -f "$1" ] || return 1
    head -c 4 "$1" 2>/dev/null | grep -q GGUF || return 1
    [ -n "${2:-0}" ] || return 0
    _sz=$(file_size_bytes "$1")
    _mb=$((_sz / 1048576))
    _diff=$(( _mb - $2 )); [ "$_diff" -lt 0 ] && _diff=$(( -_diff ))
    _tol=$(( $2 / 50 )); [ "$_tol" -lt 2 ] && _tol=2
    [ "$_diff" -le "$_tol" ]
}

ensure_model() {
    _name="$1"; _file="$2"; _repo="$3"; _sizemb="$4"; _dir="$5"
    mkdir -p "$_dir" >&2
    _local="$_dir/$_name"
    if test_gguf "$_local" "$_sizemb"; then echo "$_local"; return; fi

    if test_gguf "$_local" 0; then
        if [ -z "$_repo" ]; then echo "$_local"; return; fi
        echo "  $(t model_conflict "$_name")" >&2
        echo "  1. $(t conflict_keep)" >&2
        echo "  2. $(t conflict_download)" >&2
        echo "  b. $(t back)" >&2
        _c=$(ask 1 2)
        if [ "$_c" = quit ]; then echo ""; return 2; fi
        if [ "$_c" = back ]; then echo ""; return 0; fi
        [ "$_c" = "1" ] && { echo "$_local"; return; }
        _alt="$_dir/$_name.catalog"
        if test_gguf "$_alt" "$_sizemb"; then echo "  $(t download_done "$_alt")" >&2; echo "$_alt"; return; fi
        _dl_target="$_alt"
    else
        if [ -z "$_repo" ]; then echo "  $(t download_fail 'no repo')" >&2; echo ""; return 1; fi
        _dl_target="$_local"
    fi
    _tmp="${_dl_target}.part"
    for _hf in $HF_HOSTS; do
        _url="$_hf/$_repo/resolve/main/$_file"
        echo "  $(t download_progress "$_name")" >&2
        if download_file "$_url" "$_tmp" >&2; then
            if test_gguf "$_tmp" "$_sizemb"; then
                mv -f "$_tmp" "$_dl_target"
                echo "  $(t download_done "$_dl_target")" >&2
                echo "$_dl_target"; return 0
            fi
            rm -f "$_tmp"
        fi
    done
    echo "  $(t download_fail "$_name")" >&2
    echo ""
    return 1
}

json_escape() {
    printf '%s' "$1" | tr -d '\r\n' | sed 's/\\/\\\\/g; s/"/\\"/g; s/\t/\\t/g'
}

# shellcheck disable=SC2034
json_field() {
    _key="$1"; _file="$2"
    tr -d '\r\n' < "$_file" 2>/dev/null | sed -n "s/.*\"$_key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p"
}

read_state_field() {
    [ -f "$STATE_FILE" ] || { echo ""; return; }
    tr -d '\r\n' < "$STATE_FILE" | awk -v k="\"$1\"" '
    {
        i = index($0, k ":")
        if (i == 0) exit
        s = substr($0, i + length(k) + 1)
        if (substr(s, 1, 1) == "\"") {
            s = substr(s, 2)
            p = index(s, "\"")
            if (p > 0) printf "%s", substr(s, 1, p - 1)
        } else {
            printf "%d", s + 0
        }
    }'
}

write_state() {
    _json=$(printf '{"model":"%s","model_path":"%s","port":%s,"pid":%s,"base_url":"http://127.0.0.1:%s","log":"%s","started_at":"%s","platform":"unix","stopped":%s,"phase":"%s","failed_reason":"%s","checked_at":"%s","checks":%s,"ctx":%s,"kv":"%s","ngl":"%s","offload":"%s","parallel":1}\n' \
        "$(json_escape "$MODEL_NAME")" "$(json_escape "$MODEL_PATH")" "$PORT" "$PID" "$PORT" "$(json_escape "$LOG")" \
        "$STATE_STARTED_AT" "$STATE_STOPPED" "$STATE_PHASE" "$(json_escape "$STATE_REASON")" "$STATE_CHECKED_AT" "${CHECKS_JSON:-[]}" \
        "$CTX" "$KV_LC" "$NGL" "$OFFLOAD")
    printf '%s' "$_json" > "$STATE_FILE.tmp.$$" && mv -f "$STATE_FILE.tmp.$$" "$STATE_FILE"
}

pid_is_llama() {
    _p="$1"
    [ -n "$_p" ] && [ "$_p" -gt 0 ] 2>/dev/null || return 1
    _comm=$(ps -p "$_p" -o comm= 2>/dev/null || true)
    case "$_comm" in *llama-server*) return 0 ;; *) return 1 ;; esac
}

stop_service() {
    if [ ! -f "$STATE_FILE" ]; then echo "  $(t status_none)"; return; fi
    _pid=$(read_state_field pid)
    if pid_is_llama "$_pid"; then
        kill "$_pid" 2>/dev/null
        echo "  $(t stop_done "$_pid")"
    else
        echo "  $(t stop_none)"
    fi
    _tmp="$STATE_FILE.tmp.$$"
    if sed -e 's/"stopped"[[:space:]]*:[[:space:]]*false/"stopped":true/' \
           -e 's/"phase"[[:space:]]*:[[:space:]]*"[a-z]*"/"phase":"stopped"/' "$STATE_FILE" > "$_tmp" 2>/dev/null; then
        mv -f "$_tmp" "$STATE_FILE"
    fi
}

edit_plan() {
    _ctx="$CTX"; _kv="$KV"; _off="$OFFLOAD"
    while :; do
        echo ""
        echo "=== $(t custom_title) ==="
        echo "  $(t plan_kv): $_kv"
        echo "  $(t plan_ctx): $_ctx"
        echo "  $(t plan_offload): $_off"
        echo "  1. $(t custom_kv)"
        echo "  2. $(t custom_ctx)"
        echo "  3. $(t custom_offload)"
        echo "  b. $(t custom_done)"
        _c=$(ask 1 2 3)
        [ "$_c" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
        if [ "$_c" = back ]; then
            PLAN=$(decide_plan "$MODEL_PATH" "$GPU_VRAM_CUR" "$_ctx" "$_kv" "$_off")
            IFS='|' read -r FEAS RATIO OFFLOAD KV CTX REASON <<EOF
$PLAN
EOF
            NGL=99; case "$OFFLOAD" in partial) NGL=auto ;; cpu) NGL=0 ;; esac
            KV_LC=$(printf '%s' "$KV" | tr 'A-Z' 'a-z')
            return
        fi
        case "$_c" in
            1)
                echo "    1. F16   2. Q8_0   3. Q4_0"
                _v=$(ask 1 2 3)
                [ "$_v" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
                [ "$_v" = "1" ] && _kv="F16"; [ "$_v" = "2" ] && _kv="Q8_0"; [ "$_v" = "3" ] && _kv="Q4_0"
                ;;
            2)
                echo "    1. 8K   2. 16K   3. 32K   4. 64K   5. 128K   6. custom"
                _v=$(ask 1 2 3 4 5 6)
                [ "$_v" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
                [ "$_v" = "1" ] && _ctx=8192; [ "$_v" = "2" ] && _ctx=16384; [ "$_v" = "3" ] && _ctx=32768
                [ "$_v" = "4" ] && _ctx=65536; [ "$_v" = "5" ] && _ctx=131072
                if [ "$_v" = "6" ]; then
                    printf 'tokens: ' >&2; IFS= read -r _xv || true
                    case "$_xv" in ''|*[!0-9]*) ;; *) _ctx="$_xv" ;; esac
                fi
                ;;
            3)
                echo "    1. full   2. partial   3. cpu"
                _v=$(ask 1 2 3)
                [ "$_v" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
                [ "$_v" = "1" ] && _off="full"; [ "$_v" = "2" ] && _off="partial"; [ "$_v" = "3" ] && _off="cpu"
                ;;
        esac
        # Recompute via llm-tool plan so KV size and feasibility match edited parameters.
        PLAN=$(decide_plan "$MODEL_PATH" "$GPU_VRAM_CUR" "$_ctx" "$_kv" "$_off")
        IFS='|' read -r FEAS RATIO OFFLOAD KV CTX REASON <<EOF
$PLAN
EOF
        _ctx="$CTX"; _kv="$KV"; _off="$OFFLOAD"
    done
}

cleanup_all() {
    [ -n "${LIST:-}" ] && [ -f "$LIST" ] && rm -f "$LIST"
}

# ============ Main flow ============
if [ -z "$LLM_TOOL" ]; then echo "llm-tool binary not found in $ROOT/bin" >&2; exit 1; fi

if [ "$VERIFY" = "1" ]; then
    _vport="$PORT"
    _vmodel=""
    if [ -f "$STATE_FILE" ]; then
        _sp=$(read_state_field port)
        case "$_sp" in ''|*[!0-9]*) ;; *) _vport="$_sp" ;; esac
        _vmodel=$(read_state_field model_path)
    fi
    _vargs="--base-url http://127.0.0.1:$_vport"
    set -- verify --base-url "http://127.0.0.1:$_vport"
    [ -n "$_vmodel" ] && set -- "$@" --model-path "$_vmodel"
    [ "$SAVE_BASELINE" = "1" ] && set -- "$@" --save-baseline
    exec "$LLM_TOOL" "$@"
fi
if [ "$SAVE_BASELINE" = "1" ]; then
    echo "  --save-baseline is only valid together with --verify" >&2
    exit 1
fi

if [ "$NON_INTERACTIVE" != "1" ] && [ "$STATUS" != "1" ] && [ "$STOP" != "1" ] && [ "$VERIFY" != "1" ] && [ -z "${LLM_DEPLOY_LANG:-}" ] && [ -z "${START_LANG_DONE:-}" ]; then
    echo "=== 选择语言 / Select language ==="
    echo "  1. 简体中文"
    echo "  2. English"
    _c=$(ask 1 2)
    [ "$_c" = quit ] && exit 0
    [ "$_c" = "1" ] && LANG_CODE="zh-CN" || LANG_CODE="en"
fi

if [ "$STATUS" = "1" ]; then
    if [ ! -f "$STATE_FILE" ]; then
        echo "  $(t status_none)"
    else
        echo "=== $(t status_title) ==="
        for _k in model port pid base_url started_at phase; do
            printf '  %-10s: %s\n' "$_k" "$(read_state_field "$_k")"
        done
        _sport=$(read_state_field port)
        case "$_sport" in ''|*[!0-9]*) _sport="$PORT" ;; esac
        if curl -sf --max-time 3 "http://127.0.0.1:$_sport/health" >/dev/null 2>&1; then
            echo "  health    : ok"
        else
            echo "  health    : unavailable (stopped)"
        fi
    fi
    exit 0
fi
if [ "$STOP" = "1" ]; then stop_service; exit 0; fi

printf '\n========================================\n'
printf '  %s\n' "$(t title)"
printf '========================================\n\n'
show_env

OFFLINE_PACKAGE_ARG="$OFFLINE_PACKAGE"
LIST=$(mktemp)
trap cleanup_all EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

FLOW_DONE=0
A=""
while [ "$FLOW_DONE" = "0" ]; do
    OFFLINE_PACKAGE="$OFFLINE_PACKAGE_ARG"
    OFFLINE_DIR=""
    _mdir=""
    USE_SPLIT=0
    TENSOR_SPLIT=""

    GPU_ALL=$(detect_gpu)
    GPU_LINE=$(printf '%s\n' "$GPU_ALL" | head -1)
    GPU_NAME=$(printf '%s' "$GPU_LINE" | cut -d'|' -f2)
    GPU_VRAM=$(printf '%s' "$GPU_LINE" | cut -d'|' -f3)
    case "$GPU_VRAM" in ''|*[!0-9]*|0)
        echo "  未检测到可用 GPU 显存，拒绝按虚构显存容量规划。"; cleanup_all; exit 1 ;;
    esac
    GPU_COUNT=$(printf '%s\n' "$GPU_ALL" | grep -c '|CUDA$' 2>/dev/null || true)
    case "$GPU_COUNT" in ''|*[!0-9]*) GPU_COUNT=0 ;; esac

    if [ "$NON_INTERACTIVE" = "1" ]; then
        _m=1
        [ -z "$OFFLINE_PACKAGE" ] && OFFLINE_PACKAGE="$PROJECT_ROOT"
    else
        echo ""
        echo "=== $(t install_mode) ==="
        echo "  1. $(t offline_package)"
        echo "  2. $(t mode_online)"
        printf '  q. %s\n' "$(t quit)"
        _m=$(ask 1 2)
        [ "$_m" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
        [ "$_m" = back ] && continue
    fi

    if [ "$_m" = "1" ]; then
        OFFLINE_DIR="$OFFLINE_PACKAGE"
        if [ -z "$OFFLINE_DIR" ] && [ "$NON_INTERACTIVE" != "1" ]; then
            _defdir="$PROJECT_ROOT"
            while :; do
                printf '  %s [default: %s] (b=%s, q=%s): ' "$(t offline_package_prompt)" "$_defdir" "$(t back)" "$(t quit)"
                if ! IFS= read -r _inDir; then echo "$(t cancelled)"; cleanup_all; exit 0; fi
                case "$_inDir" in
                    q|Q) echo "$(t cancelled)"; cleanup_all; exit 0 ;;
                    b|B) OFFLINE_DIR=""; break ;;
                    "") _inDir="$_defdir" ;;
                esac
                if [ -d "$_inDir" ]; then OFFLINE_DIR="$_inDir"; break; fi
                echo "  $(t model_none)" >&2
            done
        fi
        if [ -z "$OFFLINE_DIR" ] || [ ! -d "$OFFLINE_DIR" ]; then
            echo "  $(t model_none)"
            if [ "$NON_INTERACTIVE" = "1" ]; then cleanup_all; exit 1; fi
            continue
        fi
    fi

    : > "$LIST"
    if [ "$_m" = "1" ]; then
        _mdir="$OFFLINE_DIR/models"
        [ -d "$_mdir" ] || _mdir="$OFFLINE_DIR"
        echo "  $(t model_path): $_mdir"
        "$LLM_TOOL" models --dir "$_mdir" > "$LIST"
        if [ ! -s "$LIST" ]; then
            echo "  $(t model_none)"
            if [ "$NON_INTERACTIVE" = "1" ]; then cleanup_all; exit 1; fi
            continue
        fi
    else
        "$LLM_TOOL" models --catalog "$CATALOG_MODELS" > "$LIST"
        if [ ! -s "$LIST" ]; then
            echo "  $(t model_none)"
            if [ "$NON_INTERACTIVE" = "1" ]; then cleanup_all; exit 1; fi
            continue
        fi
    fi

    GPU_VRAM_CUR="$GPU_VRAM"
    if [ "$GPU_COUNT" -gt 1 ] && [ "$NON_INTERACTIVE" != "1" ]; then
        echo ""
        echo "=== $(t multi_title) ==="
        echo "  $(t multi_found "$GPU_COUNT")"
        printf '%s\n' "$GPU_ALL" | grep '|CUDA$' | while IFS='|' read -r _gi _gn _gm _gd _gb; do
            printf '    [%s] %s  %s MB\n' "$_gi" "$_gn" "$_gm"
        done
        echo "  1. $(t multi_single)"
        echo "  2. $(t multi_combine)"
        printf '  b. %s\n' "$(t back)"
        printf '  q. %s\n' "$(t quit)"
        _mc=$(ask 1 2)
        [ "$_mc" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
        [ "$_mc" = back ] && continue
        [ "$_mc" = "2" ] && USE_SPLIT=1
    fi
    if [ "$USE_SPLIT" = "1" ]; then
        GPU_VRAM_CUR=$(printf '%s\n' "$GPU_ALL" | awk -F'|' '$5=="CUDA" && $3>0 {s+=$3} END {print s+0}')
        TENSOR_SPLIT=$(printf '%s\n' "$GPU_ALL" | awk -F'|' '$5=="CUDA" && $3>0 {v[n++]=$3; if(min==""||$3<min)min=$3} END{s=""; for(i=0;i<n;i++){r=int(v[i]/min+0.5); if(r<1)r=1; s=s (i?",":"") r} print s}')
    fi
    BUDGET=$(vram_budget "$GPU_VRAM_CUR")

    MODEL_LINE=""
    if [ "$NON_INTERACTIVE" = "1" ]; then
        if [ -n "$MODEL_NAME" ]; then
            MODEL_LINE=$(awk -F'\t' -v m="$MODEL_NAME" '$1==m || $6==m {print; exit}' "$LIST")
            [ -z "$MODEL_LINE" ] && MODEL_LINE=$(awk -F'\t' -v m="$MODEL_NAME" 'index($1,m)>0 {print; exit}' "$LIST")
        else
            MODEL_LINE=$(awk -F'\t' -v vr="$GPU_VRAM_CUR" 'NR==1 {print; next}' "$LIST")
            if [ "$GPU_VRAM_CUR" -gt 0 ] 2>/dev/null; then
                while IFS= read -r _cand; do
                    _cpath=$(printf '%s' "$_cand" | cut -f8)
                    if [ -n "$_cpath" ] && [ -f "$_cpath" ]; then
                        _poff=$(decide_plan "$_cpath" "$GPU_VRAM_CUR" | cut -d'|' -f3)
                        if [ "$_poff" = "full" ]; then MODEL_LINE="$_cand"; break; fi
                    fi
                done < "$LIST"
            fi
            [ -z "$MODEL_LINE" ] && MODEL_LINE=$(head -n 1 "$LIST")
        fi
        [ -z "$MODEL_LINE" ] && { echo "  未找到指定模型：$MODEL_NAME"; cleanup_all; exit 1; }
        echo "  [非交互模式] 已选模型：$(printf '%s' "$MODEL_LINE" | cut -f1)"
    else
        while [ -z "$MODEL_LINE" ]; do
            V=$(select_vendor "$LIST")
            [ "$V" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
            [ "$V" = back ] && break
            MODEL_LINE=$(select_model "$LIST" "$V" "$GPU_VRAM_CUR")
            [ "$MODEL_LINE" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
            [ "$MODEL_LINE" = back ] && MODEL_LINE=""
        done
        [ -z "$MODEL_LINE" ] && continue
    fi

    MODEL_NAME=$(printf '%s' "$MODEL_LINE" | cut -f1)
    MODEL_MB=$(printf '%s' "$MODEL_LINE" | cut -f2)
    MODEL_QUANT=$(printf '%s' "$MODEL_LINE" | cut -f3)
    MODEL_FILE=$(printf '%s' "$MODEL_LINE" | cut -f6)
    MODEL_REPO=$(printf '%s' "$MODEL_LINE" | cut -f7)

    PARTIAL_CONFIRMED=0
    if [ "$_m" != "1" ]; then
        _scap=$(( (BUDGET - 768) * 6 / 10 ))
        if [ "$MODEL_MB" -gt "$_scap" ]; then
            if confirm_partial_use "size ${MODEL_MB}MB exceeds conservative cap ${_scap}MB"; then
                PARTIAL_CONFIRMED=1
            else
                echo "  $(t cancelled)"; cleanup_all; exit 0
            fi
        fi
    fi

    _allow_dl=0
    if [ "$_m" != "1" ] && [ "$NON_INTERACTIVE" != "1" ] && [ "$DRY_RUN" != "1" ]; then _allow_dl=1; fi
    SERVER=$(ensure_runtime "$OFFLINE_DIR" "$_allow_dl")
    if [ -z "$SERVER" ]; then
        if [ "$DRY_RUN" = "1" ]; then
            echo "  $(t runtime_missing_warn)" >&2
            SERVER="llama-server"
        else
            echo "  $(t server_missing)" >&2; cleanup_all; exit 1
        fi
    fi

    MODEL_PATH=""
    if [ "$_m" = "1" ]; then
        MODEL_PATH=$(printf '%s' "$MODEL_LINE" | cut -f8)
        [ -z "$MODEL_PATH" ] && MODEL_PATH="$_mdir/$MODEL_NAME"
    else
        MODEL_PATH=$(ensure_model "$MODEL_NAME" "$MODEL_FILE" "$MODEL_REPO" "$MODEL_MB" "$MODELS_DIR")
        if [ -z "$MODEL_PATH" ]; then
            echo "  $(t model_missing)"
            if [ "$NON_INTERACTIVE" = "1" ]; then cleanup_all; exit 1; fi
            continue
        fi
    fi

    echo ""
    echo "=== $(t toolchain_title) ==="
    echo "  $(t toolchain_skip "$SERVER")"

    PLAN=$(decide_plan "$MODEL_PATH" "$GPU_VRAM_CUR" "$CTX_OVERRIDE")
    IFS='|' read -r FEAS RATIO OFFLOAD KV CTX REASON <<EOF
$PLAN
EOF
    if [ "$FEAS" != "1" ]; then
        echo "  $(t plan_cannot): $REASON"
        if [ "$NON_INTERACTIVE" = "1" ]; then cleanup_all; exit 1; fi
        continue
    fi
    if [ "$OFFLOAD" != "full" ] && [ "$PARTIAL_CONFIRMED" != "1" ]; then
        if confirm_partial_use "$REASON"; then PARTIAL_CONFIRMED=1; else
            echo "  $(t cancelled)"
            if [ "$NON_INTERACTIVE" = "1" ]; then cleanup_all; exit 1; fi
            continue
        fi
    fi

    A=""
    while [ -z "$A" ]; do
        NGL=99; case "$OFFLOAD" in partial) NGL=auto ;; cpu) NGL=0 ;; esac
        KV_LC=$(printf '%s' "$KV" | tr 'A-Z' 'a-z')
        echo ""
        echo "=== $(t plan_title) ==="
        printf '  %s: %s\n' "$(t plan_gpu)" "$GPU_NAME"
        printf '  %s: %s MB (usable %s MB)\n' "$(t plan_vram)" "$GPU_VRAM_CUR" "$BUDGET"
        printf '  %s: %s MB\n' "$(t plan_model_size)" "$MODEL_MB"
        printf '  %s: %s\n' "$(t plan_ratio)" "$RATIO"
        case "$OFFLOAD" in
            full) printf '  %s: %s\n' "$(t plan_offload)" "$(t offload_full)" ;;
            partial) printf '  %s: %s\n' "$(t plan_offload)" "$(t offload_partial)" ;;
            *) printf '  %s: %s\n' "$(t plan_offload)" "$(t offload_cpu)" ;;
        esac
        printf '  %s: %s\n' "$(t plan_ctx)" "$CTX"
        printf '  %s: %s\n' "$(t plan_kv)" "$KV"
        echo "  $(t plan_reason):"
        echo "    - $REASON"

        echo ""
        echo "=== $(t summary_title) ==="
        echo "  1. $(t execute_now)"
        echo "  2. $(t dry_run_only)"
        echo "  3. $(t custom_title)"
        printf '  b. %s\n' "$(t back)"
        printf '  q. %s\n' "$(t quit)"
        if [ "$DRY_RUN" = 1 ]; then A=2; elif [ "$EXECUTE" = 1 ] || [ "$NON_INTERACTIVE" = 1 ]; then A=1; else A=$(ask 1 2 3); fi
        [ "$A" = quit ] && { echo "$(t cancelled)"; cleanup_all; exit 0; }
        [ "$A" = back ] && break
        if [ "$A" = "3" ]; then
            edit_plan
            if [ "$OFFLOAD" != "full" ] && [ "$PARTIAL_CONFIRMED" != "1" ]; then
                if confirm_partial_use "custom plan changed to non-full offload"; then
                    PARTIAL_CONFIRMED=1
                else
                    echo "  $(t cancelled)"; cleanup_all; exit 0
                fi
            fi
            A=""
        fi
    done
    [ "$A" = back ] && continue
    FLOW_DONE=1
done

TS_ARG=""
[ -n "$TENSOR_SPLIT" ] && TS_ARG=" --tensor-split $TENSOR_SPLIT"
NGL=99; case "$OFFLOAD" in partial) NGL=auto ;; cpu) NGL=0 ;; esac
KV_LC=$(printf '%s' "$KV" | tr 'A-Z' 'a-z')

if [ "$A" = "2" ]; then
    echo ""
    echo "=== DRY RUN ==="
    echo "  \"$SERVER\" -m \"$MODEL_PATH\" -c $CTX -ngl $NGL --cache-type-k $KV_LC --cache-type-v $KV_LC --flash-attn on --parallel 1$TS_ARG --host 127.0.0.1 --port $PORT"
    cleanup_all; exit 0
fi

if [ ! -f "$SERVER" ]; then echo "  $(t server_missing)"; cleanup_all; exit 1; fi
if [ ! -f "$MODEL_PATH" ]; then echo "  $(t model_missing)"; echo "    $(t model_missing_hint "$MODEL_PATH")"; cleanup_all; exit 1; fi

# Port conflict pre-check before touching state.json or interface files.
if curl -sf --max-time 1 "http://127.0.0.1:$PORT/health" >/dev/null 2>&1; then
    echo "  $(t port_busy "$PORT")"
    cleanup_all; exit 1
fi

mkdir -p "$ROOT/out"
LOG="$ROOT/out/server-$(date +%Y%m%d-%H%M%S).log"
echo "  $(t starting)"
"$SERVER" -m "$MODEL_PATH" -c "$CTX" -ngl "$NGL" --cache-type-k "$KV_LC" --cache-type-v "$KV_LC" --flash-attn on --parallel 1 $TS_ARG --host 127.0.0.1 --port "$PORT" > "$LOG" 2>&1 &
PID=$!
STATE_ACTIVE=1
STATE_STARTED_AT=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
STATE_PHASE=starting
STATE_REASON=""
STATE_CHECKED_AT=""
CHECKS_JSON="[]"
STATE_STOPPED=false

on_exit() {
    if [ "${STATE_ACTIVE:-0}" = "1" ]; then
        [ -n "${PID:-}" ] && kill "$PID" 2>/dev/null || true
        if [ -f "$STATE_FILE" ]; then
            sed -e 's/"stopped":false/"stopped":true/' \
                -e 's/"phase":"starting"/"phase":"stopped"/' \
                "$STATE_FILE" > "$STATE_FILE.tmp.$$" 2>/dev/null && mv -f "$STATE_FILE.tmp.$$" "$STATE_FILE"
        fi
        STATE_ACTIVE=0
    fi
    cleanup_all
}
trap on_exit EXIT

echo "  pid=$PID log=$LOG"
TIMEOUT_SEC="${LLM_DEPLOY_START_TIMEOUT:-300}"
case "$TIMEOUT_SEC" in ''|*[!0-9]*|0) TIMEOUT_SEC=300 ;; esac
write_state

if [ -f "$INTERFACE_FILE" ]; then rm -f "$INTERFACE_FILE"; fi

echo "  $(t waiting_ready "$TIMEOUT_SEC")"
_deadline=$(( $(date +%s) + TIMEOUT_SEC ))
READY=0
while [ "$(date +%s)" -lt "$_deadline" ]; do
    if ! kill -0 "$PID" 2>/dev/null; then break; fi
    if curl -sf --max-time 5 "http://127.0.0.1:$PORT/health" 2>/dev/null | grep -Eq '"status"[[:space:]]*:[[:space:]]*"ok"'; then
        READY=1
        break
    fi
    sleep 2
done
if [ "$READY" != "1" ]; then
    if [ -s "$LOG" ]; then
        echo "  $(t log_tail)"
        tail -n 20 "$LOG" 2>/dev/null | sed 's/^/    /'
    fi
    STATE_PHASE=failed; STATE_REASON="$(t not_ready "$TIMEOUT_SEC")"; STATE_STOPPED=true; write_state
    exit 1
fi

CHECK_RESULT="$LOG.check.json"
"$LLM_TOOL" selfcheck --base-url "http://127.0.0.1:$PORT" --model-path "$MODEL_PATH" --context "$CTX" --result-file "$CHECK_RESULT"
CHECK_RC=$?
if [ -f "$CHECK_RESULT" ]; then
    CHECKS_JSON=$(sed -n 's/^[^{]*{.*"checks":\(\[.*\]\)}[[:space:]]*$/\1/p' "$CHECK_RESULT" | head -n 1)
    [ -z "$CHECKS_JSON" ] && CHECKS_JSON="[]"
    _ct=$(tr -d '\r\n' < "$CHECK_RESULT" | sed -n 's/.*"checked_at":"\([^"]*\)".*/\1/p')
    STATE_CHECKED_AT="${_ct:-$(date -u '+%Y-%m-%dT%H:%M:%SZ')}"
fi
if [ "$CHECK_RC" != "0" ] || ! head -c 12 "$CHECK_RESULT" 2>/dev/null | grep -q '"ok":true'; then
    STATE_PHASE=failed; STATE_REASON="selfcheck failed"; STATE_STOPPED=true; write_state
    exit 1
fi

STATE_PHASE=ready
STATE_REASON=""
STATE_STOPPED=false
write_state
mkdir -p "$INTERFACE_DIR"
printf '{"base_url":"http://127.0.0.1:%s","port":%s,"api_key":"","model":"%s","sampling":{"temperature":0,"top_p":1.0,"seed":0},"openai_compatible":true,"chat_path":"/v1/chat/completions","models_path":"/v1/models"}\n' "$PORT" "$PORT" "$(json_escape "$MODEL_NAME")" > "$INTERFACE_FILE.tmp.$$"
mv -f "$INTERFACE_FILE.tmp.$$" "$INTERFACE_FILE"
echo "  $(t interface_written "$INTERFACE_FILE")"
echo "  $(t state_written "$STATE_FILE")"

echo ""
echo "  base_url : http://127.0.0.1:$PORT/v1"
echo "  model    : $MODEL_NAME"
echo "  stop     : $0 --stop"
echo "  $(t done)"
wait $PID
