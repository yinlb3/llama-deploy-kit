# Llama Deploy Kit

版本：`v0.2.0`

使用便携离线包部署、预检并基准测试本地 llama.cpp 模型，无需联网或 AI 环境。

## 特性

- **零依赖离线运行**：目标机只需 Windows PowerShell 或 Linux/macOS POSIX shell；规划、自检、验收、批量矩阵与打包全部由预编译的纯 Go 二进制 `llm-tool` 完成（纯标准库，`CGO_ENABLED=0`），不需要 Python、Go 或 Node。
- **全量显存优先**：静态估算权重 + KV + 运行时开销，默认只推荐全量进显存的模型；部分卸载/CPU 运行必须显式确认（交互输入 `YES`，无人值守加 `-AllowPartial` / `--allow-partial`）。
- **安全可逆**：启动前端口冲突检查；精确 PID 跟踪与进程树清理，只停自己启动的服务；`-Stop` / `--stop` 随时停服。

## 快速开始

### 方式一：离线包（目标机推荐）

离线包通过 `pack` 生成（含 `models/`、`runtime/bundled/`、脚本、`llm-tool` 二进制和本文档），拷贝到目标机后：

- **Windows 交互**：双击包根目录 `START.bat`（或直接右键 PowerShell 运行 `deploy\deploy.ps1`）。
- **Linux/macOS 交互**：在包根目录执行 `./start.sh`（若压缩软件丢了可执行位，先执行一次 `chmod +x start.sh deploy/start.sh deploy/bin/llm-tool-* runtime/bundled/llama-server*`）。

交互离线模式默认使用当前包根目录（直接回车即采用）。启动流程：选安装方式 → 选模型 → 确认方案 → 自动启动、自检并输出接口地址。

### 方式二：从源码构建与运行

源码仓库不包含编译好的 `deploy/bin/` 二进制（已 `.gitignore`）。先在装有 Go 的构建机上执行一次：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File tools\build_llmtool.ps1
```

脚本会检查 `gofmt`、跑 5 平台交叉 `go vet` 和单元测试，并把 5 平台二进制生成到 `deploy/bin/`（自动识别 `cache/toolchains/go` 便携 Go，也可传 `-GoExe <go路径>`）。未检测到 Go 时，交互模式可选择自动下载便携版 Go 到项目内 `cache/toolchains/go`（不安装系统包、不改 `PATH`）或手动输入 `go.exe` 路径；加 `-NonInteractive` 时缺 Go 直接报错。源码目录未生成 `deploy/bin/` 时直接运行 `deploy/deploy.ps1`，也会自动调用一次该构建脚本。

## 常用命令

```powershell
# Windows（源码目录执行；离线包内脚本路径为 <包根>\deploy\...）
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\deploy.ps1 -NonInteractive -DryRun -ModelName Qwen3.5-0.8B
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\deploy.ps1 -NonInteractive -ModelName Qwen3.5-0.8B
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\assess.ps1 -ModelPath models\Qwen3.5-0.8B-Q4_K_M.gguf -Context 32768
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\deploy.ps1 -Status
powershell -NoProfile -ExecutionPolicy Bypass -File deploy\deploy.ps1 -Stop
```

```sh
# Linux/macOS（离线包根目录执行 ./start.sh；源码目录执行 ./deploy/start.sh）
./start.sh --non-interactive --dry-run --model=Qwen3.5-0.8B
./start.sh --non-interactive --model=Qwen3.5-0.8B
./deploy/bin/llm-tool-linux-amd64 assess --model-path models/Qwen3.5-0.8B-Q4_K_M.gguf --context 32768
./start.sh --stop
```

## 交互规则

- 菜单中 `b` 返回、`q` 退出：在厂商选择或方案确认页按 `b` 回到「离线/在线」安装方式；在型号页按 `b` 回厂商；在自定义方案按 `b` 回方案确认。
- 默认推荐全量进显存；只能部分卸载或 CPU 运行的模型会显示黄色警告并要求输入 `YES`（N 或回车取消）。
- 非交互（`-NonInteractive` / `--non-interactive`）不读键盘、只用本地离线文件、绝不联网下载，非全量须显式加 `-AllowPartial` / `--allow-partial`。

## 打包与批量矩阵

```powershell
# 先构建 llm-tool 二进制，再打包离线目录（--out 必须不存在或为空）
.\deploy\bin\llm-tool.exe pack --out D:\bundle\llama-kit --models "Qwen3.5-0.8B,Qwen3.5-4B" --runtime-dir <llama.cpp目录>

# 批量部署+验收矩阵（纯 Go，无需 Python；每次写入独立 run 目录并自动停服）
.\deploy\bin\llm-tool.exe matrix --only "Qwen3.5-0.8B" --soak-seconds 60 --requests 10
```

## 文档

| 文档 | 内容 |
|---|---|
| [docs/deployment.md](docs/deployment.md) | 部署手册：参数、环境变量、菜单规则、显存估算、自检与回归冒烟、离线包与下载校验 |
| [docs/acceptance.md](docs/acceptance.md) | 验收规范与基准测试：`assess` 六层门限（唯一权威定义）、指标口径、批量矩阵用法 |
| [docs/history.md](docs/history.md) | 历史实测与静态估算基线归档（2026-12-22 参考工作站记录） |

源码仓库根目录另附英文开发规范 `AGENTS.md`（供开发者与 AI 代理使用，不打包进离线包）。

## 作者

- **Author**: yinlb (yinlb3@foxmail.com)

Last Updated: 2026-12-24
