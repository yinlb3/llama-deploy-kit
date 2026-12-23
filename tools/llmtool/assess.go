// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const promptText = "Write a detailed explanation of how a home solar power system works, covering the solar panels, inverter, battery storage and the connection to the electricity grid. Explain the main trade-offs a homeowner should consider. Aim for about 250 words."

type AssessArgs struct {
	BaseURL, ModelPath, InterfaceFile, OutDir, Tag string
	LlamaBench, ServerExe, Concurrency             string
	BenchGens, BenchDepths, BenchCtk, BenchCtv     string
	QualityFile, QualityName                       string
	Context, Parallel, Requests, MaxTokens         int
	SoakSeconds, SoakConcurrency, KernelReps       int
	BenchPrompt, BenchFitMiB, KernelTimeout        int
	QualityLimit, QualitySeed, QualityMaxTokens    int
	GateKernelPP, GateKernelTG                     float64
	GateTTFT1, GateTTFTSat, GateMinTPS             float64
	GateMaxErr, GateMaxVRAM, GateMaxDrift          float64
	SkipContract, SkipKernel, SkipLoad, SkipSoak   bool
	SkipQuality, QualityRandom                     bool
	Timeout                                        float64
	ArgsMap                                        map[string]any
	Explicit                                       map[string]bool
}

func looksLikeDeployDir(d string) bool {
	hasEntry := fileExists(filepath.Join(d, "deploy.ps1")) || fileExists(filepath.Join(d, "start.sh"))
	hasCheck := fileExists(filepath.Join(d, "selfcheck.ps1")) || fileExists(filepath.Join(d, "selfcheck.sh"))
	return hasEntry && hasCheck
}

func findDeployDir() string {
	var roots []string
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		roots = append(roots, exeDir, filepath.Dir(exeDir), filepath.Join(exeDir, "deploy"))
	}
	if cwd, err := os.Getwd(); err == nil {
		roots = append(roots, cwd, filepath.Join(cwd, "deploy"))
		cur := cwd
		for i := 0; i < 5; i++ {
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			roots = append(roots, parent, filepath.Join(parent, "deploy"))
			cur = parent
		}
	}
	for _, d := range roots {
		if looksLikeDeployDir(d) {
			abs, err := filepath.Abs(d)
			if err == nil {
				return abs
			}
			return d
		}
	}
	if exe, err := os.Executable(); err == nil {
		abs, _ := filepath.Abs(filepath.Dir(filepath.Dir(exe)))
		return abs
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

func parseAssessArgs(argv []string) (*AssessArgs, error) {
	deployDir := findDeployDir()
	projectDir := filepath.Dir(deployDir)
	a := &AssessArgs{}
	fs := newFlagSet("assess", "Run six-layer acceptance benchmark against a running llama-server.")
	fs.StringVar(&a.BaseURL, "base-url", "http://127.0.0.1:8080", "Server root URL (trailing /v1 is accepted)")
	fs.StringVar(&a.ModelPath, "model-path", "", "GGUF model path (fallback: deploy/state.json)")
	fs.IntVar(&a.Context, "context", 0, "Expected context length (fallback: deploy/state.json)")
	fs.IntVar(&a.Parallel, "parallel", 1, "Expected server parallel slots")
	fs.StringVar(&a.InterfaceFile, "interface-file", filepath.Join(projectDir, "config", "service_interface.json"), "Path to service_interface.json")
	fs.StringVar(&a.OutDir, "out-dir", filepath.Join(deployDir, "acceptance"), "Directory to write assess-*.json/.md reports")
	fs.StringVar(&a.Tag, "tag", "", "Label tag stored in report")
	fs.StringVar(&a.LlamaBench, "llama-bench", "", "Explicit llama-bench executable path")
	fs.StringVar(&a.ServerExe, "server-exe", "", "Explicit llama-server executable path (for --help checks)")
	fs.BoolVar(&a.SkipContract, "skip-contract", false, "Skip layer A contract checks (marks overall incomplete, never PASS)")
	fs.BoolVar(&a.SkipKernel, "skip-kernel", false, "Skip layer C kernel benchmark and layer B parameters (marks overall incomplete)")
	fs.BoolVar(&a.SkipLoad, "skip-load", false, "Skip layer D concurrency load (marks overall incomplete)")
	fs.BoolVar(&a.SkipSoak, "skip-soak", false, "Skip layer E stability soak (marks overall incomplete)")
	fs.BoolVar(&a.SkipQuality, "skip-quality", false, "Skip optional layer F quality subset")
	fs.StringVar(&a.Concurrency, "concurrency", "auto", "Concurrency levels: auto or comma-separated positive ints")
	fs.IntVar(&a.Requests, "requests", 30, "Requests per concurrency level")
	fs.IntVar(&a.MaxTokens, "max-tokens", 128, "Max output tokens per load/soak request")
	fs.Float64Var(&a.Timeout, "timeout", 300, "Per-request timeout in seconds")
	fs.IntVar(&a.SoakSeconds, "soak-seconds", 180, "Stability soak duration in seconds")
	fs.IntVar(&a.SoakConcurrency, "soak-concurrency", 2, "Stability soak worker count")
	fs.IntVar(&a.KernelReps, "kernel-reps", 5, "llama-bench repetitions (-r)")
	fs.IntVar(&a.BenchPrompt, "bench-prompt", 512, "llama-bench prompt tokens (-p)")
	fs.StringVar(&a.BenchGens, "bench-gens", "128,512", "llama-bench generation lengths (-n)")
	fs.StringVar(&a.BenchDepths, "bench-depths", "0,4096", "llama-bench context depths (-d)")
	fs.StringVar(&a.BenchCtk, "bench-ctk", "", "llama-bench KV cache K type (default: deployed KV from state.json or f16)")
	fs.StringVar(&a.BenchCtv, "bench-ctv", "", "llama-bench KV cache V type (default: deployed KV from state.json or f16)")
	fs.IntVar(&a.BenchFitMiB, "bench-fit-mib", 0, "llama-bench -fitt fit target in MiB (0 = off)")
	fs.IntVar(&a.KernelTimeout, "kernel-timeout", 900, "llama-bench timeout in seconds")
	fs.StringVar(&a.QualityFile, "quality-file", "", "Local GSM8K-format JSONL file for optional quality subset")
	fs.IntVar(&a.QualityLimit, "quality-limit", 30, "Max quality cases (-1 = all rows, must not be 0)")
	fs.BoolVar(&a.QualityRandom, "quality-random", false, "Sample quality cases randomly without replacement")
	fs.IntVar(&a.QualitySeed, "quality-seed", 0, "Random seed for quality sampling")
	fs.StringVar(&a.QualityName, "quality-name", "GSM8K test subset (first N)", "Dataset display name in report")
	fs.IntVar(&a.QualityMaxTokens, "quality-max-tokens", 512, "Max output tokens per quality question")
	fs.Float64Var(&a.GateKernelPP, "gate-kernel-pp", 300, "Gate threshold: median pp tokens/s")
	fs.Float64Var(&a.GateKernelTG, "gate-kernel-tg", 30, "Gate threshold: median tg tokens/s")
	fs.Float64Var(&a.GateTTFT1, "gate-ttft1-p95-ms", 1000, "Gate threshold: concurrency-1 TTFT p95 in ms")
	fs.Float64Var(&a.GateTTFTSat, "gate-ttft-saturation-p95-ms", 5000, "Gate threshold: max-concurrency TTFT p95 in ms")
	fs.Float64Var(&a.GateMinTPS, "gate-min-output-tps", 30, "Gate threshold: minimum output tokens/s")
	fs.Float64Var(&a.GateMaxErr, "gate-max-error-rate", 0, "Gate threshold: maximum request error rate")
	fs.Float64Var(&a.GateMaxVRAM, "gate-max-vram-growth-mib", 256, "Gate threshold: maximum VRAM growth in MiB")
	fs.Float64Var(&a.GateMaxDrift, "gate-max-drift-ratio", 1.5, "Gate threshold: last/first third p95 E2E ratio")
	if err := fs.Parse(argv); err != nil {
		return nil, err
	}
	a.Explicit = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { a.Explicit[f.Name] = true })
	a.ArgsMap = map[string]any{}
	fs.VisitAll(func(f *flag.Flag) {
		switch v := f.Value.(flag.Getter).Get().(type) {
		case string, int, bool, float64:
			a.ArgsMap[f.Name] = v
		default:
			a.ArgsMap[f.Name] = f.Value.String()
		}
	})

	state := loadJSONMap(filepath.Join(deployDir, "state.json"))
	if !a.Explicit["base-url"] {
		if stPort := int(fval(state, "port")); stPort > 0 {
			a.BaseURL = "http://127.0.0.1:" + strconv.Itoa(stPort)
		} else if sget(state, "base_url") != "" {
			a.BaseURL = sget(state, "base_url")
		}
	}
	norm, err := normalizeBaseURL(a.BaseURL)
	if err != nil {
		return nil, err
	}
	a.BaseURL = norm
	if a.ModelPath == "" {
		a.ModelPath = sget(state, "model_path")
	}
	if a.Context == 0 {
		if v := int(fval(state, "ctx")); v > 0 {
			a.Context = v
		}
		if a.Context == 0 {
			for _, c := range aget(state, "checks") {
				if cm, ok := c.(map[string]any); ok && sget(cm, "id") == "n_ctx" {
					if ev := int(fval(cm, "expected")); ev > 0 {
						a.Context = ev
					} else if av := int(fval(cm, "actual")); av > 0 {
						a.Context = av
					}
				}
			}
		}
	}
	if !a.Explicit["parallel"] {
		if pv := int(fval(state, "parallel")); pv > 0 {
			a.Parallel = pv
		}
	}
	if a.BenchCtk == "" {
		a.BenchCtk = strings.ToLower(sget(state, "kv"))
		if a.BenchCtk == "" {
			a.BenchCtk = "f16"
		}
	}
	if a.BenchCtv == "" {
		a.BenchCtv = strings.ToLower(sget(state, "kv"))
		if a.BenchCtv == "" {
			a.BenchCtv = "f16"
		}
	}
	if a.BenchCtk, err = normalizeValidKVLower(a.BenchCtk); err != nil {
		return nil, err
	}
	if a.BenchCtv, err = normalizeValidKVLower(a.BenchCtv); err != nil {
		return nil, err
	}
	if a.ModelPath == "" {
		return nil, fmt.Errorf("--model-path is required (no deploy/state.json fallback)")
	}
	if a.Context <= 0 {
		return nil, fmt.Errorf("--context is required (no deploy/state.json fallback)")
	}
	if a.Parallel < 1 {
		return nil, fmt.Errorf("--parallel must be >= 1")
	}
	if a.QualityLimit == 0 || a.QualityLimit < -1 {
		return nil, fmt.Errorf("--quality-limit must be positive or -1 (all rows), got %d", a.QualityLimit)
	}
	if a.QualityFile != "" && !fileExists(a.QualityFile) {
		return nil, fmt.Errorf("--quality-file not found: %s", a.QualityFile)
	}
	if !a.SkipLoad {
		if a.Requests < 1 {
			return nil, fmt.Errorf("--requests must be >= 1")
		}
		if _, err := parseConcurrencySpec(a.Concurrency); err != nil {
			return nil, err
		}
	}
	if !a.SkipSoak {
		if a.SoakConcurrency < 1 {
			return nil, fmt.Errorf("--soak-concurrency must be >= 1")
		}
		if a.SoakSeconds < 1 {
			return nil, fmt.Errorf("--soak-seconds must be >= 1")
		}
	}
	return a, nil
}

func normalizeValidKVLower(kv string) (string, error) {
	if _, ok := kvBytesPerElement(kv); !ok {
		return "", fmt.Errorf("unsupported KV type %q", kv)
	}
	return strings.ToLower(strings.TrimSpace(kv)), nil
}

func findInSubdirs(dir, name string) string {
	p := filepath.Join(dir, name)
	if fileExists(p) {
		return p
	}
	subs, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil {
		return ""
	}
	for _, s := range subs {
		if dirExists(s) {
			p = filepath.Join(s, name)
			if fileExists(p) {
				return p
			}
		}
	}
	return ""
}

func discoverExe(explicit, baseName string) string {
	if explicit != "" {
		if fileExists(explicit) {
			return explicit
		}
		return ""
	}
	deployDir := findDeployDir()
	projectDir := filepath.Dir(deployDir)
	names := []string{baseName, baseName + ".exe"}
	if runtime.GOOS == "windows" {
		names = []string{baseName + ".exe", baseName}
	}
	platformDir := runtime.GOOS + "-" + runtime.GOARCH
	legacyPlatform := platformDir
	switch platformDir {
	case "linux-amd64":
		legacyPlatform = "linux-x64"
	case "linux-arm64":
		legacyPlatform = "linux-arm64"
	case "darwin-arm64":
		legacyPlatform = "macos-arm64"
	case "darwin-amd64":
		legacyPlatform = "macos-amd64"
	case "windows-amd64":
		legacyPlatform = "windows-x64"
	}
	var roots []string
	for _, base := range []string{filepath.Join(projectDir, "runtime"), filepath.Join(deployDir, "runtime")} {
		for _, suffix := range []string{"-cuda", "-vulkan", "-cpu"} {
			roots = append(roots, filepath.Join(base, legacyPlatform+suffix), filepath.Join(base, platformDir+suffix), filepath.Join(base, legacyPlatform+suffix))
		}
		roots = append(roots, filepath.Join(base, "bundled"), filepath.Join(base, legacyPlatform))
	}
	cacheDirs, _ := filepath.Glob(filepath.Join(projectDir, "cache", "llama-*"))
	sort.Strings(cacheDirs)
	for _, cd := range cacheDirs {
		if dirExists(cd) {
			roots = append(roots, cd)
		}
	}
	for _, r := range roots {
		for _, n := range names {
			if p := findInSubdirs(r, n); p != "" {
				return p
			}
		}
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

func addCheck(checks *[]map[string]any, id string, ok bool, expected, actual any) {
	*checks = append(*checks, map[string]any{"id": id, "ok": ok, "expected": fmt.Sprint(expected), "actual": fmt.Sprint(actual)})
}

func runContract(a *AssessArgs) map[string]any {
	checks := []map[string]any{}
	details := map[string]any{}
	health, _, err := requestJSON(a.BaseURL, "GET", "/health", nil, 10)
	healthOK := err == nil && sget(health, "status") == "ok"
	healthAct := "status=ok"
	if !healthOK {
		if err != nil {
			healthAct = err.Error()
		} else {
			healthAct = "status=" + sget(health, "status")
		}
	}
	addCheck(&checks, "health", healthOK, "status=ok", healthAct)
	props, _, err := requestJSON(a.BaseURL, "GET", "/props", nil, 15)
	propsAct := "JSON object"
	if err != nil {
		propsAct = err.Error()
	} else if props != nil {
		propsAct = fmt.Sprintf("keys=%d", len(props))
	}
	addCheck(&checks, "props", err == nil && props != nil, "JSON object", propsAct)
	modelID := ""
	if props != nil {
		actualPath := sget(props, "model_path")
		addCheck(&checks, "model_path", samePath(actualPath, a.ModelPath), a.ModelPath, nonEmptyStr(actualPath, "(missing)"))
		gen := mget(props, "default_generation_settings")
		ctx, ctxOK := fget(gen, "n_ctx")
		addCheck(&checks, "n_ctx", ctxOK && int(ctx) == a.Context, a.Context, ctx)
		tmpl := sget(props, "chat_template")
		addCheck(&checks, "chat_template", tmpl != "", "non-empty", fmt.Sprintf("chars=%d", len(tmpl)))
		slots, slotsOK := fget(props, "total_slots")
		addCheck(&checks, "total_slots", slotsOK && int(slots) == a.Parallel, a.Parallel, slots)
		details["props_facts"] = map[string]any{
			"model_path": actualPath, "build_info": props["build_info"], "total_slots": slots,
			"n_ctx": ctx, "chat_template_chars": len(tmpl), "model_alias": props["model_alias"],
		}
		models, _, mErr := requestJSON(a.BaseURL, "GET", "/v1/models", nil, 15)
		data := aget(models, "data")
		if mErr == nil && len(data) > 0 {
			if m0, ok := data[0].(map[string]any); ok {
				modelID = sget(m0, "id")
				meta := m0["meta"]
				addCheck(&checks, "models_loaded", meta != nil && modelID != "", ">=1 model with non-null meta", fmt.Sprintf("models=%d meta=%v", len(data), meta != nil))
				details["model_meta"] = meta
			} else {
				addCheck(&checks, "models_loaded", false, ">=1 model with non-null meta", "first entry is not an object")
			}
		} else {
			errTxt := "empty data"
			if mErr != nil {
				errTxt = mErr.Error()
			}
			addCheck(&checks, "models_loaded", false, ">=1 model with non-null meta", errTxt)
		}
	}
	if modelID != "" {
		r := chatOnce(a.BaseURL, modelID, "hi", 1, 120)
		addCheck(&checks, "chat_non_stream", r["ok"] == true, "HTTP 200, message, finish_reason", fmt.Sprintf("status=%v message=%v finish=%s", r["status"], r["message_present"], nonEmptyStr(sget(r, "finish_reason"), "(missing)")))
		rs := chatStreamOnce(a.BaseURL, modelID, "hi", 8, 120)
		addCheck(&checks, "chat_stream", rs["ok"] == true, "HTTP 200 SSE, output tokens, finish_reason", fmt.Sprintf("status=%v tokens=%v finish=%s", rs["status"], rs["output_tokens"], nonEmptyStr(sget(rs, "finish_reason"), "(missing)")))
		details["stream_smoke_timing"] = map[string]any{"ttft_ms": rs["ttft_ms"], "e2e_ms": rs["e2e_ms"], "output_tokens": rs["output_tokens"]}
	} else {
		addCheck(&checks, "chat_non_stream", false, "HTTP 200, message, finish_reason", "not run: model id unavailable")
		addCheck(&checks, "chat_stream", false, "HTTP 200, message, finish_reason", "not run: model id unavailable")
	}
	iface := loadJSONMap(a.InterfaceFile)
	if iface == nil {
		addCheck(&checks, "interface_file", false, "readable JSON at "+a.InterfaceFile, "missing or unreadable")
	} else {
		u, _ := url.Parse(a.BaseURL)
		port := endpointPort(u)
		wantBase := a.BaseURL
		if gotNorm, err := normalizeBaseURL(sget(iface, "base_url")); err == nil {
			// Accept both root URL and root+/v1 in service_interface.json.
			wantBaseNoV1 := strings.TrimSuffix(wantBase, "/v1")
			gotBaseNoV1 := strings.TrimSuffix(gotNorm, "/v1")
			if gotBaseNoV1 == wantBaseNoV1 || gotNorm == wantBase {
				wantBase = gotNorm
			}
		}
		gotBase := strings.TrimRight(sget(iface, "base_url"), "/")
		baseMatch := gotBase == wantBase
		if gb, err := normalizeBaseURL(gotBase); err == nil {
			gbNoV1 := strings.TrimSuffix(gb, "/v1")
			wbNoV1 := strings.TrimSuffix(a.BaseURL, "/v1")
			baseMatch = baseMatch || gbNoV1 == wbNoV1 || gb == a.BaseURL
		}
		ip, _ := fget(iface, "port")
		samp := mget(iface, "sampling")
		tp, tOK := fget(samp, "temperature")
		tv, pOK := fget(samp, "top_p")
		sv, sOK := fget(samp, "seed")
		addCheck(&checks, "interface.base_url", baseMatch, a.BaseURL, gotBase)
		addCheck(&checks, "interface.port", int(ip) == port, port, iface["port"])
		addCheck(&checks, "interface.model", sget(iface, "model") == filepath.Base(a.ModelPath), filepath.Base(a.ModelPath), iface["model"])
		addCheck(&checks, "interface.openai_compatible", iface["openai_compatible"] == true, true, iface["openai_compatible"])
		addCheck(&checks, "interface.chat_path", sget(iface, "chat_path") == "/v1/chat/completions", "/v1/chat/completions", iface["chat_path"])
		addCheck(&checks, "interface.models_path", sget(iface, "models_path") == "/v1/models", "/v1/models", iface["models_path"])
		addCheck(&checks, "interface.sampling", tOK && tp == 0 && pOK && tv == 1 && sOK && sv == 0, "temperature=0 top_p=1 seed=0", fmt.Sprint(samp))
	}
	// /metrics returns Prometheus text exposition, not JSON.
	_, mStatus, mErr := requestText(a.BaseURL, "GET", "/metrics", nil, 10)
	if mErr == nil && mStatus == 200 {
		details["metrics_endpoint"] = "available"
	} else if mErr != nil {
		details["metrics_endpoint"] = "not available: " + mErr.Error()
	} else {
		details["metrics_endpoint"] = fmt.Sprintf("not available: HTTP %d", mStatus)
	}
	allOK := true
	for _, c := range checks {
		if c["ok"] != true {
			allOK = false
		}
	}
	return map[string]any{"status": "completed", "ok": allOK, "checks": checks, "details": details, "model_id": modelID, "props": props}
}

func nonEmptyStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func runKernel(a *AssessArgs) map[string]any {
	base := map[string]any{"status": "not_run", "ok": false, "rows": []map[string]any{}, "error": ""}
	bench := discoverExe(a.LlamaBench, "llama-bench")
	if bench == "" {
		base["error"] = "llama-bench executable not found"
		return base
	}
	cmd := []string{bench, "-m", a.ModelPath, "-p", strconv.Itoa(a.BenchPrompt), "-n", a.BenchGens,
		"-d", a.BenchDepths, "-r", strconv.Itoa(a.KernelReps), "-ngl", "99",
		"-ctk", a.BenchCtk, "-ctv", a.BenchCtv, "-fa", "on", "-o", "json"}
	if a.BenchFitMiB > 0 {
		cmd = append(cmd, "-fitt", strconv.Itoa(a.BenchFitMiB))
	}
	rc, out, stderr := runCapture(cmd, a.KernelTimeout)
	base["command"] = cmd
	base["exit_code"] = rc
	if len(stderr) > 800 {
		stderr = stderr[len(stderr)-800:]
	}
	base["stderr_tail"] = stderr
	if rc != 0 {
		base["status"] = "failed"
		base["error"] = fmt.Sprintf("llama-bench exit %d", rc)
		return base
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		base["status"] = "failed"
		base["error"] = "cannot parse llama-bench JSON: " + err.Error()
		base["stdout_head"] = truncRunes(out, 200)
		return base
	}
	keep := []string{"test", "n_prompt", "n_gen", "n_depth", "avg_ts", "stddev_ts", "samples_ts", "backends", "n_gpu_layers", "n_threads", "flash_attn", "type_k", "type_v", "build_commit", "build_number", "model_filename", "model_type", "model_size", "gpu_info"}
	outRows := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		rr := map[string]any{}
		for _, k := range keep {
			if v, ok := r[k]; ok {
				rr[k] = v
			}
		}
		var samples []float64
		for _, x := range aget(r, "samples_ts") {
			if v, ok := x.(float64); ok {
				samples = append(samples, v)
			}
		}
		rr["samples_ts"] = samples
		if len(samples) > 0 {
			sum := 0.0
			for _, v := range samples {
				sum += v
			}
			mean := sum / float64(len(samples))
			rr["median_ts"] = roundN(median(samples), 2)
			if mean > 0 {
				rr["cv_ts"] = roundN(stddev(samples)/mean, 4)
			} else {
				rr["cv_ts"] = 0.0
			}
		} else {
			rr["median_ts"] = r["avg_ts"]
			rr["cv_ts"] = nil
		}
		outRows = append(outRows, rr)
	}
	base["rows"] = outRows
	base["status"] = "completed"
	base["ok"] = len(outRows) > 0
	return base
}

func checkFlag(help string, names ...string) bool {
	for _, n := range names {
		re := regexp.MustCompile(`(^|[^\w-])` + regexp.QuoteMeta(n) + `\b`)
		if re.MatchString(help) {
			return true
		}
	}
	return false
}

// allowedValuesFor extracts allowed values listed on the help line of a flag.
func allowedValuesFor(help, flagName string) map[string]bool {
	out := map[string]bool{}
	re := regexp.MustCompile(`(?m)^\s*[^\n]*` + regexp.QuoteMeta(flagName) + `[^\n]*allowed values:\s*([^\n]+)`)
	for _, m := range re.FindAllStringSubmatch(help, -1) {
		for _, tok := range strings.Split(m[1], ",") {
			t := strings.ToLower(strings.TrimSpace(tok))
			if t != "" {
				out[t] = true
			}
		}
	}
	return out
}

func runParameters(a *AssessArgs, contract, kernel map[string]any) map[string]any {
	result := map[string]any{"status": "not_run", "ok": false, "checks": []map[string]any{}, "error": ""}
	server := discoverExe(a.ServerExe, "llama-server")
	if server == "" {
		result["error"] = "llama-server executable not found"
		return result
	}
	rc, stdout, stderr := runCapture([]string{server, "--help"}, 60)
	help := stdout + "\n" + stderr
	result["server_exe"] = server
	result["help_exit"] = rc
	if rc != 0 || strings.TrimSpace(help) == "" {
		result["error"] = "llama-server --help failed: " + truncRunes(stderr, 200)
		return result
	}
	sum := sha256.Sum256([]byte(help))
	result["help_sha256"] = hex.EncodeToString(sum[:])
	props := mget(contract, "props")
	gen := mget(props, "default_generation_settings")
	ctx, ctxOK := fget(gen, "n_ctx")
	slots, slotsOK := fget(props, "total_slots")

	// Runtime deployment record from state.json (same port) is used only for
	// fields /props does not expose; source is stated explicitly.
	state := loadJSONMap(filepath.Join(findDeployDir(), "state.json"))
	stateSameServer := false
	u, _ := url.Parse(a.BaseURL)
	port := endpointPort(u)
	if stPort := int(fval(state, "port")); stPort > 0 && stPort == port {
		stateSameServer = true
	}

	var checks []map[string]any
	add := func(name, used string, documented bool, allowed string, runtimeV any, expected any, ok bool, note string) {
		checks = append(checks, map[string]any{"name": name, "used": used, "documented": documented, "allowed": allowed, "runtime_value": runtimeV, "expected": expected, "ok": ok, "note": note})
	}
	modelDoc := checkFlag(help, "--model")
	add("model", "-m "+a.ModelPath, modelDoc, "path", props["model_path"], a.ModelPath,
		modelDoc && props != nil && sget(props, "model_path") != "" && samePath(sget(props, "model_path"), a.ModelPath), "runtime model verified via /props.model_path")
	ctxDoc := checkFlag(help, "--ctx-size", "-c")
	add("context", "-c "+strconv.Itoa(a.Context), ctxDoc, "N (0 = loaded from model)", ctx, a.Context,
		ctxDoc && ctxOK && int(ctx) == a.Context, "runtime n_ctx verified via /props.default_generation_settings.n_ctx")

	nglDoc := checkFlag(help, "--gpu-layers", "--n-gpu-layers")
	wantNGL := ""
	switch stateOff := strings.ToLower(sget(state, "offload")); stateOff {
	case "partial":
		wantNGL = "auto"
	case "cpu":
		wantNGL = "0"
	case "full":
		wantNGL = "99"
	}
	nglOK := nglDoc
	nglActual, nglExp := "not exposed in /props", "valid --gpu-layers flag"
	nglNote := "llama-server /props does not expose n_gpu_layers; verified official flag availability (no CUDA-only assumption)"
	if stateSameServer && sget(state, "ngl") != "" {
		stNGL := sget(state, "ngl")
		nglActual = "state.json ngl=" + stNGL
		if wantNGL != "" {
			nglExp = wantNGL
			nglOK = nglOK && strings.EqualFold(stNGL, wantNGL)
		} else {
			nglOK = nglOK && stNGL != "0"
		}
		nglNote = "verified recorded deployment -ngl from state.json for same port (llama-server /props does not expose ngl)"
	}
	add("gpu_layers", "ngl="+nglActual, nglDoc, "integer, auto, or all (any backend)", nglActual, nglExp, nglOK, nglNote)

	okK, okV := checkFlag(help, "--cache-type-k"), checkFlag(help, "--cache-type-v")
	allowedK := allowedValuesFor(help, "--cache-type-k")
	allowedV := allowedValuesFor(help, "--cache-type-v")
	ctk, ctv := strings.ToLower(a.BenchCtk), strings.ToLower(a.BenchCtv)
	kAllowed := len(allowedK) == 0 || allowedK[ctk]
	vAllowed := len(allowedV) == 0 || allowedV[ctv]
	kvOK := okK && okV && kAllowed && vAllowed
	kvNote := "KV types verified against official --help allowed values"
	if stateSameServer && sget(state, "kv") != "" {
		stKV := strings.ToLower(sget(state, "kv"))
		kvOK = kvOK && stKV == ctk
		kvNote = fmt.Sprintf("deployed KV in state.json is %s; bench KV aligned to %s", stKV, ctv)
	}
	add("cache_type_kv", fmt.Sprintf("--cache-type-k %s --cache-type-v %s", ctk, ctv), okK && okV, "allowed list from --help",
		kvNote, fmt.Sprintf("%s/%s", ctk, ctv), kvOK, kvNote)

	faDoc := checkFlag(help, "--flash-attn")
	add("flash_attn", "--flash-attn on", faDoc, "on / off / auto (or flag switch)", "flag documented in --help", "supported flash-attn flag",
		faDoc, "llama-server /props does not expose flash_attn; verified official flag availability")
	pDoc := checkFlag(help, "--parallel")
	add("parallel", "--parallel "+strconv.Itoa(a.Parallel), pDoc, "N", props["total_slots"], a.Parallel, pDoc && slotsOK && int(slots) == a.Parallel, "runtime total_slots verified via /props")
	hDoc := checkFlag(help, "--host")
	host := ""
	if u != nil {
		host = u.Hostname()
	}
	add("host", "--host "+host, hDoc, "IP or hostname", host, host, hDoc && host != "", "connected server host verified")
	portDoc := checkFlag(help, "--port")
	portOK := portDoc && port > 0
	portNote := "endpoint reachable at requested port"
	if stateSameServer {
		portOK = portOK && int(fval(state, "port")) == port
		portNote = "BaseURL port matches state.json recorded port"
	}
	add("port", "--port "+strconv.Itoa(port), portDoc, "PORT", port, port, portOK, portNote)

	allOK := true
	for _, c := range checks {
		if c["ok"] != true {
			allOK = false
		}
	}
	result["checks"] = checks
	result["status"] = "completed"
	result["ok"] = allOK
	return result
}

// parseConcurrencySpec validates custom comma-separated positive ints.
func parseConcurrencySpec(spec string) ([]int, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" || strings.EqualFold(trimmed, "auto") {
		return nil, nil
	}
	m := map[int]bool{}
	for _, s := range strings.Split(trimmed, ",") {
		s = strings.TrimSpace(s)
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid --concurrency entry %q (expected positive integers or auto)", s)
		}
		m[n] = true
	}
	var out []int
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out, nil
}

func concurrencyLevels(spec string, slots int) []int {
	if slots < 1 {
		slots = 1
	}
	if strings.TrimSpace(spec) == "" || strings.EqualFold(strings.TrimSpace(spec), "auto") {
		m := map[int]bool{1: true, slots * 2: true, slots * 4: true}
		var out []int
		for k := range m {
			out = append(out, k)
		}
		sort.Ints(out)
		return out
	}
	out, _ := parseConcurrencySpec(spec)
	return out
}

func fetchModelID(baseURL string) string {
	mj, _, err := requestJSON(baseURL, "GET", "/v1/models", nil, 10)
	if err != nil {
		return ""
	}
	if data := aget(mj, "data"); len(data) > 0 {
		if m0, ok := data[0].(map[string]any); ok {
			return sget(m0, "id")
		}
	}
	return ""
}

func runLoad(a *AssessArgs, modelID string) map[string]any {
	result := map[string]any{"status": "not_run", "ok": false, "levels": []map[string]any{}, "error": ""}
	if modelID == "" {
		result["error"] = "model id unavailable"
		return result
	}
	warm := chatStreamOnce(a.BaseURL, modelID, "hello", 8, a.Timeout)
	result["warmup"] = map[string]any{"ok": warm["ok"], "e2e_ms": warm["e2e_ms"]}
	slots := a.Parallel
	if strings.TrimSpace(a.Concurrency) == "" || strings.EqualFold(strings.TrimSpace(a.Concurrency), "auto") {
		if props, _, err := requestJSON(a.BaseURL, "GET", "/props", nil, 10); err == nil {
			if v, ok := fget(props, "total_slots"); ok {
				slots = int(v)
			}
		}
	}
	if slots < 1 {
		slots = 1
	}
	levelsToRun := concurrencyLevels(a.Concurrency, slots)
	if len(levelsToRun) == 0 {
		result["status"] = "failed"
		result["error"] = "no valid concurrency levels resolved"
		return result
	}
	result["requested_concurrency"] = a.Concurrency
	result["total_slots"] = slots
	result["resolved_concurrency"] = levelsToRun
	levels := make([]map[string]any, 0, len(levelsToRun))
	for _, conc := range levelsToRun {
		results := make([]map[string]any, 0, a.Requests)
		for batch := 0; batch < a.Requests; batch += conc {
			count := a.Requests - batch
			if count > conc {
				count = conc
			}
			startGate := make(chan struct{})
			got := make([]map[string]any, count)
			var wg sync.WaitGroup
			for i := 0; i < count; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-startGate
					prompt := fmt.Sprintf("[load c%d r%d] %s", conc, batch+idx, promptText)
					got[idx] = chatStreamOnce(a.BaseURL, modelID, prompt, a.MaxTokens, a.Timeout)
				}(i)
			}
			close(startGate)
			wg.Wait()
			results = append(results, got...)
		}
		stats := summarizeRequests(results)
		stats["concurrency"] = conc
		stats["max_tokens"] = a.MaxTokens
		levels = append(levels, stats)
		var p95 any
		if t := mget(stats, "ttft_ms"); t != nil {
			p95 = t["p95"]
		}
		fmt.Printf("[assess] load c=%d ok=%d/%d ttft_p95=%v ms output_tps=%v\n", conc, stats["ok"], stats["requests"], p95, stats["output_tps"])
	}
	result["levels"] = levels
	result["status"] = "completed"
	ok := true
	for _, l := range levels {
		if int(fval(l, "errors")) != 0 {
			ok = false
		}
	}
	result["ok"] = ok
	return result
}

func runSoak(a *AssessArgs, modelID string) map[string]any {
	result := map[string]any{"status": "not_run", "ok": false, "error": ""}
	if modelID == "" {
		result["error"] = "model id unavailable"
		return result
	}
	start := monoSec()
	deadline := start + float64(a.SoakSeconds)
	var mu sync.Mutex
	results := []map[string]any{}
	var samples []map[string]any
	doneCount := 0
	appendSample := func(t float64) {
		if g := gpuSample(); len(g) > 0 {
			// Sum memory across GPUs so multi-GPU runs on non-0 cards are covered.
			sumUsed := 0.0
			sumTotal := 0.0
			for _, row := range g {
				sumUsed += fval(row, "memory_used_mib")
				sumTotal += fval(row, "memory_total_mib")
			}
			samples = append(samples, map[string]any{"t_s": roundN(t-start, 1), "memory_used_mib": sumUsed, "memory_total_mib": sumTotal})
		}
	}
	appendSample(start)
	var wg sync.WaitGroup
	for i := 0; i < a.SoakConcurrency; i++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			idx := offset
			for monoSec() < deadline {
				prompt := fmt.Sprintf("[soak #%d] %s", idx, promptText)
				r := chatStreamOnce(a.BaseURL, modelID, prompt, a.MaxTokens, a.Timeout)
				mu.Lock()
				results = append(results, r)
				doneCount++
				mu.Unlock()
				idx += a.SoakConcurrency
			}
		}(i)
	}
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
loop:
	for {
		select {
		case <-finished:
			break loop
		case <-time.After(5 * time.Second):
			mu.Lock()
			n := doneCount
			mu.Unlock()
			appendSample(monoSec())
			fmt.Printf("[assess] soak t=%.0fs/%ds requests_done=%d\n", monoSec()-start, a.SoakSeconds, n)
		}
	}
	appendSample(monoSec())
	elapsed := roundN(monoSec()-start, 1)
	stats := summarizeRequests(results)
	stats["configured_seconds"] = a.SoakSeconds
	stats["elapsed_seconds"] = elapsed
	stats["concurrency"] = a.SoakConcurrency
	stats["max_tokens"] = a.MaxTokens
	var ordered []map[string]any
	for _, r := range results {
		if r["ok"] == true {
			ordered = append(ordered, r)
		}
	}
	sort.Slice(ordered, func(i, j int) bool { return fval(ordered[i], "started") < fval(ordered[j], "started") })
	third := len(ordered) / 3
	var drift any
	var firstE2E, lastE2E []float64
	if third >= 3 {
		for i := 0; i < third; i++ {
			firstE2E = append(firstE2E, fval(ordered[i], "e2e_ms"))
		}
		for i := len(ordered) - third; i < len(ordered); i++ {
			lastE2E = append(lastE2E, fval(ordered[i], "e2e_ms"))
		}
		pLast, pFirst := pct(lastE2E, 95), pct(firstE2E, 95)
		if pLast != nil && pFirst != nil && *pFirst > 0 {
			drift = roundN(*pLast/math.Max(*pFirst, 0.001), 3)
		}
	}
	stats["drift_ratio_last_vs_first_p95"] = drift
	stats["first_third_e2e_ms"] = dist(firstE2E)
	stats["last_third_e2e_ms"] = dist(lastE2E)
	if len(samples) > 1 {
		mem := make([]float64, 0, len(samples))
		mx := 0.0
		for _, s := range samples {
			v := fval(s, "memory_used_mib")
			mem = append(mem, v)
			if v > mx {
				mx = v
			}
		}
		growth := roundN(mem[len(mem)-1]-mem[0], 1)
		growthMax := roundN(mx-mem[0], 1)
		stats["gpu"] = map[string]any{
			"samples": len(samples), "memory_used_mib_start": mem[0], "memory_used_mib_end": mem[len(mem)-1],
			"memory_used_mib_max": mx, "memory_growth_mib": math.Max(growth, growthMax),
			"memory_end_growth_mib": growth,
		}
	}
	for k, v := range stats {
		result[k] = v
	}
	result["samples"] = samples
	result["status"] = "completed"
	result["ok"] = int(fval(stats, "errors")) == 0
	return result
}

var (
	// finalAnswerRe requires #### immediately followed by a number (not a Markdown
	// heading like "#### Step 3: ..." which has a letter after ####).
	finalAnswerRe = regexp.MustCompile(`####\s*(-?\$?\d[\d,]*(?:\.\d+)?)`)
	numRe         = regexp.MustCompile(`-?\d[\d,]*(?:\.\d+)?`)
)

func extractStrict(content string) (string, string) {
	ms := finalAnswerRe.FindAllStringSubmatch(content, -1)
	if len(ms) == 0 {
		return "", ""
	}
	raw := strings.TrimSpace(ms[len(ms)-1][1])
	m := strings.ReplaceAll(raw, ",", "")
	return m, truncRunes(raw, 80)
}

func extractFlexible(content string) string {
	ms := numRe.FindAllString(content, -1)
	if len(ms) == 0 {
		return ""
	}
	return strings.ReplaceAll(ms[len(ms)-1], ",", "")
}

func extractGold(ans string) string {
	if ms := finalAnswerRe.FindAllStringSubmatch(ans, -1); len(ms) > 0 {
		return strings.ReplaceAll(ms[len(ms)-1][1], ",", "")
	}
	lines := strings.Split(strings.ReplaceAll(ans, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		return extractFlexible(lines[i])
	}
	return extractFlexible(ans)
}

func numEqual(a, b string) bool {
	fa, ea := strconv.ParseFloat(strings.ReplaceAll(a, ",", ""), 64)
	fb, eb := strconv.ParseFloat(strings.ReplaceAll(b, ",", ""), 64)
	return ea == nil && eb == nil && math.Abs(fa-fb) < 1e-6
}

func wilsonCI(ok, n int) []float64 {
	if n <= 0 {
		return nil
	}
	z, p := 1.96, float64(ok)/float64(n)
	den := 1 + z*z/float64(n)
	center := (p + z*z/(2*float64(n))) / den
	half := z * math.Sqrt(p*(1-p)/float64(n)+z*z/(4*float64(n)*float64(n))) / den
	lo := math.Max(0, center-half)
	hi := math.Min(1, center+half)
	return []float64{roundN(lo, 4), roundN(hi, 4)}
}

func runQuality(a *AssessArgs, modelID string) map[string]any {
	result := map[string]any{"status": "not_run", "ok": false, "cases": []map[string]any{}, "error": ""}
	if a.QualityFile == "" {
		result["error"] = "no --quality-file supplied"
		return result
	}
	if modelID == "" {
		result["error"] = "model id unavailable"
		return result
	}
	b, err := os.ReadFile(a.QualityFile)
	if err != nil {
		result["status"] = "failed"
		result["error"] = "quality file read error: " + err.Error()
		return result
	}
	var rows []map[string]any
	for _, line := range strings.Split(string(bytesTrimBOM(b)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			rows = append(rows, m)
		}
	}
	allRows := rows
	total := len(allRows)
	if total == 0 {
		result["status"] = "failed"
		result["error"] = "no valid JSONL records in quality file"
		return result
	}
	if !a.QualityRandom {
		n := a.QualityLimit
		if n < 0 || n > total {
			n = total
		}
		rows = rows[:n]
	}
	selection := "first N rows in file"
	if a.QualityRandom {
		n := a.QualityLimit
		if n < 0 || n > total {
			n = total
		}
		if n <= 0 {
			result["status"] = "failed"
			result["error"] = "quality limit resolved to zero cases"
			return result
		}
		perm := rand.New(rand.NewSource(int64(a.QualitySeed))).Perm(total)
		idxs := perm[:n]
		sort.Ints(idxs)
		chosen := make([]map[string]any, 0, n)
		for _, i := range idxs {
			chosen = append(chosen, allRows[i])
		}
		rows = chosen
		selection = fmt.Sprintf("random sample without replacement, seed=%d", a.QualitySeed)
	}
	var seedVal any
	if a.QualityRandom {
		seedVal = a.QualitySeed
	}
	result["dataset"] = map[string]any{"path": a.QualityFile, "name": a.QualityName, "total_in_file": total, "used": len(rows), "selection": selection, "seed": seedVal}
	strictOK, flexOK, completed := 0, 0, 0
	cases := make([]map[string]any, 0, len(rows))
	for i, row := range rows {
		q := sget(row, "question")
		gold := extractGold(sget(row, "answer"))
		prompt := "Solve the following grade-school math problem. Think step by step, then write the final answer on a new line in the form: #### <number>.\n\nProblem:\n" + q
		r := chatOnce(a.BaseURL, modelID, prompt, a.QualityMaxTokens, a.Timeout)
		content := sget(r, "content")
		strict, _ := extractStrict(content)
		flex := extractFlexible(content)
		sp := r["ok"] == true && gold != "" && strict != "" && numEqual(strict, gold)
		fp := r["ok"] == true && gold != "" && flex != "" && numEqual(flex, gold)
		if r["ok"] == true {
			completed++
		}
		if sp {
			strictOK++
		}
		if fp {
			flexOK++
		}
		content1 := strings.Join(strings.Fields(content), " ")
		var ct any
		if u := mget(r, "usage"); u != nil {
			ct = u["completion_tokens"]
		}
		var goldV, strictV, flexV any
		if gold != "" {
			goldV = gold
		}
		if strict != "" {
			strictV = strict
		}
		if flex != "" {
			flexV = flex
		}
		cases = append(cases, map[string]any{"index": i, "ok": r["ok"], "error": r["error"], "gold": goldV, "strict_value": strictV, "flexible_value": flexV, "strict_pass": sp, "flexible_pass": fp, "e2e_ms": r["e2e_ms"], "finish_reason": r["finish_reason"], "output_tokens": ct, "answer_preview": truncRunes(content1, 240)})
		fmt.Printf("[assess] quality %d/%d strict=%d flex=%d\n", i+1, len(rows), strictOK, flexOK)
	}
	n := len(rows)
	var sAcc, fAcc any
	if n > 0 {
		sAcc = roundN(float64(strictOK)/float64(n), 4)
		fAcc = roundN(float64(flexOK)/float64(n), 4)
	}
	result["completed"] = completed
	result["strict_accuracy"] = sAcc
	result["flexible_accuracy"] = fAcc
	result["strict_ci95_wilson"] = wilsonCI(strictOK, n)
	result["cases"] = cases
	if n > 0 {
		result["status"] = "completed"
	} else {
		result["status"] = "failed"
	}
	result["ok"] = n > 0 && completed == n
	result["note"] = "Accuracy is recorded as a baseline without an accuracy threshold; the F.quality gate only checks that all subset requests completed."
	return result
}
