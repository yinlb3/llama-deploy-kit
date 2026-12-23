# 本地大模型部署验收规范与基准测试

版本：2.1（2026-12-22，yinlb）

> 本文件是验收门限、判定规则和指标口径的**唯一权威定义**。部署参数、静态估算细节和启动自检见 [deployment.md](deployment.md)。门限数值阈值未经用户明确指定不得修改。

`selfcheck` 只核对「服务是否按请求启动」，`verify` 只做固定题集回归冒烟；两者都不是模型交互准入验收。

准入只有两关：**下载前静态全量显存筛选 + 下载后统一实测门槛**，两关都过才算「交互合格」。

## 1. 参考依据

- **MLPerf Inference**：数据集 + 质量目标、按场景发压、吞吐/延迟约束与合规检查（<https://mlcommons.org/benchmarks/inference-datacenter/>）。
- **llama.cpp `llama-bench`**：pp / tg 测试与多次重复中位数（<https://github.com/ggml-org/llama.cpp>）。
- **GenAI-Perf / NIM Metrics / vLLM Bench**：TTFT、ITL/TPOT、端到端延迟与输出吞吐口径；跨工具比较必须先对齐测量点。

## 2. 第一关：下载前静态筛选

静态估算公式见 [deployment.md](deployment.md) 第 4 节。要点：显存预算为总显存减固定预留（参考工作站 8192 MiB 显存对应预算 **6656 MiB**），需求为权重 + KV + 运行时 `768 MiB`。

- **默认推荐/交互合格候选**必须 `Offload = full`（需求 ≤ GPU 预算）。
- 只能部分卸载或仅 CPU 的模型不推荐交互；用户执意选择时先显示黄色警告（说明溢出层在内存/CPU 运行导致加载、首字与生成变慢），要求输入 **YES** 二次确认，N 或空回车取消。
- 在线候选在下载前文件大小未知 GGUF 层数，先用保守尺寸上限预筛 `sizeMB ≤ 0.6 × (预算 − 768)`，超上限同样先警告 + `YES` 确认再下载，下载后用精确 `llm-tool plan` 复核。

## 3. 第二关：实测门限（llm-tool assess）

| 层 | 内容与方法 | 通过条件（阈值） |
|---|---|---|
| A. 部署与接口契约 | `llm-tool assess` 检查 `/health`、`/props`、模型路径、`n_ctx`、`chat_template`、`total_slots`、`/v1/models`（带 meta）、流式与非流式聊天、`config/service_interface.json` 一致性 | 全部必选检查通过 |
| B. 官方参数对齐 | 部署参数对照 `llama-server --help`（含 KV `allowed values` 校验），并用 `/props` 可观测值（`model_path`/`n_ctx`/`total_slots`）与同端口 `state.json` 部署记录核对（不拿 bench 参数冒充服务端参数，不限定 CUDA 后端） | 参数合法、可观测值一致 |
| C. 推理内核 | `llama-bench` 全量默认 `-p 512 -n 128,512 -d 0,4096 -r 5`；部分卸载历史对照用 `-fitt 512 -r 3 -d 0`（不作为准入证据） | **中位数 `pp512 ≥ 300 t/s` 且 `tg128 ≥ 30 t/s`** |
| D. 并发负载 | 流式 chat，默认并发档按 `/props.total_slots` 生成 `[1, 2×slots, 4×slots]`（slots=1 时为 1/2/4）；每级 `30` 请求、`max_tokens=128`、`temperature 0 / seed 0 / top_p 1`、关闭 thinking | 每档错误率 = `0`；**并发 1 TTFT p95 ≤ 1000 ms**；**最高自动并发档 TTFT p95 ≤ 5000 ms**；**每个自动并发档输出 ≥ 30 token/s** |
| E. 稳定性 | 默认 `180` 秒、并发 `2`，定期采样 GPU 显存与计算前后 1/3 延迟比（180 秒仅为快速冒烟，正式发布建议 1800–3600 秒） | 错误率 = `0`；**长稳输出 ≥ 30 token/s**；**显存最大增量 ≤ 256 MiB**；**后/前 1/3 p95 延迟比 ≤ 1.5** |
| F. 质量基线（可选） | `--quality-file` 指定本地 JSONL（`question` + GSM8K `answer`，默认前 30 条；`--quality-random --quality-seed 0` 可随机抽样） | **只记录准确率基线，不设准确率门限**；门限仅核对子集请求全部完成 |

### 判定规则（防「假通过」）

- **`overall`（交互合格）**：只有 A–E 五个核心层全部实际执行（`status=completed`）且所有门限通过时为 `true`，进程退出码 `0`。
- **核心层缺失即判失败**：任何 A–E 层被 `--skip-*` 跳过、未运行成功（`not_run`）或执行失败（`failed`）都会生成对应的失败门限，导致 `overall=false`、退出码 `2`（绝不「跳过即 PASS」）。`deployment_ok` 看部署契约/参数/错误率/显存/漂移等 deployment 组，`slo_ok` 看性能门限 slo 组。
- **`quality_ok`**：仅在运行了质量子集时有意义——子集请求全部完成且 `F.quality` 门限通过为 `true`，否则为 `false`；未提供 `--quality-file` 或显式 `--skip-quality` 时为 `null`（Markdown 报告显示 `NOT RUN`），不计入 `overall`。
- 质量子集若提供了 `--quality-file` 但文件不存在、内容为空或请求未全部完成，`F.quality` 门限判失败（不提供质量文件本身不判失败）。准确率高低本身从不作为门限。

### 指标口径

- **TTFT**：请求开始到流中第一个非空 `content` 或 `reasoning_content` 片段的时刻（毫秒）。
- **输出 token 数**：流式请求携带 `stream_options.include_usage=true`，优先取 `usage.completion_tokens`（来源标记 `usage.completion_tokens`）；无 usage 回退时按非空 `content` 分片数 + `reasoning_content` 分片数计数（标记 `chunks_sum`，属近似值）。多行 `data:` 按 SSE 事件规范聚合解析。
- **TPOT / ITL**：`(末 token 时刻 − 首 token 时刻) / (输出 token 数 − 1)`（仅 `tokens > 1` 时给出），首末时刻与 token 计数覆盖同一输出范围。
- **输出 token/s**：成功请求总输出 token 数 / 发压窗口（最早请求开始至最晚请求结束）；**错误率**：失败请求数 / 总请求数（非 200、超时、连接失败、无 finish_reason 均计为错误）。
- **分位数**：nearest-rank，排序后第 `ceil(p/100 × n)` 个值。
- **GPU 遥测**：`nvidia-smi` 查询带超时；可选列返回 `[N/A]` 只置空该列，只要 `memory.used` 可读就保留样本；多卡采样累加所有卡显存。主机完全无 GPU 遥测时，`E.vram_growth` 门限标注「无遥测 N/A」并在 `actual` 中明确显示，不静默删门限。
- **并行槽位**：`--parallel N`（Windows `-Parallel N`）须与服务实际 `total_slots` 一致。`assess` 未显式指定时会自动回退读取 `state.json` 中的端口、`parallel`、`ctx` 与 `kv`（`--bench-ctk/ctv` 默认对齐部署 KV）。

## 4. 命令与参数

```powershell
# Windows 薄壳（直接转发参数与退出码到 Go llm-tool assess）
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\assess.ps1 `
  -ModelPath C:\path\to\model.gguf -Context 32768 -SoakSeconds 180

# 跨平台直接调用预编译 Go 二进制（deploy/bin/）
.\deploy\bin\llm-tool-windows-amd64.exe assess --model-path <file.gguf> --context 32768 --soak-seconds 180
# Linux/macOS: ./deploy/bin/llm-tool-linux-amd64 assess --model-path <file.gguf> --context 32768
```

- 常用参数：`--base-url`（根地址或带 `/v1` 均可，自动归一化）、`--model-path`、`--context`、`--parallel`、`--concurrency`（`auto` 或逗号分隔正整数，非法输入直接报参数错误）、`--requests`、`--max-tokens`、`--timeout`、`--kernel-timeout`、`--soak-seconds`、`--soak-concurrency`、`--quality-file`、`--quality-limit`（正整数或 `-1` 全部，`0` 拒绝）、`--quality-random`、`--quality-seed`、`--quality-max-tokens`、`--bench-gens`、`--bench-depths`、`--kernel-reps`、`--bench-prompt`、`--bench-ctk/ctv`、`--bench-fit-mib`、`--out-dir`、`--tag`。
- Windows `assess.ps1` 对应参数为 PascalCase（如 `-Timeout`、`-KernelTimeout`、`-InterfaceFile`、`-QualityRandom`、`-QualitySeed`、`-QualityMaxTokens`）；完整列表见 `--help`（`--help` 退出码为 `0`）。
- **退出码**：`0` 完整验收通过（`overall=true`）；`2` 门限失败或核心层未完整执行（`overall=false`）；`1` 参数、执行或文件写入错误。`--help` 返回 `0`。
- **报告文件**：写入 `--out-dir`（默认 `deploy/acceptance/`）的 `assess-<时间>.json`（纯 ASCII 安全 JSON，中文以 `\uXXXX` 编码，完整证据）与同名 `.md`（中文 Markdown 摘要）。文件采用独占创建不覆盖同名报告，写入失败会返回退出码 `1`。运行时产物（`assess-*`、`runs/`、`matrix-summary.json`）均在 `.gitignore` 中不入库。

## 5. 批量矩阵（llm-tool matrix）

纯 Go 子命令，跨 Windows / Linux / macOS，不需要 Python：

```powershell
.\deploy\bin\llm-tool.exe matrix --only "Qwen3.5-0.8B" --soak-seconds 60 --requests 10
.\deploy\bin\llm-tool.exe matrix --dry-run   # 只对每个模型做非交互部署 DryRun，不启动服务
```

- 常用参数：`--only`（可重复子串过滤）、`--skip-zero-b`、`--models-dir`、`--start-timeout`、`--assess-timeout`、`--soak-seconds`、`--requests`、`--quality-limit`、`--concurrency`、`--max-tokens`、`--quality-file`、`--quality-random`、`--context`、`--port`、`--bench-gens`、`--bench-depths`、`--strict-admission`（不加内部 `-IncludeUnqualified`/`--allow-partial` 放行参数）、`--runs-root`、`--summary`、`--dry-run`。
- **隔离证据**：每次模型写入独立目录 `acceptance/runs/<slug>/run-<时间戳>/`（含 `deploy-stdout.log`、`assess.log`、状态与接口快照、`server.log`、`check.json` 和本次 `assess-*.json/.md`），只采信本次运行新生成且退出码为 `0`/`2` 的报告，绝不把目录里的旧报告当成本次结果。
- **清理与保护**：运行前预检已有 `llama-server` 进程或目标端口占用（预检失败即中止，不 fail-open）。每个模型在独立作用域内用 `defer` 保证停服（只停经进程名验证为 `llama-server` 的记录 PID），收到 Ctrl+C/SIGTERM 同样执行清理并退出 `130`；部署或验收超时时按进程树清理（包含子进程 `llama-bench`）。
- **汇总与退出码**：原子更新 `matrix-summary.json`（含 `updated_at`），每次更新汇总 `overall` 等结果。只有全部选中模型部署成功且 `overall=true` 才返回退出码 `0`，任一模型失败返回 `1`。

## 6. 门限设计局限（须知）

- 门限是针对参考工作站（RTX 3070 Ti Laptop 8 GiB）和本地交互用途制定的项目暂定规则，**不是行业通用标准**；换硬件或场景应重新评估（历史参考实测数据见 [history.md](history.md)）。
- 默认质量子集只有 GSM8K 前 30 条，不代表通用模型能力排名；默认长稳 180 秒只算快速冒烟；负载为固定提示与长度，未覆盖多轮工具调用或真实业务到达率。

## 作者

- **Author**: yinlb (yinlb3@foxmail.com)

Last Updated: 2026-12-24
