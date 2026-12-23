// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
)

const rootUsage = `Usage: llm-tool <subcommand> [flags]

Subcommands:
  plan       Compute static GGUF VRAM/RAM deployment plan (JSON or line)
  models     List offline models or online catalog entries as TSV
  selfcheck  Run six startup contract checks against a running server
  verify     Run fixed-prompt regression smoke suite with optional baseline
  assess     Run full acceptance benchmark against a running server
  matrix     Batch deploy, assess, and stop local GGUF models (Go matrix runner)
  pack       Build a self-contained offline bundle directory

Run "llm-tool <subcommand> --help" for subcommand flags.
`

func newFlagSet(name, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.Usage = func() {
		w := os.Stderr
		fmt.Fprintf(w, "Usage: llm-tool %s [flags]\n%s\nFlags:\n", name, usage)
		fs.PrintDefaults()
	}
	return fs
}

func main() {
	os.Exit(dispatch(os.Args[1:]))
}

func dispatch(argv []string) int {
	if len(argv) == 0 {
		fmt.Fprint(os.Stderr, rootUsage)
		return 1
	}
	switch argv[0] {
	case "help", "-h", "--help":
		fmt.Print(rootUsage)
		return 0
	case "plan":
		return runPlanCmd(argv[1:])
	case "models":
		return runModelsCmd(argv[1:])
	case "selfcheck":
		return runSelfcheckCmd(argv[1:])
	case "verify":
		return runVerifyCmd(argv[1:])
	case "assess":
		return runAssess(argv[1:])
	case "matrix":
		return runMatrixCmd(argv[1:])
	case "pack":
		return runPack(argv[1:])
	default:
		fmt.Fprintln(os.Stderr, "unknown subcommand:", argv[0])
		fmt.Fprint(os.Stderr, rootUsage)
		return 1
	}
}

func runPlanCmd(argv []string) int {
	fs := newFlagSet("plan", "Static GGUF VRAM/KV feasibility and offload plan.")
	model := fs.String("model", "", "Path to the GGUF model file (required)")
	vram := fs.Int("vram", 0, "Total GPU VRAM in MiB (required)")
	ram := fs.Int("ram", -1, "Total system RAM in MiB (-1 = detect from OS)")
	ctx := fs.Int("ctx", 0, "Context length override (0 = automatic, capped at model context)")
	kv := fs.String("kv", "", "KV cache type override, e.g. F16, Q8_0, Q4_0 (empty = automatic)")
	offload := fs.String("offload", "", "Offload mode override: full, partial, cpu (empty = automatic)")
	parallel := fs.Int("parallel", 1, "Server slot count for planning metadata")
	format := fs.String("format", "json", "Output format: json or line")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *model == "" || *vram <= 0 {
		fmt.Fprintln(os.Stderr, "plan requires --model and --vram")
		return 2
	}
	info, err := readGgufInfo(*model)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gguf read error:", err)
		return 1
	}
	ramMB := *ram
	if ramMB < 0 {
		ramMB = totalRAMMiB()
	}
	p, err := buildPlanChecked(info, *vram, ramMB, *parallel, *ctx, *kv, *offload)
	if err != nil {
		fmt.Fprintln(os.Stderr, "plan parameter error:", err)
		return 2
	}
	if *format == "line" {
		feas := 0
		if p.Feasible {
			feas = 1
		}
		fmt.Printf("%d|%.2f|%s|%s|%d|%s\n", feas, p.Ratio, p.Offload, p.Kv, p.Ctx, p.Reason)
		return 0
	}
	b, _ := json.Marshal(p)
	fmt.Println(string(b))
	return 0
}
