// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvalGatesNeverPassesMissingOrSkippedLayers(t *testing.T) {
	a := &AssessArgs{
		Context: 4096, Parallel: 1, BenchPrompt: 512, BenchGens: "128,512", BenchDepths: "0,4096",
		Concurrency: "1", Requests: 2, GateKernelPP: 300, GateKernelTG: 30,
		GateTTFT1: 1000, GateTTFTSat: 5000, GateMinTPS: 30, GateMaxErr: 0, GateMaxVRAM: 256, GateMaxDrift: 1.5,
	}
	// All layers skipped -> nothing may be reported as passing overall.
	layersAllSkipped := map[string]any{}
	for _, k := range []string{"contract", "kernel", "parameters", "load", "soak"} {
		layersAllSkipped[k] = map[string]any{"status": "skipped", "ok": false}
	}
	gates := evalGates(a, layersAllSkipped)
	gs := summarizeGates(gates, false)
	if gs.overall || gs.depOK || gs.sloOK || gs.failN == 0 {
		t.Fatalf("skipped layers produced pass verdict: %+v", gs)
	}
	if gs.qOK != nil {
		t.Fatalf("quality_ok should be nil when quality not evaluated, got %v", gs.qOK)
	}

	// Healthy completed layers produce overall=true; quality failure or failed layer fails.
	okLayers := map[string]any{
		"contract":   map[string]any{"status": "completed", "ok": true, "checks": []map[string]any{{"id": "props", "ok": true}}},
		"parameters": map[string]any{"status": "completed", "ok": true, "checks": []map[string]any{{"name": "model", "ok": true}}},
		"kernel": map[string]any{"status": "completed", "ok": true, "rows": []map[string]any{
			{"n_prompt": 512, "n_gen": 0, "n_depth": 0, "median_ts": 500.0},
			{"n_prompt": 0, "n_gen": 128, "n_depth": 0, "median_ts": 80.0},
		}},
		"load": map[string]any{"status": "completed", "ok": true, "total_slots": 1, "resolved_concurrency": []int{1}, "levels": []map[string]any{
			{"concurrency": 1, "error_rate": 0.0, "output_tps": 50.0, "ttft_ms": map[string]any{"p95": 100.0}},
		}},
		"soak": map[string]any{
			"status": "completed", "ok": true, "error_rate": 0.0, "output_tps": 50.0, "drift_ratio_last_vs_first_p95": 1.0,
			"gpu": map[string]any{"memory_growth_mib": 10.0},
		},
	}
	gOK := evalGates(a, okLayers)
	sOK := summarizeGates(gOK, false)
	if !sOK.overall || !sOK.depOK || !sOK.sloOK || sOK.failN != 0 {
		t.Fatalf("healthy completed layers should pass: %+v gates=%v", sOK, gOK)
	}
	// Failed quality file / failed requests must not pass silently when quality was attempted.
	failQ := map[string]any{}
	for k, v := range okLayers {
		failQ[k] = v
	}
	failQ["quality"] = map[string]any{"status": "failed", "ok": false, "error": "read error"}
	gQ := evalGates(a, failQ)
	sQ := summarizeGates(gQ, true)
	if sQ.overall || sQ.qOK != false {
		t.Fatalf("failed quality layer must fail gate: %+v", sQ)
	}

	// Custom bench-gens=256 must find tg256 rather than fail on hardcoded 128.
	aCustom := *a
	aCustom.BenchGens = "256"
	layersCustom := map[string]any{}
	for k, v := range okLayers {
		layersCustom[k] = v
	}
	layersCustom["kernel"] = map[string]any{"status": "completed", "ok": true, "rows": []map[string]any{
		{"n_prompt": 512, "n_gen": 0, "n_depth": 0, "median_ts": 500.0},
		{"n_prompt": 0, "n_gen": 256, "n_depth": 0, "median_ts": 80.0},
	}}
	gC := evalGates(&aCustom, layersCustom)
	sC := summarizeGates(gC, false)
	if !sC.overall {
		t.Fatalf("custom bench-gens failed kernel gates: %+v", sC)
	}
}

func TestAnswerRulesAndQualityExtraction(t *testing.T) {
	if !testAnswer(`"OK"`, "equals", "OK") || !testAnswer("OK.", "equals", "OK") {
		t.Fatal("equals should trim surrounding quotes and dots")
	}
	if testAnswer("O K", "equals", "OK") {
		t.Fatal("equals must not strip internal spaces")
	}
	// Markdown headings like #### Step 3 must not be mistaken for numeric answers.
	strict, _ := extractStrict("#### Step 1: Analyze\nsome work\n#### 42")
	if strict != "42" {
		t.Fatalf("extractStrict got %q, want 42", strict)
	}
	if g := extractGold("work\n5 + 3 = 8"); g != "8" {
		t.Fatalf("extractGold last line got %q, want 8", g)
	}
}

func TestSelfcheckAndVerifyCore(t *testing.T) {
	mp := filepath.Join(t.TempDir(), "m.gguf")
	if err := os.WriteFile(mp, []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}
	var muChan = make(chan string, 16)
	answers := map[string]string{"mode": "ok"}
	mux := http.NewServeMux()
	mux.HandleFunc("/props", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"model_path":%q,"total_slots":1,"chat_template":"tmpl","default_generation_settings":{"n_ctx":4096}}`, mp)
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"m","meta":{"size":1}}]}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if answers["mode"] == "html" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html>bad gateway</html>")
			return
		}
		prompt := "OK"
		if answers["mode"] == "regress" {
			prompt = "WRONG"
		}
		select {
		case muChan <- prompt:
		default:
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"completion_tokens":1}}`, prompt)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = u

	// 1. selfcheck passes against well-formed mock server.
	sc := runSelfcheckCore(srv.URL+"/v1", mp, 4096) // trailing /v1 must be normalized away
	if !sc.OK || len(sc.Checks) != 6 {
		t.Fatalf("selfcheck should pass: %+v", sc)
	}
	outFile := filepath.Join(t.TempDir(), "sub", "result.json")
	b, err := jsonMarshalNoEscape(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(outFile, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(outFile)
	if len(raw) >= 3 && raw[0] == 0xEF {
		t.Fatal("result JSON must not have UTF-8 BOM")
	}

	// 2. selfcheck rejects non-JSON /props.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"model_path":"/m.gguf","n_ctx":4096,"chat_template":"x"`) // truncated JSON
	}))
	defer badSrv.Close()
	scBad := runSelfcheckCore(badSrv.URL, mp, 4096)
	if scBad.OK {
		t.Fatal("selfcheck must fail when /props is truncated non-JSON")
	}

	// 3. verify baseline lifecycle and protection against bad overwrites.
	tasksFile := filepath.Join(t.TempDir(), "smoke.psv")
	tasks := "id|max_tokens|match|pattern|prompt\nexact_ok|32|equals|OK|Reply OK\n"
	if err := os.WriteFile(tasksFile, []byte(tasks), 0o644); err != nil {
		t.Fatal(err)
	}
	baseDir, outDir := filepath.Join(t.TempDir(), "base"), filepath.Join(t.TempDir(), "out")
	if rc := runVerifyCore(srv.URL, mp, baseDir, tasksFile, outDir, true, false); rc != 0 {
		t.Fatalf("verify initial baseline save failed rc=%d", rc)
	}
	// Second run compares cleanly (exit 0).
	if rc := runVerifyCore(srv.URL, mp, baseDir, tasksFile, outDir, false, false); rc != 0 {
		t.Fatalf("verify comparison should pass rc=%d", rc)
	}
	// Regression returns exit code 3.
	answers["mode"] = "regress"
	if rc := runVerifyCore(srv.URL, mp, baseDir, tasksFile, outDir, false, false); rc != 3 {
		t.Fatalf("expected regression exit 3, got %d", rc)
	}
	// Non-passing save without --allow-failed-baseline must refuse and keep old baseline.
	matchesBefore, _ := filepath.Glob(filepath.Join(baseDir, "*.tsv"))
	before, _ := os.ReadFile(matchesBefore[0])
	if rc := runVerifyCore(srv.URL, mp, baseDir, tasksFile, outDir, true, false); rc != 1 {
		t.Fatalf("expected save refusal exit 1, got %d", rc)
	}
	after, _ := os.ReadFile(matchesBefore[0])
	if string(before) != string(after) {
		t.Fatal("baseline file was modified on refused save")
	}
	// HTTP 200 non-JSON response must count as request error (exit 1), never overwrite baseline.
	answers["mode"] = "html"
	if rc := runVerifyCore(srv.URL, mp, baseDir, tasksFile, outDir, true, true); rc != 1 {
		t.Fatalf("expected HTTP 200 non-JSON request error exit 1, got %d", rc)
	}
}

func TestRunAssessSkipAndParamValidation(t *testing.T) {
	// Invalid parameter values must fail fast with non-zero exit and no PASS report.
	if rc := runAssess([]string{"--model-path", "x.gguf", "--context", "4096", "--quality-limit", "0"}); rc == 0 {
		t.Fatal("--quality-limit 0 should be rejected")
	}
	if rc := runAssess([]string{"--model-path", "x.gguf", "--context", "4096", "--concurrency", "abc"}); rc == 0 {
		t.Fatal("--concurrency abc should be rejected")
	}
	// Skipping all core layers must return exit code 2 (incomplete) and overall=false.
	outDir := t.TempDir()
	rc := runAssess([]string{
		"--model-path", "x.gguf", "--context", "4096", "--base-url", "http://127.0.0.1:1",
		"--out-dir", outDir, "--skip-contract", "--skip-kernel", "--skip-load", "--skip-soak", "--skip-quality",
	})
	if rc != 2 {
		t.Fatalf("expected exit 2 for skipped core layers, got %d", rc)
	}
	matches, _ := filepath.Glob(filepath.Join(outDir, "assess-*.json"))
	if len(matches) != 1 {
		t.Fatalf("expected one report json, got %v", matches)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var rep map[string]any
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if rep["overall"] != false || rep["deployment_ok"] != false || rep["slo_ok"] != false {
		t.Fatalf("skipped run must not report overall/deployment/slo true: %v", rep["overall"])
	}
	if !strings.Contains(fmt.Sprint(rep["skipped"]), "contract") {
		t.Fatalf("skipped list missing contract: %v", rep["skipped"])
	}
}
