// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var procStart = time.Now()

func monoSec() float64 { return time.Since(procStart).Seconds() }

func buildEndpointURL(base, path string) (string, error) {
	norm, err := normalizeBaseURL(base)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(norm, "/") + path, nil
}

// requestText performs an HTTP request and returns raw body bytes and status.
func requestText(base, method, path string, payload any, timeoutSec float64) ([]byte, int, error) {
	u, err := buildEndpointURL(base, path)
	if err != nil {
		return nil, 0, err
	}
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := newHTTPClient(timeoutSec).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	const maxBody = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(raw) > maxBody {
		return nil, resp.StatusCode, fmt.Errorf("response exceeds %d MiB limit", maxBody>>20)
	}
	return raw, resp.StatusCode, nil
}

func requestJSON(base, method, path string, payload any, timeout float64) (map[string]any, int, error) {
	raw, status, err := requestText(base, method, path, payload, timeout)
	if err != nil {
		return nil, status, err
	}
	var obj map[string]any
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 {
		_ = json.Unmarshal(trimmed, &obj)
	}
	if status != http.StatusOK {
		return obj, status, fmt.Errorf("HTTP %d: %s", status, truncRunes(string(raw), 300))
	}
	if obj == nil {
		return nil, status, fmt.Errorf("response is not a JSON object: %s", truncRunes(string(trimmed), 120))
	}
	return obj, status, nil
}

func chatPayload(modelID, prompt string, maxTokens int, stream bool) map[string]any {
	m := map[string]any{
		"model":      modelID,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens": maxTokens, "temperature": 0, "seed": 0, "top_p": 1,
		"stream": stream, "chat_template_kwargs": map[string]any{"enable_thinking": false},
	}
	if stream {
		m["stream_options"] = map[string]any{"include_usage": true}
	}
	return m
}

func chatOnce(base, modelID, prompt string, maxTokens int, timeout float64) map[string]any {
	start := time.Now()
	obj, status, err := requestJSON(base, "POST", "/v1/chat/completions", chatPayload(modelID, prompt, maxTokens, false), timeout)
	e2e := roundN(float64(time.Since(start).Nanoseconds())/1e6, 2)
	if err != nil {
		return map[string]any{"ok": false, "status": status, "error": err.Error(), "e2e_ms": e2e}
	}
	choices := aget(obj, "choices")
	choice := map[string]any{}
	if len(choices) > 0 {
		choice, _ = choices[0].(map[string]any)
	}
	msg, _ := choice["message"].(map[string]any)
	finish := sget(choice, "finish_reason")
	ok := msg != nil && finish != ""
	errMsg := ""
	if !ok {
		errMsg = "message or finish_reason missing"
	}
	return map[string]any{
		"ok": ok, "status": status, "finish_reason": finish,
		"content": sget(msg, "content"), "message_present": msg != nil,
		"usage": mget(obj, "usage"), "e2e_ms": e2e, "error": errMsg,
	}
}

func chatStreamOnce(base, modelID, prompt string, maxTokens int, timeout float64) map[string]any {
	u, err := buildEndpointURL(base, "/v1/chat/completions")
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "status": 0, "started": monoSec(), "ended": monoSec()}
	}
	body, _ := json.Marshal(chatPayload(modelID, prompt, maxTokens, true))
	start := monoSec()
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "status": 0, "started": start, "ended": monoSec()}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := newHTTPClient(timeout).Do(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "status": status, "started": start, "ended": monoSec()}
	}
	defer resp.Body.Close()
	if status != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 800))
		return map[string]any{"ok": false, "error": fmt.Sprintf("HTTP %d %s", status, truncRunes(string(b), 200)), "status": status, "started": start, "ended": monoSec()}
	}

	now := monoSec()
	var first *float64
	contentChunks, reasoningChunks := 0, 0
	finish, errStr := "", ""
	badJSON := 0
	var usage map[string]any

	processEvent := func(dataLines []string) {
		if len(dataLines) == 0 {
			return
		}
		data := strings.Join(dataLines, "\n")
		if strings.TrimSpace(data) == "[DONE]" {
			return
		}
		var obj map[string]any
		if json.Unmarshal([]byte(data), &obj) != nil {
			badJSON++
			return
		}
		if obj["error"] != nil {
			errStr = truncRunes(fmt.Sprint(obj["error"]), 200)
			return
		}
		if u := mget(obj, "usage"); u != nil {
			usage = u
		}
		choices := aget(obj, "choices")
		if len(choices) == 0 {
			return
		}
		ch, _ := choices[0].(map[string]any)
		d, _ := ch["delta"].(map[string]any)
		hasContent := sget(d, "content") != ""
		hasReasoning := sget(d, "reasoning_content") != ""
		if hasContent || hasReasoning {
			t := monoSec()
			if first == nil {
				first = &t
			}
			now = t
		}
		if hasContent {
			contentChunks++
		}
		if hasReasoning {
			reasoningChunks++
		}
		if f := sget(ch, "finish_reason"); f != "" {
			finish = f
		}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var dataLines []string
	for scanner.Scan() {
		rawLine := strings.TrimRight(scanner.Text(), "\r")
		if rawLine == "" {
			processEvent(dataLines)
			dataLines = nil
			if errStr != "" {
				break
			}
			continue
		}
		if strings.HasPrefix(rawLine, ":") {
			continue
		}
		if strings.HasPrefix(rawLine, "data:") {
			data := strings.TrimPrefix(rawLine, "data:")
			data = strings.TrimPrefix(data, " ")
			if strings.TrimSpace(data) == "[DONE]" {
				processEvent([]string{"[DONE]"})
				dataLines = nil
				break
			}
			dataLines = append(dataLines, data)
		}
	}
	if errStr == "" {
		processEvent(dataLines)
	}
	if e := scanner.Err(); e != nil && errStr == "" {
		errStr = e.Error()
	}
	end := monoSec()

	tokens := contentChunks + reasoningChunks
	source := "chunks_sum"
	if usage != nil {
		if ut, ok := fget(usage, "completion_tokens"); ok {
			tokens, source = int(ut), "usage.completion_tokens"
		}
	}
	var ttft, tpot *float64
	if first != nil {
		v := roundN((*first-start)*1000, 2)
		ttft = &v
		if tokens > 1 && now > *first {
			tv := roundN(((now-*first)*1000)/float64(tokens-1), 3)
			tpot = &tv
		}
	}
	ok := status == http.StatusOK && finish != "" && tokens > 0 && errStr == ""
	if !ok && errStr == "" {
		errStr = "missing finish_reason or output tokens"
	}
	return map[string]any{
		"ok": ok, "status": status, "error": errStr, "finish_reason": finish,
		"output_tokens": tokens, "token_source": source, "content_chunks": contentChunks,
		"reasoning_chunks": reasoningChunks, "bad_sse_events": badJSON,
		"ttft_ms": ttft, "tpot_ms": tpot, "e2e_ms": roundN((end-start)*1000, 2),
		"started": start, "ended": end,
	}
}

func summarizeRequests(results []map[string]any) map[string]any {
	var okRows []map[string]any
	var ttfts, tpots, e2es []float64
	sources := map[string]int{}
	tokens := 0
	for _, r := range results {
		if b, _ := r["ok"].(bool); b {
			okRows = append(okRows, r)
			sources[sget(r, "token_source")]++
			tokens += int(fval(r, "output_tokens"))
			if v, ok := fget(r, "ttft_ms"); ok {
				ttfts = append(ttfts, v)
			}
			if v, ok := fget(r, "tpot_ms"); ok {
				tpots = append(tpots, v)
			}
			if v, ok := fget(r, "e2e_ms"); ok {
				e2es = append(e2es, v)
			}
		}
	}
	window := 0.0
	if len(okRows) > 0 {
		mn, mx := fval(okRows[0], "started"), fval(okRows[0], "ended")
		for _, r := range okRows {
			if v := fval(r, "started"); v < mn {
				mn = v
			}
			if v := fval(r, "ended"); v > mx {
				mx = v
			}
		}
		window = mx - mn
	}
	var outTps, reqRps, errRate any
	if len(results) > 0 {
		errRate = roundN(float64(len(results)-len(okRows))/float64(len(results)), 4)
	}
	dur := 0.0
	if window > 0 {
		outTps = roundN(float64(tokens)/window, 2)
		reqRps = roundN(float64(len(okRows))/window, 3)
		dur = roundN(window, 3)
	}
	var sampleErrs []string
	for _, r := range results {
		if b, _ := r["ok"].(bool); !b {
			sampleErrs = append(sampleErrs, sget(r, "error"))
			if len(sampleErrs) == 5 {
				break
			}
		}
	}
	if sampleErrs == nil {
		sampleErrs = []string{}
	}
	return map[string]any{
		"requests": len(results), "ok": len(okRows), "errors": len(results) - len(okRows),
		"error_rate": errRate, "duration_s": dur, "output_tokens": tokens,
		"token_sources": sources, "output_tps": outTps, "request_rps": reqRps,
		"ttft_ms": dist(ttfts), "tpot_ms": dist(tpots), "e2e_ms": dist(e2es),
		"sample_errors": sampleErrs,
	}
}

// gpuSample queries nvidia-smi with a timeout; rows are kept whenever memory.used
// is readable even if optional telemetry columns return [N/A].
func gpuSample() []map[string]any {
	rc, out, _ := runCapture([]string{
		"nvidia-smi", "--query-gpu=memory.used,memory.total,utilization.gpu,temperature.gpu,power.draw",
		"--format=csv,noheader,nounits",
	}, 10)
	if rc != 0 || strings.TrimSpace(out) == "" {
		return nil
	}
	rows := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 5 {
			continue
		}
		parseCol := func(s string) any {
			v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if err != nil {
				return nil
			}
			return v
		}
		memVal, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil {
			continue
		}
		rows = append(rows, map[string]any{
			"memory_used_mib": memVal, "memory_total_mib": parseCol(parts[1]),
			"utilization_pct": parseCol(parts[2]), "temperature_c": parseCol(parts[3]),
			"power_w": parseCol(parts[4]),
		})
	}
	return rows
}
