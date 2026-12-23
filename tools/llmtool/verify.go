// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const verifySuiteVersion = "1"

type smokeTask struct {
	ID        string
	MaxTokens int
	Match     string
	Pattern   string
	Prompt    string
}

type verifyCaseResult struct {
	ID     string `json:"id"`
	Pass   bool   `json:"pass"`
	Answer string `json:"answer"`
}

func loadSmokeTasks(path string) ([]smokeTask, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(bytesTrimBOM(b)), "\r\n", "\n"), "\n")
	var tasks []smokeTask
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		p := strings.SplitN(line, "|", 5)
		if p[0] == "id" {
			continue
		}
		if len(p) < 5 {
			return nil, fmt.Errorf("invalid task row: %s", line)
		}
		mt, err := strconv.Atoi(strings.TrimSpace(p[1]))
		if err != nil || mt <= 0 {
			return nil, fmt.Errorf("invalid max_tokens in task %s", p[0])
		}
		tasks = append(tasks, smokeTask{ID: p[0], MaxTokens: mt, Match: p[2], Pattern: p[3], Prompt: p[4]})
	}
	if len(tasks) == 0 {
		return nil, errors.New("task file contains no tasks")
	}
	return tasks, nil
}

// testAnswer applies one rule set on JSON-decoded answer text across all OSes.
func testAnswer(content, kind, pattern string) bool {
	switch kind {
	case "equals":
		t := strings.TrimSpace(content)
		t = strings.Trim(t, "\"'` .")
		return strings.EqualFold(t, pattern)
	case "contains":
		return strings.Contains(strings.ToLower(content), strings.ToLower(pattern))
	case "regex":
		re, err := regexp.Compile("(?i)" + pattern)
		return err == nil && re.MatchString(content)
	default:
		return false
	}
}

func previewText(s string) string {
	t := strings.Join(strings.Fields(s), " ")
	return truncRunes(t, 160)
}

func sha256HexText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sha256FileHex(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type baselineMeta struct {
	fields map[string]string
	cases  map[string]string
}

func readBaseline(path string) (baselineMeta, error) {
	meta := baselineMeta{fields: map[string]string{}, cases: map[string]string{}}
	b, err := os.ReadFile(path)
	if err != nil {
		return meta, err
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(bytesTrimBOM(b)), "\r\n", "\n"), "\n") {
		if line == "" {
			continue
		}
		p := strings.Split(line, "\t")
		if p[0] == "case" && len(p) >= 3 {
			meta.cases[p[1]] = p[2]
		} else if len(p) >= 2 {
			meta.fields[p[0]] = strings.Join(p[1:], "\t")
		}
	}
	return meta, nil
}

func runVerifyCmd(argv []string) int {
	fs := newFlagSet("verify", "Run fixed-prompt regression smoke suite (not a quality benchmark).")
	baseURL := fs.String("base-url", "http://127.0.0.1:8080", "Server root URL (trailing /v1 accepted)")
	modelPath := fs.String("model-path", "", "Model file path (fallback for hashing when server path not visible)")
	baselineDir := fs.String("baseline-dir", "", "Directory for baseline TSV files (default deploy/baselines)")
	tasksFile := fs.String("tasks-file", "", "Path to smoke_tasks.psv (default deploy/smoke_tasks.psv)")
	saveBaseline := fs.Bool("save-baseline", false, "Save results as baseline (refuses failed run or overwriting non-passing)")
	allowFailedBaseline := fs.Bool("allow-failed-baseline", false, "Allow saving baseline even when some prompts failed")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	deployDir := findDeployDir()
	if *baselineDir == "" {
		*baselineDir = filepath.Join(deployDir, "baselines")
	}
	if *tasksFile == "" {
		*tasksFile = filepath.Join(deployDir, "smoke_tasks.psv")
	}
	rc := runVerifyCore(*baseURL, *modelPath, *baselineDir, *tasksFile, "", *saveBaseline, *allowFailedBaseline)
	return rc
}

func runVerifyCore(baseURL, modelPathArg, baselineDir, tasksFile, outDirOverride string, saveBaseline, allowFailedBaseline bool) int {
	say := func(format string, a ...any) { fmt.Printf("[verify] "+format+"\n", a...) }
	tasks, err := loadSmokeTasks(tasksFile)
	if err != nil {
		say("cannot load task file: %s", err.Error())
		return 1
	}
	normBase, err := normalizeBaseURL(baseURL)
	if err != nil {
		say("invalid base URL: %s", err.Error())
		return 1
	}
	props, _, err := requestJSON(normBase, "GET", "/props", nil, 10)
	if err != nil {
		say("cannot read /props: %s", err.Error())
		return 1
	}
	mj, _, err := requestJSON(normBase, "GET", "/v1/models", nil, 10)
	if err != nil {
		say("cannot read /v1/models: %s", err.Error())
		return 1
	}
	modelID := ""
	if data := aget(mj, "data"); len(data) > 0 {
		if m0, ok := data[0].(map[string]any); ok {
			modelID = sget(m0, "id")
		}
	}
	if modelID == "" {
		say("server did not report a model id")
		return 1
	}
	actualModel := sget(props, "model_path")
	buildInfo := sget(props, "build_info")
	templateRaw := sget(props, "chat_template")
	nCtx := 0
	if gen := mget(props, "default_generation_settings"); gen != nil {
		if v, ok := fget(gen, "n_ctx"); ok {
			nCtx = int(v)
		}
	}
	if actualModel == "" || nCtx <= 0 || templateRaw == "" {
		say("server did not report model_path, n_ctx and chat_template")
		return 1
	}
	templateHash := sha256HexText(templateRaw)

	hashPath := actualModel
	if !fileExists(hashPath) {
		if modelPathArg != "" && fileExists(modelPathArg) {
			hashPath = modelPathArg
		} else {
			say("model file not found for SHA-256: %s", actualModel)
			return 1
		}
	}
	modelHash, err := sha256FileHex(hashPath)
	if err != nil {
		say("cannot hash model file: %s", err.Error())
		return 1
	}
	modelFile := filepath.Base(hashPath)
	tasksBytes, _ := os.ReadFile(tasksFile)
	tasksHash := sha256HexText(string(tasksBytes))
	say("model: %s  (sha256 %s)", modelFile, modelHash)
	say("build: %s  n_ctx: %d  suite: %s", buildInfo, nCtx, verifySuiteVersion)

	var results []verifyCaseResult
	passCount, requestErrors := 0, 0
	for _, task := range tasks {
		body := map[string]any{
			"model": modelID, "messages": []map[string]string{{"role": "user", "content": task.Prompt}},
			"max_tokens": task.MaxTokens, "temperature": 0, "seed": 0, "top_p": 1, "stream": false,
			"chat_template_kwargs": map[string]any{"enable_thinking": false},
		}
		obj, status, reqErr := requestJSON(normBase, "POST", "/v1/chat/completions", body, 300)
		content := ""
		errMsg := ""
		if reqErr != nil {
			errMsg = reqErr.Error()
		} else {
			choices := aget(obj, "choices")
			var msg map[string]any
			if len(choices) > 0 {
				if ch, ok := choices[0].(map[string]any); ok {
					msg, _ = ch["message"].(map[string]any)
				}
			}
			if msg == nil {
				errMsg = "response missing choices[0].message"
			} else {
				if rawContent, ok := msg["content"].(string); ok {
					content = rawContent
				} else if msg["content"] == nil {
					errMsg = "response message.content is null"
				} else {
					content = fmt.Sprint(msg["content"])
				}
			}
		}
		_ = status
		if errMsg != "" {
			requestErrors++
			say("[FAIL] %s: request error: %s", task.ID, previewText(errMsg))
			results = append(results, verifyCaseResult{ID: task.ID, Pass: false, Answer: ""})
			continue
		}
		ok := testAnswer(content, task.Match, task.Pattern)
		if ok {
			passCount++
		}
		tag := "FAIL"
		if ok {
			tag = "PASS"
		}
		say("[%s] %s: %s", tag, task.ID, previewText(content))
		results = append(results, verifyCaseResult{ID: task.ID, Pass: ok, Answer: previewText(content)})
	}

	createdAt := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	baselinePath := filepath.Join(baselineDir, modelHash+".tsv")
	baselineInfo := map[string]any{"status": "none"}
	exitCode := 0
	if requestErrors > 0 {
		exitCode = 1
	}

	if saveBaseline {
		if requestErrors > 0 {
			say("request errors occurred; baseline NOT saved")
		} else {
			oldBase, statErr := os.Stat(baselinePath)
			_ = oldBase
			if statErr == nil && passCount < len(tasks) && !allowFailedBaseline {
				say("refusing to overwrite existing baseline with non-passing results (%d/%d); pass --allow-failed-baseline to force", passCount, len(tasks))
				baselineInfo["status"] = "save-refused"
				if exitCode == 0 {
					exitCode = 1
				}
			} else {
				lines := []string{
					"schema\t2", "suite\t" + verifySuiteVersion, "created_at\t" + createdAt,
					"model_file\t" + modelFile, "model_sha256\t" + modelHash,
					"build_info\t" + strings.ReplaceAll(buildInfo, "\t", " "), "n_ctx\t" + strconv.Itoa(nCtx),
					"chat_template_sha256\t" + templateHash, "tasks_sha256\t" + tasksHash,
				}
				for _, r := range results {
					pv := "0"
					if r.Pass {
						pv = "1"
					}
					lines = append(lines, "case\t"+r.ID+"\t"+pv)
				}
				text := strings.Join(lines, "\n") + "\n"
				if err := writeFileAtomic(baselinePath, []byte(text), 0o644); err != nil {
					say("cannot write baseline: %s", err.Error())
					return 1
				}
				baselineInfo["status"] = "saved"
				say("baseline saved: %s", baselinePath)
				say("pass %d/%d", passCount, len(tasks))
			}
		}
	} else if fileExists(baselinePath) {
		meta, err := readBaseline(baselinePath)
		if err != nil {
			say("cannot read baseline: %s", err.Error())
			return 1
		}
		if meta.fields["schema"] != "2" || meta.fields["suite"] != verifySuiteVersion {
			say("unrecognised baseline format: %s", baselinePath)
			return 1
		}
		say("baseline: %s (created %s)", baselinePath, meta.fields["created_at"])
		var diffs []string
		if meta.fields["model_sha256"] != "" && meta.fields["model_sha256"] != modelHash {
			diffs = append(diffs, "model_sha256")
		}
		if meta.fields["build_info"] != buildInfo {
			diffs = append(diffs, fmt.Sprintf("build_info: baseline=%s current=%s", meta.fields["build_info"], buildInfo))
		}
		if meta.fields["n_ctx"] != strconv.Itoa(nCtx) {
			diffs = append(diffs, fmt.Sprintf("n_ctx: baseline=%s current=%d", meta.fields["n_ctx"], nCtx))
		}
		if meta.fields["chat_template_sha256"] != templateHash {
			diffs = append(diffs, "chat_template_sha256")
		}
		if th := meta.fields["tasks_sha256"]; th != "" && th != tasksHash {
			diffs = append(diffs, "tasks_sha256 (task file changed since baseline)")
		}
		if len(diffs) > 0 {
			say("environment differs from baseline; pass/fail is NOT compared.")
			for _, d := range diffs {
				say("  %s", d)
			}
			baselineInfo["status"] = "environment-mismatch"
			say("pass %d/%d (not comparable)", passCount, len(tasks))
		} else {
			basePass := 0
			for _, v := range meta.cases {
				if v == "1" {
					basePass++
				}
			}
			var regressions, improvements []string
			for _, r := range results {
				wasStr, found := meta.cases[r.ID]
				if !found {
					say("no baseline result for %s", r.ID)
					continue
				}
				was := wasStr == "1"
				if was && !r.Pass {
					regressions = append(regressions, r.ID)
				} else if !was && r.Pass {
					improvements = append(improvements, r.ID)
				}
			}
			sort.Strings(regressions)
			sort.Strings(improvements)
			if regressions == nil {
				regressions = []string{}
			}
			if improvements == nil {
				improvements = []string{}
			}
			baselineInfo = map[string]any{"status": "compared", "regressions": regressions, "improvements": improvements}
			say("pass %d/%d (baseline %d/%d)", passCount, len(tasks), basePass, len(meta.cases))
			if len(regressions) > 0 {
				say("regression candidates (passed before, fail now): %s", strings.Join(regressions, ", "))
				if exitCode == 0 {
					exitCode = 3
				}
			} else {
				say("regression candidates: none")
			}
			if len(improvements) > 0 {
				say("improved: %s", strings.Join(improvements, ", "))
			}
		}
	} else {
		say("no baseline for %s (sha256 %s)", modelFile, modelHash)
		say("pass %d/%d", passCount, len(tasks))
		say("run again with --save-baseline to record this result as the baseline")
	}

	report := map[string]any{
		"schema": 1, "created_at": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"suite": verifySuiteVersion, "model_file": modelFile, "model_sha256": modelHash,
		"build_info": buildInfo, "n_ctx": nCtx, "chat_template_sha256": templateHash,
		"tasks_sha256": tasksHash, "results": results,
		"summary": map[string]any{"pass": passCount, "total": len(tasks)}, "baseline": baselineInfo,
	}
	outDir := outDirOverride
	if outDir == "" {
		outDir = filepath.Join(findDeployDir(), "out")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		say("cannot create report directory: %s", err.Error())
		if exitCode == 0 {
			exitCode = 1
		}
		return exitCode
	}
	reportFile := filepath.Join(outDir, fmt.Sprintf("verify-%s-%d.json", time.Now().Format("20060102-150405"), os.Getpid()))
	if err := writeJSONAtomic(reportFile, report); err != nil {
		say("cannot write report: %s", err.Error())
		if exitCode == 0 {
			exitCode = 1
		}
	} else {
		say("report: %s", reportFile)
	}
	return exitCode
}
