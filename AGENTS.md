---
name: llama-deploy-kit
description: Portable offline llama.cpp deployment, VRAM preflight admission, and standardized acceptance benchmark kit.
---

# Llama Deploy Kit Agent Guide

> **Reference**: This document only records project-specific information.

## 1. Context

- **Your role**: Maintain a portable, offline-capable local LLM deployment and acceptance tool that runs on target machines without Python, Go, Node, or AI coding agents.
- **Project knowledge**:
  - **Background**: Built around `llama.cpp` (`llama-server`, `llama-bench`) and GGUF models. Default installation recommendation requires full GPU offload; partial CPU/RAM offload is a non-recommended fallback requiring explicit confirmation. Target scenarios include air-gapped machines and machines without AI tooling.
  - **Tech Stack**: Go (standard library only, `CGO_ENABLED=0`) for all shared logic and developer tooling (`plan`, `models`, `selfcheck`, `verify`, `assess`, `matrix`, `pack`); PowerShell (`deploy.ps1`, plus thin wrappers `selfcheck.ps1`/`verify.ps1`/`assess.ps1`/`START.bat`) on Windows; POSIX shell (`start.sh`, plus thin wrappers `selfcheck.sh`/`verify.sh`) on Linux/macOS; prebuilt `llama.cpp` binaries for inference. Python and JS are not used for kit functionality. Version numbers may only be changed when explicitly specified by the user.
  - **File Structure**:
    - `README.md`: Single user-facing entry doc (Chinese): quick start, common commands, links to `docs/`. `docs/`: single-source topic manuals (`deployment.md` for parameters/planning/selfcheck/offline bundles, `acceptance.md` as the sole authority for acceptance thresholds, `history.md` for archived 2026-12-22 baseline measurements). No parallel `_cn` duplicate manuals.
    - `AGENTS.md`: AI agent rules and commands (this file).
    - `tools/llmtool/`: Go source (`main.go`, `util.go`, `json_util.go`, `gguf.go`, `plan.go`, `models.go`, `selfcheck.go`, `verify.go`, `assess.go`, `http.go`, `report.go`, `matrix.go`, `pack.go`, `proc_*.go`, RAM probes) and unit tests (`*_test.go`).
    - `tools/build_llmtool.ps1`: Checks `gofmt`, cross-platform `go vet` on all five targets, and host `go test`, then builds to staging and syncs binaries to `deploy/bin/`. Uses `-GoExe` or `cache/toolchains/go` if present.
    - `deploy/deploy.ps1`, `deploy/start.sh`: Thin deployment orchestration (interactive menus with `b` back navigation, non-interactive mode, download verification, exact-PID process management, port pre-check, `/health` polling) calling Go `llm-tool` for `plan` and `models`.
    - `deploy/selfcheck.*`, `deploy/verify.*`, `deploy/assess.ps1`: Thin wrappers delegating to Go `selfcheck`, `verify`, and `assess` subcommands.
    - `deploy/acceptance/`: `plan_regression.ps1` (static plan regression check) and `data/` (GSM8K 30-row subset and `meta.json`). Generated `assess-*`, `runs/`, and `matrix-summary.json` are git-ignored local artifacts.
    - `deploy/catalog_models.tsv`, `deploy/catalog_runtime.tsv`: Online catalogs (offline packages do not require them). Prebuilt `deploy/bin/` binaries are git-ignored build outputs; `pack` includes them in offline bundles. Retired files (`assess.py`, `run_matrix.py`, `run.vbs`, `LLM-Deploy.exe`/`Launcher.cs`, `install-cert.ps1`, `README_cn.md`, old per-folder READMEs) were removed and must not be reintroduced.

## 2. Commands

Run pre-checks before deploying or testing: confirm no leftover `llama-server` process is running and confirm a prebuilt `llama-server` binary plus matching shared libraries exist.

- Build all Go binaries first after cloning (generates `deploy/bin/`, which is git-ignored):
  - `powershell -NoProfile -ExecutionPolicy Bypass -File tools\build_llmtool.ps1` (optional `-GoExe <path-to-go>`)
- Non-interactive dry run (no stdin, no download, no process start):
  - Windows: `powershell -NoProfile -ExecutionPolicy Bypass -File deploy\deploy.ps1 -NonInteractive -DryRun -ModelName <name>`
  - Linux/macOS: `bash deploy/start.sh --non-interactive --dry-run --model=<name>`
- Non-interactive local deployment and stop (offline, never downloads):
  - Windows: `powershell -NoProfile -ExecutionPolicy Bypass -File deploy\deploy.ps1 -NonInteractive -ModelName <name>` then `deploy\deploy.ps1 -Stop`
  - Linux/macOS: `bash deploy/start.sh --non-interactive --model=<name>` then `bash deploy/start.sh --stop`
- Acceptance / self-check on a running server:
  - Windows: `powershell -NoProfile -ExecutionPolicy Bypass -File deploy\assess.ps1 -ModelPath <file.gguf> -Context 32768`; `deploy.ps1 -Verify`
  - Linux/macOS: `./deploy/bin/llm-tool-linux-amd64 assess --model-path <file.gguf> --context 32768`; `bash deploy/start.sh --verify`
- Batch matrix (Go native, no Python):
  - `./deploy/bin/llm-tool-windows-amd64.exe matrix --only "<filter>" --soak-seconds 60 --requests 10`
- Build an offline package directory (output directory must be new or empty):
  - `./deploy/bin/llm-tool-windows-amd64.exe pack --out <dir> --models "<name1,name2>" --runtime-dir <llama.cpp-dir>`

## 3. Testing

- Source-level checks: `tools/build_llmtool.ps1` enforces `gofmt`, cross-platform `go vet` for all five OS/arch targets, and `go test -count=1 -v .` inside `tools/llmtool/`.
- Static preflight regression check (no server launched): `powershell -NoProfile -ExecutionPolicy Bypass -File deploy\acceptance\plan_regression.ps1`.
- Shell and script checks: `.sh` and `.go` use LF; `.ps1` uses CRLF (with UTF-8 BOM when containing non-ASCII text); `.bat` uses CRLF; code files carry `@author yinlb, kimi-flash, deepseek-flash`.
- End-to-end check after deployment or assessment changes: deploy a small known full-GPU model with `-NonInteractive`, run `assess` with short `--soak-seconds` and small `--requests`/`--quality-limit` first, and always run `-Stop` in a `finally` block or equivalent cleanup step (stop only the exact server PID started by the test).
- Before running any script, read it fully to confirm it does not delete user files, change package managers, or modify system environment settings.

## 4. Code Style

- Write code comments and log/progress output in English; Chinese is allowed for user-facing UI messages and Chinese documentation.
- Documentation is Chinese for user manuals (`README.md`, `docs/*.md`) and English for `AGENTS.md`. **Single source of truth per topic**: acceptance thresholds live only in `docs/acceptance.md`, deployment parameter tables live only in `docs/deployment.md`; other docs link to them instead of duplicating them. Do not create parallel `_cn` / English duplicate manuals. Keep each doc concise; do not repeat Author/language-switch blocks excessively.
- Keep Go source free of external dependencies unless the user explicitly approves a dependency and cgo trade-offs. Preserve `CGO_ENABLED=0` static builds. Prefer Go structs over untyped `map[string]any` in new internal interfaces, and run `gofmt` before committing.
- Write JSON state/config/report files as UTF-8 without BOM; non-ASCII characters are `\uXXXX`-escaped so files are pure ASCII and safe to read under any code page.
- Use the client edit tools for text edits rather than PowerShell redirection or `Set-Content`.
- Never bump version numbers (including spec versions or release tags) without an explicit user instruction. Never change acceptance gate thresholds without explicit user approval.
- Do not put internal skill rule numbers or local backup paths into committed docs.
- Git author and commit messages use `yinlb` (`git -c user.name=yinlb` is fine to avoid rewriting config); document Author fields use `yinlb`; code file `@author` headers list `yinlb, kimi-flash, deepseek-flash`. Never add AI names to commit messages.

## 5. Git Workflow

- Conventional Commits (`feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `chore`, `build`), English imperative subject lines without a trailing period, lines at most 72 characters.
- Never run `git commit` or `git push` unless explicitly instructed by the user. No force-push, hard reset, or history rewriting without explicit approval.
- Keep `models/`, `cache/`, `runtime/`, `deploy/runtime/`, `deploy/bin/` (built binaries), local runtime state, and local backups out of Git; verify staged files (`git status --short`, `git diff --cached --stat`) before committing. Stage explicit paths rather than `git add -A`.

## 6. Boundaries

- **Always do**: Verify facts from code, command output, and live state before concluding; stop the exact server PID started by the test after verification. Deletions of retired files go to the recycle bin, never unrecoverable deletion.
- **Ask first**: Renaming local working directories, pushing to a remote repository, choosing or changing version numbers, adding licenses, changing acceptance gate thresholds, or installing toolchains system-wide.
- **Never do**: Install or upgrade system packages or modify `PATH` or package manager state; read or write client credentials, session storage, or hook scripts; run legacy root-certificate installation scripts; silently enable network downloads during offline or non-interactive mode.

## 7. Milestones

### Completed

- Unified static GGUF VRAM/KV preflight and model listing via Go `llm-tool plan` and `models` for Windows and Unix scripts.
- Non-interactive offline deployment, confirmation-free status/stop commands, and explicit partial-offload authorization policy.
- Pure-Go acceptance, packaging, self-check, regression smoke, and batch matrix subcommands (`plan`, `models`, `selfcheck`, `verify`, `assess`, `matrix`, `pack`) with wrappers delegating to Go.
- Single-source documentation layout (`README.md` + `docs/deployment.md` + `docs/acceptance.md` + `docs/history.md`) and git-free binary policy (`deploy/bin/` ignored, built by `build_llmtool.ps1`).

### In Progress

- Field verification of offline packages on a separate clean target computer.

### Todo

- **P1**: Verify a packed offline bundle end to end on another clean Windows machine (no Python, offline).
- **P1**: Verify Linux or macOS prebuilt runtime discovery and non-interactive startup on native hardware.
- **P2**: Re-run acceptance with the Go `llm-tool assess` engine on full-GPU models and record Go-engine baseline evidence (historical baseline archived in `docs/history.md`).

Last Updated: 2026-12-24
