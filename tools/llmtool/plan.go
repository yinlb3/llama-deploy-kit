// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"fmt"
	"math"
	"strings"
)

const (
	defaultRuntimeMB    = 768
	defaultCPURuntimeMB = 512
	maxAutoCtx          = 32768
)

type Plan struct {
	Budget        int     `json:"Budget"`
	VramReserve   int     `json:"VramReserve"`
	RuntimeMB     int     `json:"RuntimeMB"`
	Ratio         float64 `json:"Ratio"`
	Feasible      bool    `json:"Feasible"`
	FullGpu       bool    `json:"FullGpu"`
	Offload       string  `json:"Offload"`
	Kv            string  `json:"Kv"`
	Ctx           int     `json:"Ctx"`
	Parallel      int     `json:"Parallel"`
	Reason        string  `json:"Reason"`
	WeightsMB     int     `json:"WeightsMB"`
	KvMB          float64 `json:"KvMB"`
	FullGpuNeedMB float64 `json:"FullGpuNeedMB"`
	MaxGpuLayers  int     `json:"MaxGpuLayers"`
	CpuNeedMB     int     `json:"CpuNeedMB"`
	RamBudgetMB   int     `json:"RamBudgetMB"`
	RamReserveMB  int     `json:"RamReserveMB"`
	RamTotalMB    int     `json:"RamTotalMB"`
	RamKnown      bool    `json:"RamKnown"`
	ContextLength int64   `json:"ContextLength"`
	BlockCount    int     `json:"BlockCount"`
}

func vramBudgetMB(vramMB int) (int, int) {
	reserve := int(math.Max(math.Ceil(float64(vramMB)*0.18), 1536))
	budget := vramMB - reserve
	if budget < 0 {
		budget = 0
	}
	return budget, reserve
}

type kvCandidate struct {
	kv  string
	ctx int
}

// autoCandidates orders candidates from most preferred to least preferred:
// preserve full-GPU offload by trading KV precision and context length in a
// fixed order so that lowering the VRAM budget never increases chosen KV usage.
func autoCandidates(ctxCap int) []kvCandidate {
	caps := []int{32768, 32768, 16384, 8192, 16384, 8192}
	kvs := []string{"F16", "Q8_0", "Q8_0", "Q8_0", "Q4_0", "Q4_0"}
	out := make([]kvCandidate, 0, len(kvs))
	seen := map[string]bool{}
	for i := range kvs {
		c := caps[i]
		if c > ctxCap {
			c = ctxCap
		}
		key := fmt.Sprintf("%s@%d", kvs[i], c)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, kvCandidate{kv: kvs[i], ctx: c})
	}
	return out
}

// buildPlan keeps the historical helper signature for unit tests.
func buildPlan(info GgufInfo, vramMB, ramMB int, ctxOverride int, kvOverride, offloadOverride string) Plan {
	p, err := buildPlanChecked(info, vramMB, ramMB, 1, ctxOverride, kvOverride, offloadOverride)
	if err != nil {
		return Plan{Feasible: false, Reason: err.Error(), ContextLength: info.ContextLength, BlockCount: info.BlockCount}
	}
	return p
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func buildPlanChecked(info GgufInfo, vramMB, ramMB, parallel, ctxOverride int, kvOverride, offloadOverride string) (Plan, error) {
	kvOverride = strings.TrimSpace(kvOverride)
	if kvOverride != "" {
		if _, ok := kvBytesPerElement(kvOverride); !ok {
			return Plan{}, fmt.Errorf("unsupported KV cache type %q (allowed: F32, F16, BF16, F8_E4M3, Q8_0, Q4_0, Q4_1, Q5_0, Q5_1, IQ4_NL)", kvOverride)
		}
		kvOverride = normalizeKVType(kvOverride)
	}
	offloadOverride = strings.ToLower(strings.TrimSpace(offloadOverride))
	if offloadOverride != "" && offloadOverride != "full" && offloadOverride != "partial" && offloadOverride != "cpu" {
		return Plan{}, fmt.Errorf("unsupported offload mode %q (allowed: full, partial, cpu)", offloadOverride)
	}
	if parallel < 1 {
		parallel = 1
	}
	if vramMB < 0 {
		vramMB = 0
	}
	if ramMB < 0 {
		ramMB = totalRAMMiB()
	}

	budget, reserve := vramBudgetMB(vramMB)
	weights := int(math.Round(float64(info.FileSizeBytes) / (1024 * 1024)))
	ratio := 99.0
	if budget > 0 {
		ratio = roundN(float64(weights)/float64(budget), 2)
	}
	p := Plan{
		Budget: budget, VramReserve: reserve, RuntimeMB: defaultRuntimeMB, Ratio: ratio,
		WeightsMB: weights, RamTotalMB: ramMB,
		ContextLength: info.ContextLength, BlockCount: info.BlockCount, Parallel: parallel,
	}
	ramBudget := 0
	if ramMB > 0 {
		p.RamReserveMB = int(math.Max(math.Ceil(float64(ramMB)*0.25), 2048))
		ramBudget = ramMB - p.RamReserveMB
		if ramBudget < 0 {
			ramBudget = 0
		}
		p.RamBudgetMB = ramBudget
		p.RamKnown = true
	}
	if info.BlockCount <= 0 || info.FileSizeBytes <= 0 {
		p.Reason = "GGUF metadata incomplete; refusing static plan"
		return p, nil
	}

	ctxCap := maxAutoCtx
	if info.ContextLength > 0 && info.ContextLength < maxAutoCtx {
		ctxCap = int(info.ContextLength)
	}
	// Explicit --ctx is capped by the model's trained context length (when known),
	// not hard-capped at 32768. Auto mode stays within ctxCap.
	explicitCtxMax := ctxCap
	if info.ContextLength > int64(ctxCap) {
		explicitCtxMax = int(info.ContextLength)
	}
	ctx := 0
	if ctxOverride > 0 {
		ctx = ctxOverride
		if ctx > explicitCtxMax {
			ctx = explicitCtxMax
		}
	}

	fitFull := func(kv string, c int) bool {
		need := float64(weights) + kvCacheMB(info, c, kv) + float64(defaultRuntimeMB)
		return need <= float64(budget)
	}

	if offloadOverride == "" || offloadOverride == "full" {
		if kvOverride == "" && ctx == 0 {
			cands := autoCandidates(ctxCap)
			for _, cand := range cands {
				if fitFull(cand.kv, cand.ctx) {
					p.Kv, p.Ctx = cand.kv, cand.ctx
					return finalizePlan(info, p, weights, budget, ramBudget, "full"), nil
				}
			}
			if offloadOverride == "full" {
				// Explicit --offload full with no fitting candidate: report best
				// full-GPU candidate as infeasible rather than silently switching.
				p.Kv, p.Ctx = cands[len(cands)-1].kv, cands[len(cands)-1].ctx
				return finalizePlan(info, p, weights, budget, ramBudget, "full"), nil
			}
			// Automatic partial fallback: use smallest auto KV/context pair.
			last := cands[len(cands)-1]
			p.Kv, p.Ctx = last.kv, last.ctx
			return finalizePlan(info, p, weights, budget, ramBudget, ""), nil
		}
	}

	// Explicit ctx and/or kv (or explicit partial/cpu): honor requested values.
	if ctx == 0 {
		ctx = ctxCap
	}
	kv := kvOverride
	if kv == "" {
		kv = "F16"
		if !fitFull(kv, ctx) {
			for _, cand := range []string{"Q8_0", "Q4_0"} {
				if fitFull(cand, ctx) {
					kv = cand
					break
				}
			}
		}
	}
	p.Kv, p.Ctx = kv, ctx
	return finalizePlan(info, p, weights, budget, ramBudget, offloadOverride), nil
}

func finalizePlan(info GgufInfo, p Plan, weights, budget, ramBudget int, offloadMode string) Plan {
	kvF := kvCacheMB(info, p.Ctx, p.Kv)
	fullNeed := float64(weights) + kvF + float64(p.RuntimeMB)
	p.KvMB = roundN(kvF, 1)
	p.FullGpuNeedMB = roundN(fullNeed, 1)

	perLayer := 0.0
	if info.BlockCount > 0 {
		perLayer = (float64(weights) + kvF) / float64(info.BlockCount)
	}
	maxNgLForBudget := 0
	if budget > p.RuntimeMB && perLayer > 0 {
		maxNgLForBudget = int(math.Floor(float64(budget-p.RuntimeMB) / perLayer))
	}
	if maxNgLForBudget > info.BlockCount {
		maxNgLForBudget = info.BlockCount
	}
	if maxNgLForBudget < 0 {
		maxNgLForBudget = 0
	}

	mode := strings.ToLower(strings.TrimSpace(offloadMode))
	if mode == "" {
		if fullNeed <= float64(budget) {
			mode = "full"
		} else if maxNgLForBudget > 0 {
			mode = "partial"
		} else {
			mode = "cpu"
		}
	}

	switch mode {
	case "full":
		p.Offload = "full"
		p.MaxGpuLayers = info.BlockCount
		p.CpuNeedMB = 0
		p.FullGpu = fullNeed <= float64(budget)
		p.Feasible = p.FullGpu
		p.Reason = fmt.Sprintf("static estimate: weights %d + KV %.0f + runtime %d = %.0f MB vs GPU budget %d MB (offload=%s, ctx=%d, kv=%s)", weights, kvF, p.RuntimeMB, fullNeed, budget, mode, p.Ctx, p.Kv)
		if !p.Feasible {
			p.Reason += " -> exceeds GPU budget for full offload"
		}
	case "cpu":
		p.Offload = "cpu"
		p.MaxGpuLayers = 0
		p.FullGpu = false
		cpuNeed := float64(weights) + kvF + float64(defaultCPURuntimeMB)
		p.CpuNeedMB = int(math.Round(cpuNeed))
		p.Feasible = p.RamKnown && p.CpuNeedMB <= ramBudget
		p.Reason = fmt.Sprintf("static estimate: CPU-only weights %d + KV %.0f + cpu runtime %d = %d MB vs RAM budget %d MB (offload=cpu, ctx=%d, kv=%s)", weights, kvF, defaultCPURuntimeMB, p.CpuNeedMB, ramBudget, p.Ctx, p.Kv)
	default: // partial
		p.Offload = "partial"
		p.FullGpu = false
		ngl := maxNgLForBudget
		if fullNeed <= float64(budget) && ngl >= info.BlockCount {
			if ngl > 0 {
				ngl--
			}
		}
		if ngl >= info.BlockCount {
			ngl = info.BlockCount - 1
		}
		if ngl < 0 {
			ngl = 0
		}
		p.MaxGpuLayers = ngl
		cpuNeed := float64(info.BlockCount-ngl)*perLayer + float64(defaultCPURuntimeMB)
		p.CpuNeedMB = int(math.Round(cpuNeed))
		p.Feasible = p.RamKnown && p.CpuNeedMB <= ramBudget
		p.Reason = fmt.Sprintf("static estimate: full GPU need %.0f MB vs budget %d MB; %d/%d layers on GPU, CPU/RAM need %d MB vs RAM budget %d MB (offload=partial, ctx=%d, kv=%s)", fullNeed, budget, ngl, info.BlockCount, p.CpuNeedMB, ramBudget, p.Ctx, p.Kv)
	}
	return p
}
