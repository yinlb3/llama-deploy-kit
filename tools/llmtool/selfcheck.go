// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type checkItem struct {
	ID       string `json:"id"`
	OK       bool   `json:"ok"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

type selfcheckResult struct {
	OK        bool        `json:"ok"`
	CheckedAt string      `json:"checked_at"`
	BaseURL   string      `json:"base_url"`
	Checks    []checkItem `json:"checks"`
}

// runSelfcheckCore performs the six startup contract checks using strict JSON
// parsing and returns the result plus its exit code.
func runSelfcheckCore(baseURL, modelPath string, contextLen int) selfcheckResult {
	res := selfcheckResult{
		OK: true, CheckedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		BaseURL: "", Checks: []checkItem{},
	}
	normBase, err := normalizeBaseURL(baseURL)
	if err != nil {
		res.BaseURL = baseURL
	} else {
		res.BaseURL = normBase
	}
	add := func(id string, ok bool, expected, actual string) {
		if !ok {
			res.OK = false
		}
		res.Checks = append(res.Checks, checkItem{ID: id, OK: ok, Expected: expected, Actual: actual})
	}
	notRun := func(reason string) {
		add("model_path", false, modelPath, reason)
		add("n_ctx", false, fmt.Sprint(contextLen), reason)
		add("chat_template", false, "non-empty chat_template", reason)
		add("models_loaded", false, "GET /v1/models lists a loaded model with meta", reason)
		add("chat_smoke", false, "HTTP 200 chat completion with message and finish_reason", reason)
	}

	props, status, err := requestJSON(res.BaseURL, "GET", "/props", nil, 10)
	if err != nil {
		add("props", false, "GET /props returns JSON object", fmt.Sprintf("HTTP %d %s", status, err.Error()))
		notRun("not run: /props unavailable")
		return res
	}
	add("props", true, "GET /props returns JSON object", fmt.Sprintf("HTTP %d", status))

	actualPath := sget(props, "model_path")
	pathOK := false
	expectedFull, actualFull := modelPath, "(missing)"
	if actualPath != "" {
		expectedFull = absClean(modelPath)
		actualFull = absClean(actualPath)
		pathOK = samePath(actualPath, modelPath)
	}
	add("model_path", pathOK, expectedFull, actualFull)

	var actualCtx any = "(missing)"
	ctxOK := false
	if gen := mget(props, "default_generation_settings"); gen != nil {
		if v, ok := fget(gen, "n_ctx"); ok {
			actualCtx = int(v)
			ctxOK = int(v) == contextLen
		}
	}
	add("n_ctx", ctxOK, fmt.Sprint(contextLen), fmt.Sprint(actualCtx))

	tmpl := sget(props, "chat_template")
	add("chat_template", tmpl != "", "non-empty chat_template", map[bool]string{true: "present", false: "missing"}[tmpl != ""])

	modelID := ""
	modelsOK := false
	modelsActual := ""
	mj, mStatus, mErr := requestJSON(res.BaseURL, "GET", "/v1/models", nil, 10)
	if mErr != nil {
		modelsActual = fmt.Sprintf("error: %s", mErr.Error())
	} else {
		data := aget(mj, "data")
		metaPresent := false
		if len(data) > 0 {
			if m0, ok := data[0].(map[string]any); ok {
				modelID = sget(m0, "id")
				metaPresent = m0["meta"] != nil
			}
		}
		modelsOK = len(data) > 0 && metaPresent && modelID != ""
		modelsActual = fmt.Sprintf("models=%d, meta=%s", len(data), map[bool]string{true: "present", false: "missing"}[metaPresent])
	}
	_ = mStatus
	add("models_loaded", modelsOK, "GET /v1/models lists a loaded model with meta", modelsActual)

	if !modelsOK || modelID == "" {
		add("chat_smoke", false, "HTTP 200 chat completion with message and finish_reason", "not run: model id unavailable")
		return res
	}
	payload := map[string]any{
		"model": modelID, "messages": []map[string]string{{"role": "user", "content": "hi"}},
		"max_tokens": 1, "temperature": 0, "seed": 0, "top_p": 1, "stream": false,
		"chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
	cj, cStatus, cErr := requestJSON(res.BaseURL, "POST", "/v1/chat/completions", payload, 120)
	if cErr != nil {
		add("chat_smoke", false, "HTTP 200 chat completion with message and finish_reason", fmt.Sprintf("error: %s", cErr.Error()))
		return res
	}
	choice := map[string]any{}
	if ch := aget(cj, "choices"); len(ch) > 0 {
		choice, _ = ch[0].(map[string]any)
	}
	msg, _ := choice["message"].(map[string]any)
	finish := sget(choice, "finish_reason")
	chatOK := msg != nil && finish != ""
	msgTxt := map[bool]string{true: "present", false: "missing"}[msg != nil]
	finTxt := map[bool]string{true: finish, false: "missing"}[finish != ""]
	add("chat_smoke", chatOK, "HTTP 200 chat completion with message and finish_reason",
		fmt.Sprintf("HTTP %d, finish_reason=%s, message=%s", cStatus, finTxt, msgTxt))
	return res
}

func runSelfcheckCmd(argv []string) int {
	fs := newFlagSet("selfcheck", "Run six startup checks against a running llama-server.")
	baseURL := fs.String("base-url", "http://127.0.0.1:8080", "Server root URL (trailing /v1 is accepted)")
	modelPath := fs.String("model-path", "", "Expected model file path loaded by the server (required)")
	contextLen := fs.Int("context", 0, "Expected n_ctx value (required)")
	resultFile := fs.String("result-file", "", "Optional output JSON path (UTF-8 without BOM)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if *modelPath == "" || *contextLen <= 0 {
		fmt.Fprintln(os.Stderr, "usage: llm-tool selfcheck --base-url URL --model-path FILE --context N [--result-file FILE]")
		return 1
	}
	res := runSelfcheckCore(*baseURL, *modelPath, *contextLen)
	for _, c := range res.Checks {
		if c.OK {
			fmt.Printf("[selfcheck][OK] %s: %s\n", c.ID, c.Actual)
		} else {
			fmt.Printf("[selfcheck][FAIL] %s: expected=%s actual=%s\n", c.ID, c.Expected, c.Actual)
		}
	}
	if *resultFile != "" {
		if abs, err := filepath.Abs(*resultFile); err == nil {
			*resultFile = abs
		}
		b, err := jsonMarshalNoEscape(res)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[selfcheck] marshal failed:", err)
			return 1
		}
		if err := writeFileAtomic(*resultFile, append(b, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "[selfcheck] cannot write result file:", err)
			return 1
		}
	}
	if res.OK {
		return 0
	}
	return 1
}
