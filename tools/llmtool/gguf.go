// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

type GgufInfo struct {
	Path                  string `json:"path"`
	Architecture          string `json:"architecture"`
	ContextLength         int64  `json:"context_length"`
	BlockCount            int    `json:"block_count"`
	EmbeddingLength       int    `json:"embedding_length"`
	HeadCount             int    `json:"head_count"`
	HeadCountKV           int    `json:"head_count_kv"`
	HeadCountKVList       []int  `json:"-"`
	KeyLength             int    `json:"key_length"`
	ValueLength           int    `json:"value_length"`
	FullAttentionInterval int    `json:"full_attention_interval"`
	FileSizeBytes         int64  `json:"file_size_bytes"`
}

var ggufFixedSizes = map[uint32]uint64{
	0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8,
}

func readGgufString(r io.Reader) (string, error) {
	var n uint64
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return "", err
	}
	if n > 64<<20 {
		return "", fmt.Errorf("gguf string too large: %d", n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return string(b), err
}

func skipGgufValue(r io.Reader, typ uint32) error {
	if sz, ok := ggufFixedSizes[typ]; ok {
		_, err := io.CopyN(io.Discard, r, int64(sz))
		return err
	}
	if typ == 8 {
		_, err := readGgufString(r)
		return err
	}
	if typ == 9 {
		var et uint32
		if err := binary.Read(r, binary.LittleEndian, &et); err != nil {
			return err
		}
		var n uint64
		if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
			return err
		}
		if n > 100000000 {
			return fmt.Errorf("gguf array too large: %d", n)
		}
		if sz, ok := ggufFixedSizes[et]; ok {
			_, err := io.CopyN(io.Discard, r, int64(n*sz))
			return err
		}
		for i := uint64(0); i < n; i++ {
			if err := skipGgufValue(r, et); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("unsupported gguf type %d", typ)
}

func readGgufNumber(r io.Reader, typ uint32) (float64, error) {
	switch typ {
	case 0, 7:
		var v uint8
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 1:
		var v int8
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 2:
		var v uint16
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 3:
		var v int16
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 4:
		var v uint32
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 5:
		var v int32
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 6:
		var v float32
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 10:
		var v uint64
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 11:
		var v int64
		err := binary.Read(r, binary.LittleEndian, &v)
		return float64(v), err
	case 12:
		var v float64
		err := binary.Read(r, binary.LittleEndian, &v)
		return v, err
	}
	return 0, fmt.Errorf("unsupported numeric gguf type %d", typ)
}

func readGgufInfo(path string) (GgufInfo, error) {
	info := GgufInfo{Path: path}
	st, err := os.Stat(path)
	if err != nil {
		return info, err
	}
	info.FileSizeBytes = st.Size()
	f, err := os.Open(path)
	if err != nil {
		return info, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64*1024)
	var magic uint32
	if err := binary.Read(r, binary.LittleEndian, &magic); err != nil || magic != 0x46554747 {
		return info, errors.New("not a GGUF file")
	}
	var ver uint32
	if err := binary.Read(r, binary.LittleEndian, &ver); err != nil {
		return info, fmt.Errorf("truncated GGUF header: %w", err)
	}
	if ver < 2 || ver > 4 {
		return info, fmt.Errorf("unsupported GGUF version %d", ver)
	}
	var nTensor, nKV uint64
	if err := binary.Read(r, binary.LittleEndian, &nTensor); err != nil {
		return info, fmt.Errorf("truncated GGUF tensor count: %w", err)
	}
	if err := binary.Read(r, binary.LittleEndian, &nKV); err != nil {
		return info, fmt.Errorf("truncated GGUF metadata count: %w", err)
	}
	if nKV > 100000 {
		return info, fmt.Errorf("unreasonable GGUF metadata count: %d", nKV)
	}
	for i := uint64(0); i < nKV; i++ {
		key, err := readGgufString(r)
		if err != nil {
			return info, fmt.Errorf("GGUF metadata key %d: %w", i, err)
		}
		var typ uint32
		if err := binary.Read(r, binary.LittleEndian, &typ); err != nil {
			return info, fmt.Errorf("GGUF metadata type for %s: %w", key, err)
		}
		// Skip tokenizer blobs without breaking: GGUF key order is not guaranteed.
		if strings.HasPrefix(key, "tokenizer.") {
			if err := skipGgufValue(r, typ); err != nil {
				return info, fmt.Errorf("skip %s: %w", key, err)
			}
			continue
		}
		arch := key == "general.architecture"
		field := ""
		for _, suffix := range []string{".context_length", ".block_count", ".embedding_length", ".attention.head_count", ".attention.head_count_kv", ".attention.key_length", ".attention.value_length", ".full_attention_interval"} {
			if strings.HasSuffix(key, suffix) {
				field = suffix
				break
			}
		}
		if !arch && field == "" {
			if err := skipGgufValue(r, typ); err != nil {
				return info, fmt.Errorf("skip %s: %w", key, err)
			}
			continue
		}
		if arch {
			if typ != 8 {
				if err := skipGgufValue(r, typ); err != nil {
					return info, err
				}
				continue
			}
			s, err := readGgufString(r)
			if err != nil {
				return info, err
			}
			info.Architecture = s
			continue
		}
		if typ == 9 {
			if field != ".attention.head_count_kv" {
				if err := skipGgufValue(r, typ); err != nil {
					return info, err
				}
				continue
			}
			var et uint32
			if err := binary.Read(r, binary.LittleEndian, &et); err != nil {
				return info, err
			}
			var n uint64
			if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
				return info, err
			}
			if n == 0 || n > 65536 {
				return info, fmt.Errorf("unexpected head_count_kv array length %d", n)
			}
			list := make([]int, 0, n)
			nonZeroSum, nonZeroN := 0, 0
			for j := uint64(0); j < n; j++ {
				v, err := readGgufNumber(r, et)
				if err != nil {
					return info, err
				}
				iv := int(math.Round(v))
				list = append(list, iv)
				if iv > 0 {
					nonZeroSum += iv
					nonZeroN++
				}
			}
			info.HeadCountKVList = list
			if nonZeroN > 0 {
				info.HeadCountKV = int(math.Round(float64(nonZeroSum) / float64(nonZeroN)))
			}
			continue
		}
		v, err := readGgufNumber(r, typ)
		if err != nil {
			return info, err
		}
		iv := int(math.Round(v))
		switch field {
		case ".context_length":
			info.ContextLength = int64(iv)
		case ".block_count":
			info.BlockCount = iv
		case ".embedding_length":
			info.EmbeddingLength = iv
		case ".attention.head_count":
			info.HeadCount = iv
		case ".attention.head_count_kv":
			info.HeadCountKV = iv
		case ".attention.key_length":
			info.KeyLength = iv
		case ".attention.value_length":
			info.ValueLength = iv
		case ".full_attention_interval":
			info.FullAttentionInterval = iv
		}
	}
	return info, nil
}

func normalizeKVType(kv string) string {
	return strings.ToUpper(strings.TrimSpace(kv))
}

func kvBytesPerElement(kv string) (float64, bool) {
	switch strings.ToLower(strings.TrimSpace(kv)) {
	case "f32":
		return 4, true
	case "f16", "bf16":
		return 2, true
	case "f8_e4m3":
		return 1, true
	case "q8_0":
		return 34.0 / 32.0, true
	case "q4_0", "iq4_nl":
		return 18.0 / 32.0, true
	case "q4_1":
		return 20.0 / 32.0, true
	case "q5_0":
		return 22.0 / 32.0, true
	case "q5_1":
		return 24.0 / 32.0, true
	}
	return 0, false
}

func kvCacheMB(info GgufInfo, ctx int, kv string) float64 {
	if info.BlockCount <= 0 {
		return 0
	}
	bpe, ok := kvBytesPerElement(kv)
	if !ok {
		return 0
	}
	k, v := float64(info.KeyLength), float64(info.ValueLength)
	if k <= 0 || v <= 0 {
		dim := math.Ceil(float64(info.EmbeddingLength) / math.Max(1, float64(info.HeadCount)))
		if k <= 0 {
			k = dim
		}
		if v <= 0 {
			v = dim
		}
	}
	var headsLayers float64
	if len(info.HeadCountKVList) == info.BlockCount {
		// Per-layer KV head counts already mark non-attention layers as 0; sum
		// them directly instead of averaging and scaling by interval again.
		for _, h := range info.HeadCountKVList {
			if h > 0 {
				headsLayers += float64(h)
			}
		}
	} else {
		heads := float64(info.HeadCountKV)
		if heads <= 0 {
			heads = float64(info.HeadCount)
		}
		if heads <= 0 {
			return 0
		}
		layers := float64(info.BlockCount)
		if info.FullAttentionInterval > 1 {
			layers = math.Ceil(layers / float64(info.FullAttentionInterval))
		}
		headsLayers = layers * heads
	}
	return headsLayers * (k + v) * float64(ctx) * bpe / (1024 * 1024)
}
