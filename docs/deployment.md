# 部署手册

> 本文件是部署参数、估算、自检与离线包规则的唯一说明；验收性能门限见 [acceptance.md](acceptance.md)。

## 1. 入口与参数

- Windows：`deploy\START.bat`（或离线包根目录 `START.bat`，实际调用同目录 `deploy.ps1` 并透传所有命令行参数；无参数双击结束时 `pause` 保留窗口）。
- Linux/macOS：`deploy/start.sh`（离线包根目录 `start.sh` 包装器会自动传入 `--package=<包根>`）。

| `start.sh` | `deploy.ps1` | 说明 |
|---|---|---|
| `--execute` | `-Execute` | 交互选择完后直接启动，跳过方案确认提问 |
| `--dry-run` | `-DryRun` | 只打印方案与启动命令，不启动进程（本机缺 `llama-server` 运行时也可预览） |
| `--lang=zh-CN\|en` | `-UiLang zh-CN\|en` | 界面语言（优先级高于 `LLM_DEPLOY_LANG`） |
| `--models=DIR` | — | 仅 Unix：在线模式模型下载目录及「已部署」标记检查目录（离线扫描目录由 `--package` 或交互输入决定） |
| `--package=DIR` | `-OfflinePackage DIR` | 离线部署包目录；不传时默认使用当前项目根/包根目录 |
| `--context=N` | `-ContextOverride N` | 上下文长度覆盖（默认 `0` 为自动方案；不超过模型训练 `context_length`） |
| — | `-Parallel N` | 服务槽位数（默认 `1`；使用多槽时请与 `assess` 的 `--parallel` 保持一致） |
| `--non-interactive` | `-NonInteractive` | 无人值守：不弹语言/模式/菜单/确认提示，不读 stdin，只用本地离线文件，绝不联网下载 |
| `--model=NAME` | `-ModelName NAME` | 模型选择（先按文件名精确匹配再子串匹配）；非交互不填时优先选第一个全量可装的模型 |
| `--allow-partial` | `-AllowPartial` | 非交互模式下显式授权非全量（部分卸载/CPU）部署；未给则拒绝并非零退出 |
| `--status` | `-Status` | 查看 `state.json` 状态并探测 `/health`（不弹语言菜单） |
| `--stop` | `-Stop` | 停止记录的服务（只停经校验进程名为 `llama-server` 的 PID，不弹语言菜单） |
| `--verify` | `-Verify` | 对已运行服务执行 10 题固定题集回归冒烟（不改动服务状态） |
| `--verify --save-baseline` | `-Verify -SaveBaseline` | 将本次回归冒烟结果保存为基线 |

`--save-baseline` / `-SaveBaseline` 只能配合 `--verify` / `-Verify` 使用。

## 2. 环境变量与数据清单

| 变量 | 说明 |
|---|---|
| `LLM_DEPLOY_PORT` | 服务端口，默认 `8080` |
| `LLM_DEPLOY_LANG` | 默认语言（`zh-CN` 或 `en`）；设置后跳过语言选择菜单 |
| `LLM_DEPLOY_START_TIMEOUT` | 部署脚本等待 `/health` 就绪的秒数，默认 `300` |
| `MODELS_DIR` | Unix 在线模式模型下载目录（默认项目根 `models/`） |
| `HTTPS_PROXY` / `HTTP_PROXY` | 模型/运行时下载读取的系统代理变量（工具从不自行开启或修改代理配置） |

- `deploy/catalog_models.tsv`：在线候选模型清单（列：`name / file / sizeMB / quant / param / vendor / repo`）。`llm-tool models` 会过滤 `repo` 为空或不含 `/` 的无效行。
- `deploy/catalog_runtime.tsv`：可下载运行时清单（列：`platform / component / url / size / sha256 / dest`），下载解压前强制校验文件大小和 SHA-256。

## 3. 交互流程与菜单返回

语言（未设语言环境变量时）→ 环境检测 → 安装方式（离线/在线）→（离线包目录输入）→ 模型列表 →（多显卡选择，如有）→ 厂商 → 型号 → 运行时与模型准备 → 静态方案与确认 → 启动与自检。

- 离线包目录提示会显示默认路径（当前包根或项目根），直接回车采用；输入 `b` 返回安装方式，输入 `q` 退出。目录无效时提示并重新询问，不闪退。
- **`b` 返回层级**：厂商选择或方案确认页按 `b` 直接回到「安装方式」；型号选择按 `b` 回厂商选择；自定义方案按 `b` 回方案确认；多显卡选择按 `b` 回安装方式。
- 模型列表、稳定排序和厂商分类统一由 Go `llm-tool models` 提供，Windows 与 Unix 分组结果一致（例如小写开头的 `deepseek-...` 也归为 `DeepSeek`）。
- Windows 优先使用 `deploy/bin/llm-tool-windows-<arch>.exe` 等预编译二进制；源码目录缺失时 `deploy.ps1` 自动调用一次 `tools/build_llmtool.ps1` 构建（`-NonInteractive`/`-DryRun` 下透传 `-NonInteractive`，未找到 Go 工具链则报错；交互模式下构建脚本可引导下载便携 Go 到 `cache/toolchains/go` 或手动指定 `go.exe`）。仍不可用导致模型列表为空时给出明确提示。
- 每次返回重选会重置所选模型和部分卸载确认状态，不沿用上一次的选择。

## 4. 静态显存估算（Go `llm-tool plan`）

`deploy.ps1` 与 `start.sh` 的默认方案与自定义重算都调用 `llm-tool plan`（无脚本内第二套算法）。估算只读总硬件容量和 GGUF 元数据，不读当前空闲显存：

- **GPU 预算** = 总显存 − `max(18% × 总显存, 1536 MiB)`；**RAM 预算** = 总物理内存 − `max(25% × 总内存, 2048 MiB)`。
- **固定运行时预留**：GPU 侧 `768 MiB`；CPU 侧附加 `512 MiB`。
- **需求** = 权重（文件大小）+ KV cache + 运行时余量。KV 按 `head_count_kv`、`key_length`/`value_length`（缺省回退 `ceil(embedding_length/head_count)`）、`full_attention_interval` 和上下文计算；若 `head_count_kv` 为逐层数组（非注意力层为 0），按各层非零值直接求和，不重复折算间隔。
- **自动档位**：按固定优先级顺序尝试，选择第一个能全量进显存的档位（超出 `32768` 的候选上限自动截到 `min(32768, context_length)`）：
  `F16@32K` → `Q8_0@32K` → `Q8_0@16K` → `Q8_0@8K` → `Q4_0@16K` → `Q4_0@8K`。预算增大只会选到同等或更高优先级的档位。
- **自定义方案**：修改 KV（`F16`/`Q8_0`/`Q4_0`）、上下文（8K–128K 或自定义 token 数）或卸载方式（`full`/`partial`/`cpu`）后立即调 `llm-tool plan` 重算 KV 体积、需求与可行性；显式上下文不超过模型训练 `context_length`（如支持 128K/256K 的模型可用 64K/128K，但必须装得下）。超预算方案在确认页会被拦截，不可直接执行。
- **可行性与警告**：全量需求 ≤ GPU 预算判为 `full`（`Feasible=true`）；全量放不下时按 RAM 预算判定 `partial`/`cpu` 是否可行（`Feasible=true` 但 `Offload != full`）。非全量方案交互模式必须输入 `YES`（N 或回车取消），非交互必须加 `-AllowPartial` / `--allow-partial`；连 RAM 预算也放不下（`Feasible=false`）则拒绝部署。

## 5. 运行时与模型准备、下载校验

- **运行时查找顺序**（离线/非交互只查本地不下载）：离线包目录与项目根下的 `runtime/bundled` → `runtime/<平台>-{cuda,vulkan,cpu}` → `cache/llama-*` 缓存目录 → 递归一层匹配 `llama-server`（兼容 zip 多套一层目录）。Windows 查找 `.exe`。
- **自动下载**（仅限交互在线模式）：本机无运行时才按 `catalog_runtime.tsv` 下载 `.zip`（Windows）或 `.tar.gz`（Unix）到目标目录下固定的 `<压缩包名>.part`，校验字节大小与 SHA-256 后才解压并删除压缩包。Windows `deploy.ps1` 下载前会打印引擎版本、来源地址、目标目录、压缩包数量与总大小，并逐包显示 `[i/n]` 进度；下载中断保留 `.part` 供续传，校验或解压失败删除该损坏包。
- **模型准备**（仅交互在线模式下载缺失模型）：按 `hf-mirror.com` → `huggingface.co` 顺序下载到目标文件同目录的固定 `<目标名>.part`（冲突另存为 `<目标名>.catalog.part`），通过 `curl -C -` 断点续传；中断、取消或退出后保留 `.part`，下次在线部署自动接着下载。仅当下载完成但校验失败（GGUF 魔数或大小 ±2% 不符、运行时大小/SHA-256 不符）时删除损坏的 `.part` 重下，校验通过后改名到正式路径（运行时解压后删除 `.part`）。
- **同名异源保护**：本地已有同名 GGUF 但大小与清单不符时绝不覆盖，提供三个选项：`1` 保留使用本地文件、`2` 下载清单版另存为 `<名称>.catalog`、`b` 返回上级。

## 6. 启动、自检与状态文件

- **启动前检查**：检查端口占用（`deploy.ps1` 用 TCP 探测，`start.sh` 探测 `/health`）。若端口已被占用或已有服务响应，拒绝启动且**不覆盖现有 `state.json`**。
- **进程启动与安全**：
  - Windows：用 `ProcessStartInfo` 直接启动 `llama-server.exe`（不经 `cmd /c` 拼接，含空格或中文路径均正常），参数按 Windows C 运行时规则独立引号转义，并绑定 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` Job Object。stdout/stderr 异步写入 UTF-8 日志文件。关闭窗口或异常退出时由系统只清理本服务进程树，不影响其他程序启动的 `llama-server`。
  - Unix：直接后台执行 `"$SERVER" ... > "$LOG" 2>&1 &`，记录本体 `$!` PID；`EXIT`/`INT`/`TERM`/`HUP` trap 只清理自身启动的 PID 并更新状态。
- **就绪等待与自检**：部署脚本先轮询 `GET /health`（2 秒间隔，超时 `LLM_DEPLOY_START_TIMEOUT` 默认 300 秒），通过后运行 Go `llm-tool selfcheck`（`selfcheck.ps1`/`selfcheck.sh` 为同接口薄壳）执行严格 JSON 解析的 6 项检查：

| id | 通过条件 |
|---|---|
| `props` | `GET /props` 返回 HTTP 200 且是合法 JSON 对象 |
| `model_path` | `/props.model_path` 与所选文件规范化绝对路径一致（Windows 忽略大小写） |
| `n_ctx` | `default_generation_settings.n_ctx` 等于所选上下文 |
| `chat_template` | `/props.chat_template` 非空 |
| `models_loaded` | `/v1/models` 的 `data` 非空，且 `data[0]` 的 `meta` 非 null、`id` 非空 |
| `chat_smoke` | 发送 `hi`（`max_tokens:1, temperature:0, seed:0, top_p:1, enable_thinking:false`）返回 HTTP 200、`choices[0].message` 为对象且 `finish_reason` 非空 |

- **结果与失败处理**：6 项全过退出码 `0`，否则 `1`。失败时停掉本次服务并记录 `phase: "failed"` 和 `failed_reason`，不写接口配置；没有 `WARN` 中间态。只有全过才写 `phase: "ready"` 和 `config/service_interface.json`。
- **文件编码与字段**：`deploy/state.json` 与 `config/service_interface.json` 均为 **UTF-8 无 BOM**，且非 ASCII 字符转义为 `\uXXXX`（纯 ASCII 安全 JSON，任何代码页读取均不乱码）。`state.json` 含 `model / model_path / port / pid / base_url / log / started_at / platform / stopped / phase / failed_reason / checked_at / checks / ctx / kv / ngl / offload / parallel`；`base_url` 统一为服务根地址（如 `http://127.0.0.1:8080`，不带 `/v1`），`service_interface.json` 另附 `chat_path: "/v1/chat/completions"`。

## 7. 固定题集回归冒烟（`verify`）

`deploy.ps1 -Verify` / `start.sh --verify` 调用 `verify.ps1` / `verify.sh`（薄壳）→ Go `llm-tool verify`（`tools/llmtool/verify.go`）。它只检测固定题集的退化，**不是模型能力/质量基准**，不能代替正式验收。

- 任务文件：`deploy/smoke_tasks.psv`（列：`id|max_tokens|match|pattern|prompt`，`suite=1`，共 10 题；`match` 支持 `equals`/`contains`/`regex`）。发送参数为 `temperature:0, seed:0, top_p:1, stream:false, enable_thinking:false`。
- 判定在 JSON 解码后的真实文本上进行（Windows 与 Unix 完全一致）：`equals` 去首尾空白/引号/反引号/句点后不区分大小写比较（不删内部空格）；`contains` 不区分大小写子串；`regex` 忽略大小写正则。
- 模型与基线标识：按 `/props.model_path` 对应模型文件 SHA-256 存于 `deploy/baselines/<hash>.tsv`，基线 `schema=2` 记录 `build_info / n_ctx / chat_template_sha256 / tasks_sha256`（题集文件哈希）及各题通过状态。任一环境字段（含已有的 `tasks_sha256`）不一致时报 `environment-mismatch` 不比较。
- 基线保护：有请求错误（含 HTTP 200 非 JSON 或缺 `choices[0].message`）拒绝保存并退出 `1`；覆盖已有基线时若本次未全过，默认拒绝（需向 `llm-tool verify` 显式传 `--allow-failed-baseline` 才强制）。写入采用原子替换。
- 退出码：`0` 无回归候选（含无基线或环境不一致的正常完成）；`3` 发现「基线通过、本次不通过」的回归候选；`1` 执行错误或拒绝覆盖。报告写入 `deploy/out/verify-<时间>.json`（UTF-8 无 BOM）。

## 8. 离线包与 `pack` 打包

- 普通离线目录只需 `models/` 和 `runtime/`（含 `llama-server` 及依赖库/DLL）。
- 自包含离线包由 `llm-tool pack` 生成（先在构建机跑 `tools/build_llmtool.ps1` 生成 `deploy/bin/` 二进制）：

```powershell
.\deploy\bin\llm-tool.exe pack --out D:\bundle\llama-kit --models "Qwen3.5-0.8B,Qwen3.5-4B" --runtime-dir <llama.cpp目录>
```

- `pack` 前置硬校验（任一不满足立即失败且**不写任何文件**）：`--out` 不存在或为空；二进制目录下 5 个平台 `llm-tool` 文件齐全（默认 `deploy/bin`，可用 `--bin-dir <目录>` 指定其他预编译二进制目录）；`--runtime-dir` 存在且含 `llama-server`；每个 `--models` 过滤词至少命中一个 GGUF；`--out` 与 `--runtime-dir` 路径互不包含（防递归自复制）。
- 写盘失败自动回滚本次写入的文件（原本不存在的 `--out` 整体删除，原已存在的空目录恢复为空）。复制二进制和 ELF/脚本时自动带上可执行权限，根 `START.bat` 用 CRLF、根 `start.sh` 用 LF。
- 离线包内布局（文档链接自洽，拷到目标机即可直接看手册）：

```text
START.bat / start.sh   # 一键入口（start.sh 自动带 --package=<包根>）
README.md / docs/      # 主 README 与部署/验收/历史手册
models/                # 选入的 GGUF
runtime/bundled/       # llama-server 及依赖库
deploy/                # 薄壳脚本、catalog、smoke_tasks.psv、acceptance/data 数据
  bin/                 # 5 平台 llm-tool 二进制与 llm-tool.exe
```

- **跨平台边界**：`llm-tool` 本身跨平台免依赖，但 `llama-server` 是 OS/硬件相关的（Windows CUDA 包不能直接在 Linux 跑）。给 Linux/macOS 或其他后端打包时，把 `--runtime-dir` 指向对应平台的 `llama.cpp` 构建目录即可；NVIDIA 目标机还需兼容的驱动版本。

## 作者

- **Author**: yinlb (yinlb3@foxmail.com)

Last Updated: 2026-12-24
