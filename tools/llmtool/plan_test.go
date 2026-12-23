// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func putStr(t *testing.T, b *bytes.Buffer, s string) {
	t.Helper()
	if err := binary.Write(b, binary.LittleEndian, uint64(len(s))); err != nil {
		t.Fatal(err)
	}
	b.WriteString(s)
}

func putKV(t *testing.T, b *bytes.Buffer, key string, typ uint32, val uint64) {
	t.Helper()
	putStr(t, b, key)
	if err := binary.Write(b, binary.LittleEndian, typ); err != nil {
		t.Fatal(err)
	}
	switch typ {
	case 4:
		if err := binary.Write(b, binary.LittleEndian, uint32(val)); err != nil {
			t.Fatal(err)
		}
	case 10:
		if err := binary.Write(b, binary.LittleEndian, uint64(val)); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("putKV unsupported test type %d", typ)
	}
}

func writeTestGGUF(t *testing.T, sizeBytes int64) string {
	t.Helper()
	var b bytes.Buffer
	for _, v := range []any{uint32(0x46554747), uint32(3), uint64(0), uint64(9)} {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	putStr(t, &b, "general.architecture")
	_ = binary.Write(&b, binary.LittleEndian, uint32(8))
	putStr(t, &b, "qwen35")
	putKV(t, &b, "qwen35.block_count", 4, 24)
	putKV(t, &b, "qwen35.context_length", 4, 32768)
	putKV(t, &b, "qwen35.embedding_length", 4, 1024)
	putKV(t, &b, "qwen35.attention.head_count", 4, 16)
	putStr(t, &b, "qwen35.attention.head_count_kv")
	_ = binary.Write(&b, binary.LittleEndian, uint32(9))
	_ = binary.Write(&b, binary.LittleEndian, uint32(4))
	_ = binary.Write(&b, binary.LittleEndian, uint64(24))
	// 6 full-attention layers with 2 KV heads interleaved with 18 zero-head layers.
	for i := 0; i < 24; i++ {
		v := uint32(0)
		if i%4 == 3 {
			v = 2
		}
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	putKV(t, &b, "qwen35.full_attention_interval", 4, 4)
	// Place metadata AFTER tokenizer keys to verify no early break on tokenizer.*.
	putStr(t, &b, "tokenizer.ggml.model")
	_ = binary.Write(&b, binary.LittleEndian, uint32(8))
	putStr(t, &b, "gpt2")
	putKV(t, &b, "general.file_type", 4, 15)
	p := filepath.Join(t.TempDir(), "test.gguf")
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, sizeBytes); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadGGUFAndPlan(t *testing.T) {
	p := writeTestGGUF(t, 500*1024*1024)
	info, err := readGgufInfo(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.BlockCount != 24 || info.HeadCountKV != 2 || info.FullAttentionInterval != 4 || info.ContextLength != 32768 {
		t.Fatalf("unexpected gguf info: %+v", info)
	}
	kv := kvCacheMB(info, 32768, "F16")
	// 6 attention layers * 2 KV heads * (dim 64 + dim 64) * 32768 * 2 bytes = 96 MiB.
	if kv < 95.9 || kv > 96.1 {
		t.Fatalf("unexpected kv MB: %f", kv)
	}
	plan := buildPlan(info, 8192, 16052, 0, "", "")
	if !plan.FullGpu || !plan.Feasible || plan.Offload != "full" {
		t.Fatalf("expected full gpu plan: %+v", plan)
	}
	partial := buildPlan(info, 2500, 16052, 0, "", "")
	if partial.FullGpu || partial.Offload == "full" {
		t.Fatalf("expected partial plan: %+v", partial)
	}
}

func TestPlanOverridesAndMonotonicity(t *testing.T) {
	info := GgufInfo{
		ContextLength: 262144, BlockCount: 32, EmbeddingLength: 2048,
		HeadCount: 16, HeadCountKV: 8, KeyLength: 128, ValueLength: 128,
		FileSizeBytes: 2700 * 1024 * 1024,
	}
	// Large explicit ctx is not clamped to 32768.
	p, err := buildPlanChecked(info, 16384, 32768, 1, 65536, "Q8_0", "full")
	if err != nil {
		t.Fatal(err)
	}
	if p.Ctx != 65536 || p.Kv != "Q8_0" {
		t.Fatalf("explicit ctx/kv not honored: %+v", p)
	}
	// --offload cpu on a model that fits GPU must return cpu, not early-return full.
	pCPU, err := buildPlanChecked(info, 8192, 32768, 1, 0, "", "cpu")
	if err != nil {
		t.Fatal(err)
	}
	if pCPU.Offload != "cpu" || pCPU.MaxGpuLayers != 0 || pCPU.FullGpu {
		t.Fatalf("cpu override ignored: %+v", pCPU)
	}
	// Forced full above GPU budget must not claim Feasible=true.
	pBadFull, err := buildPlanChecked(info, 3000, 32768, 1, 0, "", "full")
	if err != nil {
		t.Fatal(err)
	}
	if pBadFull.Offload != "full" || pBadFull.Feasible {
		t.Fatalf("infeasible full override marked feasible: %+v", pBadFull)
	}
	// Invalid KV must be rejected by checked builder.
	if _, err := buildPlanChecked(info, 8192, 32768, 1, 0, "bogus", ""); err == nil {
		t.Fatal("expected error for invalid KV override")
	}
	// Budget monotonicity: as VRAM increases, chosen candidate priority index in
	// autoCandidates must never worsen (higher budget -> equal or better tier),
	// and full-GPU capability once achieved must not be lost.
	info2 := GgufInfo{
		ContextLength: 32768, BlockCount: 24, EmbeddingLength: 1024,
		HeadCount: 16, HeadCountKV: 2, FileSizeBytes: 833 * 1024 * 1024,
	}
	cands := autoCandidates(32768)
	prevRank := len(cands)
	everFull := false
	for _, vram := range []int{2400, 2600, 2800, 2900, 3000, 3200, 4000, 5000, 6000, 8192} {
		pl := buildPlan(info2, vram, 16000, 0, "", "")
		if everFull && pl.Offload != "full" {
			t.Fatalf("model lost full-GPU fit after higher budget: vram=%d plan=%+v", vram, pl)
		}
		if pl.Offload == "full" {
			everFull = true
			rank := -1
			for i, c := range cands {
				if c.kv == pl.Kv && c.ctx == pl.Ctx {
					rank = i
					break
				}
			}
			if rank < 0 || rank > prevRank {
				t.Fatalf("candidate rank worsened with higher budget: vram=%d rank=%d prev=%d plan=%+v", vram, rank, prevRank, pl)
			}
			prevRank = rank
		}
	}
}
