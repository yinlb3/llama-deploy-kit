// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelsCommandHelpers(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"deepseek-coder-1.3b-Q4_K_M.gguf", "Qwen3.5-0.8B-Q4_K_M.gguf", "README.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	items := scanLocalModels(dir)
	if len(items) != 2 {
		t.Fatalf("expected 2 gguf models, got %d", len(items))
	}
	// Deterministic case-insensitive ordering: deepseek before Qwen.
	if items[0].Vendor != "DeepSeek" || items[1].Vendor != "Qwen" {
		t.Fatalf("vendor mapping mismatch: %+v", items)
	}
	if v := vendorForLocal("deepseek-coder-1.3b.gguf"); v != "DeepSeek" {
		t.Fatalf("lowercase deepseek must map to DeepSeek, got %s", v)
	}

	// Online catalog filters empty repos.
	catPath := filepath.Join(dir, "catalog.tsv")
	cat := "name\tfile\tsizeMB\tquant\tparam\tvendor\trepo\n" +
		"good.gguf\tgood.gguf\t500\tQ4_K_M\t1B\tQwen\tunsloth/good-GGUF\n" +
		"bad.gguf\tbad.gguf\t500\tQ4_K_M\t1B\tQwen\t\n"
	if err := os.WriteFile(catPath, []byte(cat), 0o644); err != nil {
		t.Fatal(err)
	}
	catItems := readCatalogModels(catPath)
	if len(catItems) != 1 || catItems[0].Name != "good.gguf" {
		t.Fatalf("empty repo entry was not filtered: %+v", catItems)
	}
}

func TestPackValidationAndBundle(t *testing.T) {
	tmp := t.TempDir()
	// 1. Overlapping --out inside --runtime-dir must be rejected.
	rtSrc := filepath.Join(tmp, "rt")
	if err := os.MkdirAll(rtSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if rc := runPack([]string{"--out", filepath.Join(rtSrc, "out"), "--runtime-dir", rtSrc}); rc == 0 {
		t.Fatal("pack must reject --out nested inside --runtime-dir")
	}
	// 2. Missing runtime dir must fail without creating --out.
	outMissingRt := filepath.Join(tmp, "should-not-exist")
	if rc := runPack([]string{"--out", outMissingRt, "--runtime-dir", filepath.Join(tmp, "no-such-rt"), "--models-dir", tmp}); rc == 0 {
		t.Fatal("pack must fail when --runtime-dir missing")
	}
	if _, err := os.Stat(outMissingRt); !os.IsNotExist(err) {
		t.Fatal("pack must not create --out when runtime validation fails")
	}
	// 3. Non-empty --out must be refused and its existing files preserved.
	nonEmpty := filepath.Join(tmp, "existing")
	if err := os.MkdirAll(nonEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	keepFile := filepath.Join(nonEmpty, "keep.txt")
	if err := os.WriteFile(keepFile, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := runPack([]string{"--out", nonEmpty}); rc == 0 {
		t.Fatal("pack must refuse non-empty --out")
	}
	if b, err := os.ReadFile(keepFile); err != nil || string(b) != "keep-me" {
		t.Fatal("pack touched files inside non-empty --out")
	}
	// 4. Successful bundle with dummy model and runtime.
	modelDir := filepath.Join(tmp, "m")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "Qwen-test-0.8B-Q4_K_M.gguf"), []byte("dummy-gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	serverName := "llama-server"
	if strings.Contains(os.Getenv("OS"), "Windows") || filepath.Separator == '\\' {
		serverName = "llama-server.exe"
	}
	if err := os.WriteFile(filepath.Join(rtSrc, serverName), []byte("dummy-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	testBinDir := filepath.Join(tmp, "prebuilt-bin")
	if err := os.MkdirAll(testBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, b := range requiredBinaries {
		if err := os.WriteFile(filepath.Join(testBinDir, b), []byte("dummy-llm-tool"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outOK := filepath.Join(tmp, "bundle")
	if rc := runPack([]string{"--out", outOK, "--runtime-dir", rtSrc, "--models-dir", modelDir, "--models", "Qwen-test", "--bin-dir", testBinDir}); rc != 0 {
		t.Fatalf("pack failed unexpectedly rc=%d", rc)
	}
	for _, rel := range []string{"START.bat", "start.sh", "README.md", "docs/deployment.md", "docs/acceptance.md", "models/Qwen-test-0.8B-Q4_K_M.gguf", "deploy/deploy.ps1", "deploy/bin/llm-tool-linux-amd64"} {
		if !fileExists(filepath.Join(outOK, filepath.FromSlash(rel))) {
			t.Fatalf("bundle missing expected file %s", rel)
		}
	}
	batBytes, _ := os.ReadFile(filepath.Join(outOK, "START.bat"))
	if !strings.Contains(string(batBytes), "\r\n") {
		t.Fatal("bundled root START.bat must use CRLF")
	}
	shBytes, _ := os.ReadFile(filepath.Join(outOK, "start.sh"))
	if strings.Contains(string(shBytes), "\r\n") {
		t.Fatal("bundled root start.sh must use LF")
	}
}
