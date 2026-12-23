// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func gateGroup(id string) string {
	switch id {
	case "A.contract", "B.parameters", "D.error_rate", "E.error_rate", "E.vram_growth", "E.drift":
		return "deployment"
	case "F.quality":
		return "quality"
	}
	if strings.HasSuffix(id, ".required") {
		return "deployment"
	}
	return "slo"
}

func layerStatusOK(l map[string]any) bool {
	return l != nil && sget(l, "status") == "completed"
}

func parseFirstPositiveInts(spec string) []int {
	var out []int
	for _, part := range strings.Split(spec, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

func firstDepth(spec string) int {
	for _, part := range strings.Split(spec, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err == nil && n >= 0 {
			return n
		}
	}
	return 0
}

func preferredTG(a *AssessArgs) int {
	gens := parseFirstPositiveInts(a.BenchGens)
	if len(gens) == 0 {
		return 128
	}
	for _, g := range gens {
		if g == 128 {
			return g
		}
	}
	return gens[0]
}

func evalGates(a *AssessArgs, layers map[string]any) []map[string]any {
	gates := []map[string]any{}
	add := func(id, desc, threshold string, actual any, pass bool) {
		gates = append(gates, map[string]any{"id": id, "description": desc, "group": gateGroup(id), "threshold": threshold, "actual": actual, "pass": pass})
	}
	// Core layers A-E: skipped, not_run or failed never disappear silently; they
	// always emit a failing gate so overall can never become a false PASS.
	layerOrFail := func(key, id, desc string) (map[string]any, bool) {
		l := mget(layers, key)
		if layerStatusOK(l) {
			return l, true
		}
		st := "not_run"
		if l != nil && sget(l, "status") != "" {
			st = sget(l, "status")
		}
		detail := sget(l, "error")
		if detail == "" {
			detail = st
		}
		add(id, desc+"（该层未成功执行）", "layer status = completed", fmt.Sprintf("%s: %s", st, detail), false)
		return nil, false
	}

	c, cOK := layerOrFail("contract", "A.contract", "部署与接口契约全部通过")
	if cOK {
		checks := aget(c, "checks")
		okN := 0
		for _, x := range checks {
			if m, ok := x.(map[string]any); ok && m["ok"] == true {
				okN++
			}
		}
		add("A.contract", "部署与接口契约全部通过", "all checks ok", fmt.Sprintf("%d/%d", okN, len(checks)), c["ok"] == true)
	}
	p, pOK := layerOrFail("parameters", "B.parameters", "部署参数有官方 help 证据且运行值一致")
	if pOK {
		checks := aget(p, "checks")
		okN := 0
		for _, x := range checks {
			if m, ok := x.(map[string]any); ok && m["ok"] == true {
				okN++
			}
		}
		add("B.parameters", "部署参数有官方 help 证据且运行值一致", "all checks ok", fmt.Sprintf("%d/%d", okN, len(checks)), p["ok"] == true)
	}
	k, kOK := layerOrFail("kernel", "C.kernel", "llama-bench kernel throughput")
	if kOK {
		ppTarget, tgTarget, depthTarget := a.BenchPrompt, preferredTG(a), firstDepth(a.BenchDepths)
		var pp, tg *float64
		for _, x := range aget(k, "rows") {
			r, _ := x.(map[string]any)
			npr, nge, nd := int(fval(r, "n_prompt")), int(fval(r, "n_gen")), int(fval(r, "n_depth"))
			v, ok := fget(r, "median_ts")
			if !ok {
				v, ok = fget(r, "avg_ts")
			}
			if ok && npr == ppTarget && nge == 0 && nd == depthTarget {
				vv := v
				pp = &vv
			}
			if ok && npr == 0 && nge == tgTarget && nd == depthTarget {
				vv := v
				tg = &vv
			}
		}
		var ppV, tgV any
		if pp != nil {
			ppV = roundN(*pp, 2)
		}
		if tg != nil {
			tgV = roundN(*tg, 2)
		}
		add("C.kernel.pp", fmt.Sprintf("pp%d (depth %d) 吞吐中位数", ppTarget, depthTarget), fmt.Sprintf(">= %v t/s", a.GateKernelPP), ppV, pp != nil && *pp >= a.GateKernelPP)
		add("C.kernel.tg", fmt.Sprintf("tg%d (depth %d) 吞吐中位数", tgTarget, depthTarget), fmt.Sprintf(">= %v t/s", a.GateKernelTG), tgV, tg != nil && *tg >= a.GateKernelTG)
	}
	l, lOK := layerOrFail("load", "D.error_rate", "所有并发级错误率")
	if lOK {
		levels := aget(l, "levels")
		by := map[int]map[string]any{}
		maxErr := 0.0
		for _, x := range levels {
			m, _ := x.(map[string]any)
			by[int(fval(m, "concurrency"))] = m
			maxErr = math.Max(maxErr, fval(m, "error_rate"))
		}
		add("D.error_rate", "所有并发级错误率", fmt.Sprintf("<= %v", a.GateMaxErr), maxErr, maxErr <= a.GateMaxErr)
		slots := int(fval(l, "total_slots"))
		if slots < 1 {
			slots = a.Parallel
		}
		targets := concurrencyLevels(a.Concurrency, slots)
		if r, ok := l["resolved_concurrency"].([]int); ok && len(r) > 0 {
			targets = r
		}
		maxLevel := 1
		if len(targets) > 0 {
			maxLevel = targets[len(targets)-1]
		}
		for _, conc := range targets {
			x := by[conc]
			if x == nil {
				add(fmt.Sprintf("D.c%d.required", conc), fmt.Sprintf("必须测并发 %d", conc), "present", "missing", false)
				continue
			}
			if conc == 1 {
				t := mget(x, "ttft_ms")
				v, ok := fget(t, "p95")
				var vv any
				if ok {
					vv = v
				}
				add(fmt.Sprintf("D.c%d.ttft", conc), "并发 1 TTFT p95", fmt.Sprintf("<= %v ms", a.GateTTFT1), vv, ok && v <= a.GateTTFT1)
			}
			if conc == maxLevel && maxLevel != 1 {
				t := mget(x, "ttft_ms")
				v, ok := fget(t, "p95")
				var vv any
				if ok {
					vv = v
				}
				add(fmt.Sprintf("D.c%d.ttft", conc), fmt.Sprintf("最高并发档 %d TTFT p95", conc), fmt.Sprintf("<= %v ms", a.GateTTFTSat), vv, ok && v <= a.GateTTFTSat)
			}
			v, ok := fget(x, "output_tps")
			var vv any
			if ok {
				vv = v
			}
			add(fmt.Sprintf("D.c%d.output_tps", conc), fmt.Sprintf("并发 %d 输出吞吐", conc), fmt.Sprintf(">= %v token/s", a.GateMinTPS), vv, ok && v >= a.GateMinTPS)
		}
	}
	s, sOK := layerOrFail("soak", "E.error_rate", "长稳压测错误率")
	if sOK {
		er, erOK := fget(s, "error_rate")
		add("E.error_rate", "长稳压测错误率", fmt.Sprintf("<= %v", a.GateMaxErr), s["error_rate"], erOK && er <= a.GateMaxErr)
		tps, tpsOK := fget(s, "output_tps")
		add("E.output_tps", "长稳压测输出吞吐", fmt.Sprintf(">= %v token/s", a.GateMinTPS), s["output_tps"], tpsOK && tps >= a.GateMinTPS)
		if gpu := mget(s, "gpu"); gpu != nil {
			g, gOK := fget(gpu, "memory_growth_mib")
			add("E.vram_growth", "长稳压测显存最大增量", fmt.Sprintf("<= %v MiB", a.GateMaxVRAM), gpu["memory_growth_mib"], gOK && g <= a.GateMaxVRAM)
		} else {
			add("E.vram_growth", "长稳压测显存增长（本机无可用 GPU 显存遥测时不适用）", fmt.Sprintf("<= %v MiB 或 N/A（无 nvidia-smi 遥测）", a.GateMaxVRAM), "telemetry not available on host", true)
		}
		d, dOK := fget(s, "drift_ratio_last_vs_first_p95")
		add("E.drift", "后段/前段 p95 端到端延迟比", fmt.Sprintf("<= %v", a.GateMaxDrift), s["drift_ratio_last_vs_first_p95"], dOK && d <= a.GateMaxDrift)
	}
	if q := mget(layers, "quality"); q != nil {
		if layerStatusOK(q) {
			// Quality accuracy is recorded as baseline without an accuracy gate;
			// F.quality checks that all subset requests completed successfully.
			add("F.quality", "GSM8K 子集评测请求全部完成（准确率记录为基线，不设准确率门限）", "all requests completed", fmt.Sprintf("strict=%v flexible=%v n=%v", q["strict_accuracy"], q["flexible_accuracy"], fval(mget(q, "dataset"), "used")), q["ok"] == true)
		} else {
			st := sget(q, "status")
			detail := nonEmptyStr(sget(q, "error"), st)
			add("F.quality", "GSM8K 子集评测请求全部完成（准确率记录为基线，不设准确率门限）", "all requests completed", detail, false)
		}
	}
	return gates
}

type gateSummary struct {
	overall bool
	depOK   bool
	sloOK   bool
	qOK     any
	passN   int
	failN   int
}

func summarizeGates(gates []map[string]any, qualityEvaluated bool) gateSummary {
	gs := gateSummary{overall: true, depOK: true, sloOK: true}
	if qualityEvaluated {
		gs.qOK = true
	} else {
		gs.qOK = nil
	}
	depSeen := false
	sloSeen := false
	for _, g := range gates {
		p := g["pass"] == true
		if p {
			gs.passN++
		} else {
			gs.failN++
			gs.overall = false
		}
		switch g["group"] {
		case "deployment":
			depSeen = true
			if !p {
				gs.depOK = false
			}
		case "slo":
			sloSeen = true
			if !p {
				gs.sloOK = false
			}
		case "quality":
			if !p {
				gs.qOK = false
			}
		}
	}
	if !depSeen {
		gs.depOK = false
	}
	if !sloSeen {
		gs.sloOK = false
	}
	return gs
}

func fmtAny(v any) string {
	if v == nil {
		return "-"
	}
	switch x := v.(type) {
	case float64:
		return strconv.FormatFloat(roundN(x, 3), 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

func renderMD(report map[string]any) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 部署验收报告（llm-tool）\n\n")
	fmt.Fprintf(&b, "- 生成时间（UTC）：%s\n", report["created_at"])
	target := mget(report, "target")
	fmt.Fprintf(&b, "- 目标：`%s`\n", target["base_url"])
	fmt.Fprintf(&b, "- 模型：`%s`，期望上下文：%v\n", target["model_path"], target["context"])
	yn := func(v any) string {
		if v == true {
			return "PASS"
		}
		if v == nil {
			return "NOT RUN"
		}
		return "FAIL"
	}
	fmt.Fprintf(&b, "- 完整验收（A–E 全部执行且硬门限全过）：**%s**\n", yn(report["overall"]))
	fmt.Fprintf(&b, "- 部署验收：**%s**；性能 SLO：**%s**；质量子集执行：**%s**\n\n", yn(report["deployment_ok"]), yn(report["slo_ok"]), yn(report["quality_ok"]))
	b.WriteString("## 门限判定\n\n| 门限 | 要求 | 实际 | 结果 |\n|---|---|---|---|\n")
	gates, _ := report["gates"].([]map[string]any)
	for _, x := range gates {
		res := "FAIL"
		if x["pass"] == true {
			res = "PASS"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", x["description"], x["threshold"], fmtAny(x["actual"]), res)
	}
	b.WriteString("\n## 跳过/未评估项\n\n")
	skipped, _ := report["skipped"].([]string)
	if len(skipped) == 0 {
		b.WriteString("（无）\n")
	}
	for _, s := range skipped {
		fmt.Fprintf(&b, "- %v\n", s)
	}
	b.WriteString("\n")
	return b.String()
}

func runAssess(argv []string) int {
	a, err := parseAssessArgs(argv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "[assess] ERROR", err)
		return 1
	}
	fmt.Printf("[assess] target model_path=%s context=%d base_url=%s\n", a.ModelPath, a.Context, a.BaseURL)
	layers := map[string]any{}
	skipped := []string{}
	skippedLayer := func(status string) map[string]any {
		return map[string]any{"status": "skipped", "ok": false}
	}
	if !a.SkipContract {
		fmt.Println("[assess] A. contract checks ...")
		layers["contract"] = runContract(a)
	} else {
		layers["contract"] = skippedLayer("skipped")
		skipped = append(skipped, "contract")
	}
	if !a.SkipKernel {
		fmt.Println("[assess] C. llama-bench kernel ...")
		layers["kernel"] = runKernel(a)
	} else {
		layers["kernel"] = skippedLayer("skipped")
		skipped = append(skipped, "kernel")
	}
	if !a.SkipContract && !a.SkipKernel {
		fmt.Println("[assess] B. official parameter alignment ...")
		layers["parameters"] = runParameters(a, mget(layers, "contract"), mget(layers, "kernel"))
	} else {
		layers["parameters"] = skippedLayer("skipped")
		skipped = append(skipped, "parameters")
	}
	modelID := sget(mget(layers, "contract"), "model_id")
	if modelID == "" {
		// Even when contract is skipped, try to obtain the served model id so
		// load/soak/quality do not silently skip due to missing model_id.
		modelID = fetchModelID(a.BaseURL)
	}
	if !a.SkipLoad {
		fmt.Println("[assess] D. serving load ...")
		layers["load"] = runLoad(a, modelID)
	} else {
		layers["load"] = skippedLayer("skipped")
		skipped = append(skipped, "load")
	}
	if !a.SkipSoak {
		fmt.Printf("[assess] E. stability soak (%ds) ...\n", a.SoakSeconds)
		layers["soak"] = runSoak(a, modelID)
	} else {
		layers["soak"] = skippedLayer("skipped")
		skipped = append(skipped, "soak")
	}
	qualityEvaluated := false
	if !a.SkipQuality {
		if a.QualityFile != "" {
			fmt.Println("[assess] F. quality subset ...")
			layers["quality"] = runQuality(a, modelID)
			qualityEvaluated = true
		} else {
			skipped = append(skipped, "quality (optional; no --quality-file supplied)")
		}
	} else {
		skipped = append(skipped, "quality (optional; skipped)")
	}
	host, _ := os.Hostname()
	state := loadJSONMap(filepath.Join(findDeployDir(), "state.json"))
	report := map[string]any{
		"schema": 1, "tool": "llm-tool", "tag": a.Tag,
		"created_at": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"command":    strings.Join(os.Args, " "),
		"target":     map[string]any{"base_url": a.BaseURL, "model_path": a.ModelPath, "context": a.Context, "parallel": a.Parallel},
		"args":       a.ArgsMap,
		"environment": map[string]any{
			"platform": runtimePlatform(), "go": true, "hostname": host,
			"cpu_count": runtimeNumCPU(), "gpu": gpuSample(), "build_info": mget(mget(layers, "contract"), "props")["build_info"], "deploy_state": state,
		},
		"layers": layers, "skipped": skipped,
	}
	if l, ok := layers["load"].(map[string]any); ok && l["resolved_concurrency"] != nil {
		report["effective_concurrency_levels"] = l["resolved_concurrency"]
	}
	gates := evalGates(a, layers)
	gs := summarizeGates(gates, qualityEvaluated)
	report["gates"] = gates
	report["overall"] = gs.overall
	report["deployment_ok"] = gs.depOK
	report["slo_ok"] = gs.sloOK
	report["quality_ok"] = gs.qOK
	report["gate_counts"] = map[string]int{"pass": gs.passN, "fail": gs.failN}
	if err := os.MkdirAll(a.OutDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "[assess] ERROR", err)
		return 1
	}
	stamp := time.Now().Format("20060102-150405")
	base := filepath.Join(a.OutDir, "assess-"+stamp)
	var jsonFile *os.File
	for i := 1; i < 10000; i++ {
		f, openErr := os.OpenFile(base+".json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if openErr == nil {
			jsonFile = f
			break
		}
		base = fmt.Sprintf("%s-%d", filepath.Join(a.OutDir, "assess-"+stamp), i+1)
	}
	if jsonFile == nil {
		fmt.Fprintln(os.Stderr, "[assess] ERROR cannot create unique report file")
		return 1
	}
	jb, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		_ = jsonFile.Close()
		fmt.Fprintln(os.Stderr, "[assess] ERROR", err)
		return 1
	}
	if _, err := jsonFile.Write(append(toASCIIJSON(jb), '\n')); err != nil {
		_ = jsonFile.Close()
		fmt.Fprintln(os.Stderr, "[assess] ERROR", err)
		return 1
	}
	if err := jsonFile.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "[assess] ERROR", err)
		return 1
	}
	if err := writeFileAtomic(base+".md", []byte(renderMD(report)), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "[assess] ERROR writing markdown report:", err)
		return 1
	}
	fmt.Printf("[assess] gates: pass=%d fail=%d overall=%v deployment_ok=%v slo_ok=%v\n", gs.passN, gs.failN, gs.overall, gs.depOK, gs.sloOK)
	fmt.Printf("[assess] report: %s\n[assess] json  : %s\n", base+".md", base+".json")
	if !gs.overall {
		return 2
	}
	return 0
}
