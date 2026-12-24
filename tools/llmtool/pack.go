// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	closeErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return closeErr
}

// isELF reports whether a file has an ELF magic header (Linux/Unix executable or .so).
func isELF(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [4]byte
	_, err = f.Read(hdr[:])
	return err == nil && hdr[0] == 0x7f && hdr[1] == 'E' && hdr[2] == 'L' && hdr[3] == 'F'
}

func copyTree(srcDir, dstDir string) error {
	return filepath.Walk(srcDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		// Skip symlinks that point outside or directories via symlinks by copying targets conservatively.
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dstDir, rel)
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(target, dst); err != nil {
				// Fallback on filesystems without symlink privilege: materialize file target.
				resolved := p
				if !filepath.IsAbs(target) {
					resolved = filepath.Join(filepath.Dir(p), target)
				}
				if !fileExists(resolved) {
					return nil
				}
				return copyFile(resolved, dst, 0o644)
			}
			return nil
		}
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(strings.ToLower(p), ".sh") || info.Mode()&0o111 != 0 || isELF(p) {
			mode = 0o755
		}
		return copyFile(p, dst, mode)
	})
}

func pathWithin(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

var requiredBinaries = []string{
	"llm-tool-windows-amd64.exe",
	"llm-tool-linux-amd64",
	"llm-tool-linux-arm64",
	"llm-tool-darwin-amd64",
	"llm-tool-darwin-arm64",
}

var bundleDeployFiles = []string{
	"deploy.ps1", "start.sh", "START.bat",
	"selfcheck.ps1", "selfcheck.sh", "verify.ps1", "verify.sh", "assess.ps1",
	"catalog_models.tsv", "catalog_runtime.tsv", "smoke_tasks.psv",
}

func defaultRuntimeDir(projectDir string) string {
	preferred := filepath.Join(projectDir, "cache", "llama-b13415")
	if dirExists(preferred) {
		return preferred
	}
	g, _ := filepath.Glob(filepath.Join(projectDir, "cache", "llama-*"))
	for _, d := range g {
		if dirExists(d) {
			return d
		}
	}
	return preferred
}

func runPack(argv []string) int {
	fs := newFlagSet("pack", "Build a self-contained offline bundle directory (refuses non-empty output).")
	out := fs.String("out", "", "Output directory (must be new or empty)")
	runtimeDir := fs.String("runtime-dir", "", "Directory containing prebuilt llama-server and libraries")
	modelsDir := fs.String("models-dir", "", "Directory containing GGUF models (default project models/)")
	filter := fs.String("models", "", "Comma-separated filename substrings to include (empty = all GGUF files)")
	binDirFlag := fs.String("bin-dir", "", "Directory containing prebuilt llm-tool binaries (default deploy/bin)")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "pack requires --out")
		return 2
	}

	deployDir := findDeployDir()
	projectDir := filepath.Dir(deployDir)
	if *modelsDir == "" {
		*modelsDir = filepath.Join(projectDir, "models")
	}
	if *runtimeDir == "" {
		*runtimeDir = defaultRuntimeDir(projectDir)
	}

	outAbs, err := filepath.Abs(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pack invalid --out:", err)
		return 1
	}
	rtAbs, _ := filepath.Abs(*runtimeDir)
	if pathWithin(outAbs, rtAbs) || pathWithin(rtAbs, outAbs) {
		fmt.Fprintln(os.Stderr, "pack refuses overlapping --out and --runtime-dir:", outAbs, "vs", rtAbs)
		return 2
	}

	// Validate all inputs BEFORE writing anything so no partial bundle is produced.
	createdByUs := false
	if st, statErr := os.Stat(outAbs); statErr == nil {
		if !st.IsDir() {
			fmt.Fprintln(os.Stderr, "pack --out exists and is not a directory:", outAbs)
			return 2
		}
		entries, readErr := os.ReadDir(outAbs)
		if readErr != nil || len(entries) > 0 {
			fmt.Fprintln(os.Stderr, "pack refuses non-empty output directory:", outAbs)
			return 2
		}
	} else if os.IsNotExist(statErr) {
		createdByUs = true
	} else {
		fmt.Fprintln(os.Stderr, "pack cannot stat --out:", statErr)
		return 1
	}

	binDir := *binDirFlag
	if binDir == "" {
		binDir = filepath.Join(deployDir, "bin")
	}
	for _, b := range requiredBinaries {
		if !fileExists(filepath.Join(binDir, b)) {
			fmt.Fprintln(os.Stderr, "pack missing required prebuilt binary:", filepath.Join(binDir, b))
			return 1
		}
	}
	if !dirExists(*runtimeDir) {
		fmt.Fprintln(os.Stderr, "pack --runtime-dir does not exist or is not a directory:", *runtimeDir)
		return 1
	}
	hasServer := false
	_ = filepath.Walk(*runtimeDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		low := strings.ToLower(info.Name())
		if low == "llama-server" || low == "llama-server.exe" {
			hasServer = true
		}
		return nil
	})
	if !hasServer {
		fmt.Fprintln(os.Stderr, "pack --runtime-dir contains no llama-server executable:", *runtimeDir)
		return 1
	}

	for _, name := range bundleDeployFiles {
		if !fileExists(filepath.Join(deployDir, name)) {
			fmt.Fprintln(os.Stderr, "pack missing deploy file to bundle:", filepath.Join(deployDir, name))
			return 1
		}
	}
	if !fileExists(filepath.Join(projectDir, "README.md")) {
		fmt.Fprintln(os.Stderr, "pack missing project README.md")
		return 1
	}
	docFiles, _ := filepath.Glob(filepath.Join(projectDir, "docs", "*.md"))
	if len(docFiles) == 0 {
		fmt.Fprintln(os.Stderr, "pack found no docs/*.md manuals to bundle")
		return 1
	}

	var filters []string
	for _, f := range strings.Split(*filter, ",") {
		if s := strings.TrimSpace(f); s != "" {
			filters = append(filters, s)
		}
	}
	models, _ := filepath.Glob(filepath.Join(*modelsDir, "*.gguf"))
	var chosenModels []string
	filterHits := make([]int, len(filters))
	for _, m := range models {
		if !fileExists(m) {
			continue
		}
		base := filepath.Base(m)
		keep := len(filters) == 0
		for i, f := range filters {
			if strings.Contains(base, f) {
				keep = true
				filterHits[i]++
			}
		}
		if keep {
			chosenModels = append(chosenModels, m)
		}
	}
	for i, cnt := range filterHits {
		if cnt == 0 {
			fmt.Fprintf(os.Stderr, "pack filter %q matched no GGUF files in %s\n", filters[i], *modelsDir)
			return 1
		}
	}
	if len(chosenModels) == 0 {
		fmt.Fprintln(os.Stderr, "pack found no matching GGUF models")
		return 1
	}

	// Transactional output: roll back files we created if any write fails.
	// outAbs is guaranteed empty before we start writing below.
	rollback := func() {
		if createdByUs {
			removeDirIfNew(outAbs, true)
			return
		}
		for _, sub := range []string{"deploy", "docs", "models", "runtime", "README.md", "START.bat", "start.sh"} {
			p := filepath.Join(outAbs, sub)
			if _, err := os.Lstat(p); err == nil {
				_ = os.RemoveAll(p)
			}
		}
	}

	if err := os.MkdirAll(filepath.Join(outAbs, "deploy", "bin"), 0o755); err != nil {
		rollback()
		fmt.Fprintln(os.Stderr, "pack mkdir:", err)
		return 1
	}
	for _, name := range bundleDeployFiles {
		src := filepath.Join(deployDir, name)
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := copyFile(src, filepath.Join(outAbs, "deploy", name), mode); err != nil {
			rollback()
			fmt.Fprintln(os.Stderr, "pack copy script:", err)
			return 1
		}
	}
	// Copy top-level README and docs/*.md manuals at matching relative layout so links stay valid.
	if err := copyFile(filepath.Join(projectDir, "README.md"), filepath.Join(outAbs, "README.md"), 0o644); err != nil {
		rollback()
		fmt.Fprintln(os.Stderr, "pack copy README.md:", err)
		return 1
	}
	for _, docSrc := range docFiles {
		dst := filepath.Join(outAbs, "docs", filepath.Base(docSrc))
		if err := copyFile(docSrc, dst, 0o644); err != nil {
			rollback()
			fmt.Fprintln(os.Stderr, "pack copy docs:", err)
			return 1
		}
	}
	// Copy acceptance data fixtures when present so bundled assess can use GSM8K.
	dataSrc := filepath.Join(deployDir, "acceptance", "data")
	if dirExists(dataSrc) {
		if err := copyTree(dataSrc, filepath.Join(outAbs, "deploy", "acceptance", "data")); err != nil {
			rollback()
			fmt.Fprintln(os.Stderr, "pack copy data:", err)
			return 1
		}
	}
	// Copy all platform binaries plus llm-tool.exe alias for Windows fallback.
	for _, b := range requiredBinaries {
		if err := copyFile(filepath.Join(binDir, b), filepath.Join(outAbs, "deploy", "bin", b), 0o755); err != nil {
			rollback()
			fmt.Fprintln(os.Stderr, "pack copy binary:", err)
			return 1
		}
	}
	if alias := filepath.Join(binDir, "llm-tool.exe"); fileExists(alias) {
		if err := copyFile(alias, filepath.Join(outAbs, "deploy", "bin", "llm-tool.exe"), 0o755); err != nil {
			rollback()
			fmt.Fprintln(os.Stderr, "pack copy binary alias:", err)
			return 1
		}
	}

	copiedModels := 0
	for _, m := range chosenModels {
		base := filepath.Base(m)
		fmt.Printf("[pack] copying model %s\n", base)
		if err := copyFile(m, filepath.Join(outAbs, "models", base), 0o644); err != nil {
			rollback()
			fmt.Fprintln(os.Stderr, "pack copy model:", err)
			return 1
		}
		copiedModels++
	}

	fmt.Println("[pack] copying runtime files ...")
	if err := copyTree(*runtimeDir, filepath.Join(outAbs, "runtime", "bundled")); err != nil {
		rollback()
		fmt.Fprintln(os.Stderr, "pack copy runtime:", err)
		return 1
	}
	winBat := "@echo off\r\nchcp 65001 >nul\r\ncall \"%~dp0deploy\\START.bat\" %*\r\n"
	if err := writeFileAtomic(filepath.Join(outAbs, "START.bat"), []byte(winBat), 0o644); err != nil {
		rollback()
		fmt.Fprintln(os.Stderr, "pack write root START.bat:", err)
		return 1
	}
	shWrap := "#!/bin/sh\nDIR=$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)\nexec \"$DIR/deploy/start.sh\" --package=\"$DIR\" \"$@\"\n"
	if err := writeFileAtomic(filepath.Join(outAbs, "start.sh"), []byte(shWrap), 0o755); err != nil {
		rollback()
		fmt.Fprintln(os.Stderr, "pack write root start.sh:", err)
		return 1
	}
	// Restore executable bits on Unix-hosted outputs as well.
	if runtime.GOOS != "windows" {
		_ = os.Chmod(filepath.Join(outAbs, "start.sh"), 0o755)
	}
	fmt.Printf("[pack] offline package ready: %s (models=%d)\n", outAbs, copiedModels)
	return 0
}
