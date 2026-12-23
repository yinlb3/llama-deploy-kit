// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type stringListFlag []string

func (s *stringListFlag) String() string { return strings.Join(*s, ",") }
func (s *stringListFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func nowLocalText() string { return time.Now().Format("2006-01-02 15:04:05") }
func nowUTCText() string   { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func portInUse(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 600*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// runningLlamaPIDs returns PIDs of llama-server processes on this machine, or
// an error when process inspection itself fails (never fail-open).
func runningLlamaPIDs() ([]int, error) {
	return enumLlamaProcesses()
}

func isLlamaProcess(pid int) bool {
	return isLlamaPID(pid)
}

func copyFileContent(src, dst string) bool {
	if !fileExists(src) || absClean(src) == absClean(dst) {
		return false
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return false
	}
	return writeFileAtomic(dst, b, 0o644) == nil
}

func runSubprocessLogged(ctx context.Context, label string, cmd []string, logPath string, extraEnv []string, timeoutSec int) (int, error) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return -1, err
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[matrix] %s %s\n", label, strings.Join(cmd, " "))
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	setProcGroup(c)
	c.Cancel = func() error { return killProcTree(c.Process.Pid) }
	c.WaitDelay = 5 * time.Second
	c.Env = append(os.Environ(), extraEnv...)
	c.Stdout, c.Stderr = f, f
	c.Stdin = nil
	if err := c.Start(); err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	deadline := time.Duration(timeoutSec) * time.Second
	var timer *time.Timer
	if timeoutSec > 0 {
		timer = time.NewTimer(deadline)
	} else {
		timer = time.NewTimer(24 * time.Hour)
	}
	defer timer.Stop()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	start := time.Now()
	for {
		select {
		case err := <-done:
			if ctx.Err() != nil {
				_ = killProcTree(c.Process.Pid)
				return 130, ctx.Err()
			}
			if err == nil {
				return 0, nil
			}
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode(), nil
			}
			return -1, err
		case <-ctx.Done():
			_ = killProcTree(c.Process.Pid)
			<-done
			return 130, ctx.Err()
		case <-timer.C:
			fmt.Printf("[matrix] %s TIMEOUT after %ds (killing process tree)\n", label, timeoutSec)
			_ = killProcTree(c.Process.Pid)
			select {
			case <-done:
			case <-time.After(15 * time.Second):
			}
			return 124, nil
		case <-tick.C:
			fmt.Printf("[matrix] %s running elapsed=%.0fs\n", label, time.Since(start).Seconds())
		}
	}
}

func stopRecordedService(projectDir, deployDir string) (int, string) {
	statePath := filepath.Join(deployDir, "state.json")
	st := loadJSONMap(statePath)
	pid := int(fval(st, "pid"))
	// Only kill by PID if we can positively verify it is a llama-server process.
	if pid > 0 && isLlamaProcess(pid) {
		_ = killProcTree(pid)
	}
	var cmd []string
	if runtime.GOOS == "windows" {
		cmd = []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(deployDir, "deploy.ps1"), "-UiLang", "en", "-Stop"}
	} else {
		cmd = []string{"sh", filepath.Join(deployDir, "start.sh"), "--stop"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).CombinedOutput()
	rc := 0
	if err != nil {
		rc = 1
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		}
	}
	_ = projectDir
	return rc, truncRunes(strings.TrimSpace(string(out)), 500)
}

func runMatrixCmd(argv []string) int {
	fs := newFlagSet("matrix", "Batch deploy, assess, and stop local GGUF models (Go replacement for run_matrix.py).")
	var only stringListFlag
	fs.Var(&only, "only", "Substring filter on model filename (repeatable)")
	skipZeroB := fs.Bool("skip-zero-b", false, "Skip Qwen3.5-0.8B-Q4_K_M.gguf")
	startTimeout := fs.Int("start-timeout", 600, "Max seconds to wait for service ready")
	assessTimeout := fs.Int("assess-timeout", 2400, "Max seconds for each assess run")
	soakSeconds := fs.Int("soak-seconds", 180, "Stability soak seconds passed to assess")
	qualityLimit := fs.Int("quality-limit", 30, "Quality subset limit passed to assess")
	requests := fs.Int("requests", 30, "Load requests per concurrency level")
	concurrency := fs.String("concurrency", "auto", "Concurrency levels passed to assess")
	maxTokens := fs.Int("max-tokens", 128, "Max tokens for load/soak")
	qualityRandom := fs.Bool("quality-random", false, "Enable random quality subset sampling")
	modelsDir := fs.String("models-dir", "", "Directory with GGUF models (default project models/)")
	runsRoot := fs.String("runs-root", "", "Root directory for isolated run evidence folders")
	summaryPath := fs.String("summary", "", "Path to matrix-summary.json")
	portFlag := fs.Int("port", 0, "Deployment port (default LLM_DEPLOY_PORT or 8080)")
	contextOverride := fs.Int("context", 0, "Optional context override for deployment (0 = plan default)")
	strictAdmission := fs.Bool("strict-admission", false, "Do not pass internal partial-offload bypass flags to deployment")
	qualityFileFlag := fs.String("quality-file", "", "Quality JSONL path (default bundled/local acceptance data file)")
	benchGensFlag := fs.String("bench-gens", "", "Optional override for assess --bench-gens on full-GPU models")
	benchDepthsFlag := fs.String("bench-depths", "", "Optional override for assess --bench-depths on full-GPU models")
	dryRun := fs.Bool("dry-run", false, "Only run deployment in -DryRun mode per model (no server start or assess)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	deployDir := findDeployDir()
	projectDir := filepath.Dir(deployDir)
	if *modelsDir == "" {
		*modelsDir = filepath.Join(projectDir, "models")
	}
	if *runsRoot == "" {
		*runsRoot = filepath.Join(deployDir, "acceptance", "runs")
	}
	if *summaryPath == "" {
		*summaryPath = filepath.Join(deployDir, "acceptance", "matrix-summary.json")
	}
	port := *portFlag
	if port <= 0 {
		if envP, err := strconv.Atoi(os.Getenv("LLM_DEPLOY_PORT")); err == nil && envP > 0 {
			port = envP
		} else {
			port = 8080
		}
	}

	pids, err := runningLlamaPIDs()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[matrix] process pre-check failed (refusing to continue): %v\n", err)
		return 1
	}
	if len(pids) > 0 {
		fmt.Fprintf(os.Stderr, "[matrix] llama-server already running (%v); abort\n", pids)
		return 1
	}
	if !*dryRun && portInUse(port) {
		fmt.Fprintf(os.Stderr, "[matrix] port %d is already in use; abort\n", port)
		return 1
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	items := scanLocalModels(*modelsDir)
	if len(items) == 0 {
		fmt.Fprintf(os.Stderr, "[matrix] no GGUF models found in %s\n", *modelsDir)
		return 1
	}
	if err := os.MkdirAll(*runsRoot, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "[matrix] cannot create runs dir: %v\n", err)
		return 1
	}

	summary := map[string]any{"models": []map[string]any{}}
	bySlug := map[string]map[string]any{}
	var order []string
	writeSummary := func() bool {
		list := make([]map[string]any, 0, len(order))
		for _, slug := range order {
			list = append(list, bySlug[slug])
		}
		summary["models"] = list
		summary["updated_at"] = nowUTCText()
		if err := writeJSONAtomic(*summaryPath, summary); err != nil {
			fmt.Fprintf(os.Stderr, "[matrix] failed to write summary: %v\n", err)
			return false
		}
		return true
	}

	selfExe, err := os.Executable()
	if err != nil || selfExe == "" {
		selfExe = "llm-tool"
	}
	failedCount := 0
	interrupted := false

	for _, it := range items {
		name := it.Name
		if *skipZeroB && name == "Qwen3.5-0.8B-Q4_K_M.gguf" {
			continue
		}
		if len(only) > 0 {
			match := false
			for _, part := range only {
				if strings.Contains(strings.ToLower(name), strings.ToLower(part)) {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		if ctx.Err() != nil {
			interrupted = true
			break
		}
		slug := strings.TrimSuffix(name, filepath.Ext(name))
		runDir := filepath.Join(*runsRoot, slug, "run-"+time.Now().Format("20060102-150405"))
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "[matrix] cannot create run dir %s: %v\n", runDir, err)
			failedCount++
			continue
		}
		if _, exists := bySlug[slug]; !exists {
			order = append(order, slug)
		}
		entry := map[string]any{
			"slug": slug, "model_file": name, "model_path": it.Path,
			"started_at": nowLocalText(), "run_dir": runDir,
		}
		bySlug[slug] = entry
		fmt.Printf("\n[matrix] ===== %s (%s) =====\n", slug, entry["started_at"])

		func() {
			// Per-model scope with guaranteed cleanup of the exact service we started.
			cleanupDone := false
			cleanup := func() {
				if cleanupDone {
					return
				}
				cleanupDone = true
				stopRC, stopOut := stopRecordedService(projectDir, deployDir)
				entry["stop_exit"] = stopRC
				entry["stop_output"] = stopOut
			}
			defer cleanup()

			if *dryRun {
				var cmd []string
				if runtime.GOOS == "windows" {
					cmd = []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(deployDir, "deploy.ps1"), "-UiLang", "en", "-NonInteractive", "-ModelName", name, "-OfflinePackage", projectDir, "-DryRun"}
				} else {
					cmd = []string{"sh", filepath.Join(deployDir, "start.sh"), "--non-interactive", "--model=" + name, "--package=" + projectDir, "--dry-run"}
				}
				rc, err := runSubprocessLogged(ctx, "deploy-dry-run "+slug, cmd, filepath.Join(runDir, "deploy-stdout.log"), []string{fmt.Sprintf("LLM_DEPLOY_PORT=%d", port)}, *startTimeout)
				entry["deploy_exit"] = rc
				if err == nil && rc == 0 {
					entry["deploy_status"] = "dry_run_ok"
					entry["assess_status"] = "dry_run"
				} else {
					entry["deploy_status"] = "failed_dry_run"
					entry["assess_status"] = "not_run"
					failedCount++
				}
				writeSummary()
				return
			}

			// Start deployment in non-interactive offline mode (stays alive while server runs).
			var deployCmd []string
			if runtime.GOOS == "windows" {
				deployCmd = []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(deployDir, "deploy.ps1"), "-UiLang", "en", "-OfflinePackage", projectDir, "-NonInteractive", "-ModelName", name}
				if !*strictAdmission {
					deployCmd = append(deployCmd, "-IncludeUnqualified")
				}
			} else {
				deployCmd = []string{"sh", filepath.Join(deployDir, "start.sh"), "--non-interactive", "--model=" + name, "--package=" + projectDir}
				if !*strictAdmission {
					deployCmd = append(deployCmd, "--allow-partial")
				}
			}
			if *contextOverride > 0 {
				if runtime.GOOS == "windows" {
					deployCmd = append(deployCmd, "-ContextOverride", strconv.Itoa(*contextOverride))
				} else {
					deployCmd = append(deployCmd, "--context="+strconv.Itoa(*contextOverride))
				}
			}
			logPath := filepath.Join(runDir, "deploy-stdout.log")
			logF, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				entry["deploy_status"] = "failed_log_open"
				failedCount++
				return
			}
			dProc := exec.CommandContext(ctx, deployCmd[0], deployCmd[1:]...)
			setProcGroup(dProc)
			dProc.Env = append(os.Environ(), fmt.Sprintf("LLM_DEPLOY_START_TIMEOUT=%d", *startTimeout), fmt.Sprintf("LLM_DEPLOY_PORT=%d", port))
			dProc.Stdout, dProc.Stderr = logF, logF
			dProc.Stdin = nil
			statePath := filepath.Join(deployDir, "state.json")
			prevState := loadJSONMap(statePath)
			prevMarker := fmt.Sprintf("%v|%v", prevState["pid"], prevState["started_at"])
			if err := dProc.Start(); err != nil {
				_ = logF.Close()
				entry["deploy_status"] = "failed_spawn"
				entry["deploy_error"] = err.Error()
				failedCount++
				return
			}
			exitedCh := make(chan struct{})
			go func() { _ = dProc.Wait(); close(exitedCh) }()
			killDeploy := func() {
				_ = killProcTree(dProc.Process.Pid)
				select {
				case <-exitedCh:
				case <-time.After(15 * time.Second):
				}
			}

			state := map[string]any{}
			exitedEarly := false
			deadline := time.Now().Add(time.Duration(*startTimeout+120) * time.Second)
		waitLoop:
			for time.Now().Before(deadline) {
				st := loadJSONMap(statePath)
				marker := fmt.Sprintf("%v|%v", st["pid"], st["started_at"])
				if len(st) > 0 && marker != prevMarker && marker != "|" {
					if ph := sget(st, "phase"); ph == "ready" || ph == "failed" {
						state = st
						break
					}
				}
				select {
				case <-exitedCh:
					exitedEarly = true
					st2 := loadJSONMap(statePath)
					if sget(st2, "phase") == "ready" || sget(st2, "phase") == "failed" {
						state = st2
					}
					break waitLoop
				case <-ctx.Done():
					killDeploy()
					interrupted = true
					entry["deploy_status"] = "interrupted"
					entry["assess_status"] = "not_run"
					failedCount++
					return
				case <-time.After(500 * time.Millisecond):
				}
			}
			_ = logF.Close()
			if exitedEarly && len(state) == 0 {
				entry["deploy_status"] = "failed_no_state"
				entry["assess_status"] = "not_run_deploy_failed"
				failedCount++
				return
			}
			if len(state) == 0 {
				killDeploy()
				entry["deploy_status"] = "failed_no_state"
				entry["assess_status"] = "not_run_deploy_failed"
				failedCount++
				return
			}
			entry["deploy_phase"] = state["phase"]
			entry["deploy_pid"] = state["pid"]
			entry["deploy_failed_reason"] = sget(state, "failed_reason")
			copyFileContent(statePath, filepath.Join(runDir, "state-ready.json"))
			ifacePath := filepath.Join(projectDir, "config", "service_interface.json")
			copyFileContent(ifacePath, filepath.Join(runDir, "service_interface.json"))
			logReady := sget(state, "log")
			copyFileContent(logReady, filepath.Join(runDir, "server.log"))
			copyFileContent(logReady+".check.json", filepath.Join(runDir, "check.json"))

			if sget(state, "phase") != "ready" {
				entry["deploy_status"] = "failed_phase_" + sget(state, "phase")
				entry["assess_status"] = "not_run_deploy_failed"
				stopRecordedService(projectDir, deployDir)
				select {
				case <-exitedCh:
				case <-time.After(20 * time.Second):
					killDeploy()
				}
				entry["deploy_exit"] = 1
				failedCount++
				return
			}
			entry["deploy_status"] = "ready"

			ctxLen := int(fval(state, "ctx"))
			if ctxLen <= 0 {
				for _, ch := range aget(state, "checks") {
					if cm, ok := ch.(map[string]any); ok && sget(cm, "id") == "n_ctx" {
						ctxLen = int(fval(cm, "expected"))
					}
				}
			}
			if ctxLen <= 0 {
				entry["deploy_status"] = "failed_no_context"
				entry["assess_status"] = "not_run"
				failedCount++
				_ = killProcTree(dProc.Process.Pid)
				return
			}
			entry["context"] = ctxLen
			kv := strings.ToLower(nonEmptyStr(sget(state, "kv"), "f16"))
			offload := nonEmptyStr(sget(state, "offload"), "full")
			partial := offload != "full"
			fitMiB := 0
			if partial {
				fitMiB = 512
			}
			entry["plan"] = map[string]any{"offload": offload, "kv": kv, "bench_fit_mib": fitMiB}

			stPort := int(fval(state, "port"))
			if stPort <= 0 {
				stPort = port
			}
			baseURL := "http://127.0.0.1:" + strconv.Itoa(stPort)
			qualityFile := *qualityFileFlag
			if qualityFile == "" {
				qualityFile = filepath.Join(deployDir, "acceptance", "data", "gsm8k-test-first30.jsonl")
			}
			assessArgs := []string{
				"assess", "--base-url", baseURL, "--model-path", it.Path,
				"--context", strconv.Itoa(ctxLen), "--quality-limit", strconv.Itoa(*qualityLimit),
				"--requests", strconv.Itoa(*requests), "--concurrency", *concurrency,
				"--max-tokens", strconv.Itoa(*maxTokens), "--soak-seconds", strconv.Itoa(*soakSeconds),
				"--tag", slug, "--out-dir", runDir, "--bench-ctk", kv, "--bench-ctv", kv,
				"--interface-file", ifacePath,
			}
			if fileExists(qualityFile) {
				assessArgs = append(assessArgs, "--quality-file", qualityFile)
			}
			if fitMiB > 0 {
				assessArgs = append(assessArgs, "--bench-fit-mib", strconv.Itoa(fitMiB), "--kernel-reps", "3", "--bench-gens", "128", "--bench-depths", "0")
			}
			if *benchGensFlag != "" {
				assessArgs = append(assessArgs, "--bench-gens", *benchGensFlag)
			}
			if *benchDepthsFlag != "" {
				assessArgs = append(assessArgs, "--bench-depths", *benchDepthsFlag)
			}
			if *qualityRandom {
				assessArgs = append(assessArgs, "--quality-random")
			}
			assessStart := time.Now()
			rc, err := runSubprocessLogged(ctx, "assess "+slug, append([]string{selfExe}, assessArgs...), filepath.Join(runDir, "assess.log"), nil, *assessTimeout)
			if err != nil && ctx.Err() != nil {
				interrupted = true
			}
			entry["assess_exit"] = rc

			// Only accept a report generated during THIS run (mtime >= assessStart, tolerance 2s).
			matches, _ := filepath.Glob(filepath.Join(runDir, "assess-*.json"))
			var freshReports []string
			for _, m := range matches {
				if st, err := os.Stat(m); err == nil && st.ModTime().After(assessStart.Add(-2*time.Second)) {
					freshReports = append(freshReports, m)
				}
			}
			if len(freshReports) > 0 && (rc == 0 || rc == 2) {
				rep := loadJSONMap(freshReports[len(freshReports)-1])
				if len(rep) > 0 {
					entry["report_json"] = freshReports[len(freshReports)-1]
					entry["report_md"] = strings.TrimSuffix(freshReports[len(freshReports)-1], ".json") + ".md"
					entry["overall"] = rep["overall"]
					entry["deployment_ok"] = rep["deployment_ok"]
					entry["slo_ok"] = rep["slo_ok"]
					entry["quality_ok"] = rep["quality_ok"]
					entry["gate_counts"] = rep["gate_counts"]
					entry["assess_status"] = "completed"
					if rep["overall"] != true {
						failedCount++
					}
					fmt.Printf("[matrix] %s assess exit=%d overall=%v\n", slug, rc, rep["overall"])
				} else {
					entry["assess_status"] = "unreadable_report"
					entry["overall"] = false
					failedCount++
				}
			} else {
				entry["assess_status"] = "no_fresh_report_or_error_exit"
				entry["overall"] = false
				failedCount++
				fmt.Printf("[matrix] %s assess exit=%d NO NEW VALID REPORT\n", slug, rc)
			}

			// Stop service and wait for the deploy wrapper to exit.
			stopRecordedService(projectDir, deployDir)
			select {
			case <-exitedCh:
				entry["deploy_exit"] = 0
			case <-time.After(60 * time.Second):
				killDeploy()
				entry["deploy_exit"] = 124
			}
			copyFileContent(statePath, filepath.Join(runDir, "state-stopped.json"))
			cleanup()
			writeSummary()
		}()

		if interrupted {
			failedCount++
			break
		}
	}

	writeSummary()
	fmt.Printf("\n[matrix] finished at %s (failed=%d, summary=%s)\n", nowLocalText(), failedCount, *summaryPath)
	if interrupted {
		return 130
	}
	if failedCount > 0 {
		return 1
	}
	return 0
}
