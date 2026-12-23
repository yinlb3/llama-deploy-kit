// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type modelEntry struct {
	Name   string
	SizeMB int
	Quant  string
	Param  string
	Vendor string
	File   string
	Repo   string
	Path   string
}

var (
	reQuant = regexp.MustCompile(`Q[2-8]_[0-9]_[A-Z]+|Q[2-8]_[0-9]|F16|BF16|F32`)
	reParam = regexp.MustCompile(`(\d+(?:\.\d+)?)B`)
)

func cleanTSVField(s string) string {
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.ReplaceAll(s, "\n", " ")
}

// vendorForLocal maps a model filename to a canonical vendor using one rule set
// shared by Windows, Linux and macOS shells.
func vendorForLocal(name string) string {
	low := strings.ToLower(name)
	switch {
	case strings.Contains(low, "qwen"):
		return "Qwen"
	case strings.Contains(low, "llama"):
		return "Meta-Llama"
	case strings.Contains(low, "deepseek"):
		return "DeepSeek"
	case strings.Contains(low, "mistral"), strings.Contains(low, "nemo"):
		return "Mistral"
	case strings.Contains(low, "phi"):
		return "Microsoft"
	case strings.Contains(low, "gemma"):
		return "Google"
	default:
		return "Other"
	}
}

// vendorForCatalog mirrors catalog vendor prefixes into display vendors.
func vendorForCatalog(vendor, name string) string {
	v := strings.TrimSpace(vendor)
	if v == "" || strings.EqualFold(v, "local") {
		return vendorForLocal(name)
	}
	v = strings.Split(v, "/")[0]
	switch v {
	case "deepseek-ai", "DeepSeek", "deepseek":
		return "DeepSeek"
	case "mistralai", "Mistral", "mistral":
		return "Mistral"
	case "microsoft", "Microsoft":
		return "Microsoft"
	case "google", "Google":
		return "Google"
	case "meta-llama", "Meta-Llama":
		return "Meta-Llama"
	case "Qwen", "qwen", "QwenLM":
		return "Qwen"
	}
	return v
}

func scanLocalModels(dir string) []modelEntry {
	out := []modelEntry{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.EqualFold(filepath.Ext(name), ".gguf") {
			continue
		}
		st, err := e.Info()
		if err != nil {
			continue
		}
		full := filepath.Join(dir, name)
		if abs, err := filepath.Abs(full); err == nil {
			full = abs
		}
		quant := reQuant.FindString(name)
		param := ""
		if m := reParam.FindStringSubmatch(name); len(m) > 1 {
			param = m[1] + "B"
		}
		out = append(out, modelEntry{
			Name: name, SizeMB: int(float64(st.Size())/(1024*1024) + 0.5),
			Quant: quant, Param: param, Vendor: vendorForLocal(name),
			File: name, Path: full,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func readCatalogModels(path string) []modelEntry {
	out := []modelEntry{}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	lines := strings.Split(strings.ReplaceAll(string(bytesTrimBOM(b)), "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		p := strings.Split(line, "\t")
		if i == 0 && len(p) > 0 && p[0] == "name" {
			continue
		}
		if len(p) < 7 {
			continue
		}
		repo := strings.TrimSpace(p[6])
		// Never offer models without a download repository in online mode.
		if repo == "" || !strings.Contains(repo, "/") {
			continue
		}
		sizeMB, err := strconv.Atoi(strings.TrimSpace(p[2]))
		if err != nil || sizeMB <= 0 {
			continue
		}
		out = append(out, modelEntry{
			Name: p[0], SizeMB: sizeMB, Quant: p[3], Param: p[4],
			Vendor: vendorForCatalog(p[5], p[0]), File: p[1], Repo: repo, Path: "",
		})
	}
	return out
}

func runModelsCmd(argv []string) int {
	fs := newFlagSet("models", "List models as tab-separated values (name, sizeMB, quant, param, vendor, file, repo, path).")
	dir := fs.String("dir", "", "Local directory containing .gguf model files")
	catalog := fs.String("catalog", "", "Online catalog_models.tsv path (filters out empty repos)")
	vendors := fs.Bool("vendors", false, "Print sorted vendor summary (vendor<TAB>count) instead of models")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var items []modelEntry
	switch {
	case *catalog != "":
		items = readCatalogModels(*catalog)
	case *dir != "":
		items = scanLocalModels(*dir)
	default:
		fmt.Fprintln(os.Stderr, "models requires --dir or --catalog")
		return 2
	}
	if *vendors {
		counts := map[string]int{}
		for _, m := range items {
			counts[m.Vendor]++
		}
		names := make([]string, 0, len(counts))
		for v := range counts {
			names = append(names, v)
		}
		sort.Slice(names, func(i, j int) bool {
			li, lj := strings.ToLower(names[i]), strings.ToLower(names[j])
			if li != lj {
				return li < lj
			}
			return names[i] < names[j]
		})
		for _, v := range names {
			fmt.Printf("%s\t%d\n", cleanTSVField(v), counts[v])
		}
		return 0
	}
	for _, m := range items {
		fmt.Printf("%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
			cleanTSVField(m.Name), m.SizeMB, cleanTSVField(m.Quant), cleanTSVField(m.Param),
			cleanTSVField(m.Vendor), cleanTSVField(m.File), cleanTSVField(m.Repo), cleanTSVField(m.Path))
	}
	return 0
}
