// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

func runtimePlatform() string { return runtime.GOOS + "-" + runtime.GOARCH }
func runtimeNumCPU() int      { return runtime.NumCPU() }

func roundN(v float64, digits int) float64 {
	p := math.Pow10(digits)
	return math.Round(v*p) / p
}

func truncRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func bytesTrimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

// normalizeBaseURL strips trailing slashes and a trailing /v1 suffix so that
// root endpoints (/health, /props) and OpenAI paths (/v1/...) can both be appended.
func normalizeBaseURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("base URL must be http(s)://host[:port]: %s", raw)
	}
	p := strings.TrimRight(u.Path, "/")
	for strings.HasSuffix(strings.ToLower(p), "/v1") {
		p = strings.TrimRight(p[:len(p)-3], "/")
	}
	u.Path = p
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func endpointPort(u *url.URL) int {
	if u != nil && u.Port() != "" {
		if p, err := strconv.Atoi(u.Port()); err == nil {
			return p
		}
	}
	if u != nil && u.Scheme == "https" {
		return 443
	}
	return 80
}

// newHTTPClient builds a direct (non-proxy) client for local/private inference APIs.
func newHTTPClient(timeoutSec float64) *http.Client {
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	return &http.Client{
		Timeout: time.Duration(timeoutSec * float64(time.Second)),
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
}

// writeFileAtomic writes data to a sibling temp file then renames it into place.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-llmtool-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		if _, statErr := os.Stat(tmpName); statErr == nil {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// writeJSONAtomic marshals v to indented JSON with trailing newline and no BOM.
func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(toASCIIJSON(b), '\n'), 0o644)
}

func loadJSONMap(path string) map[string]any {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(bytesTrimBOM(b))))
	dec.UseNumber()
	if dec.Decode(&m) != nil {
		// Fall back to standard float64 decoding for numeric compatibility.
		if json.Unmarshal(bytesTrimBOM(b), &m) != nil {
			return nil
		}
	}
	return m
}

func pct(vals []float64, p float64) *float64 {
	if len(vals) == 0 {
		return nil
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	k := int(math.Ceil(p / 100.0 * float64(len(s))))
	if k < 1 {
		k = 1
	}
	if k > len(s) {
		k = len(s)
	}
	v := s[k-1]
	return &v
}

func dist(vals []float64) map[string]any {
	if len(vals) == 0 {
		return nil
	}
	sum := 0.0
	mn, mx := vals[0], vals[0]
	for _, v := range vals {
		sum += v
		if v < mn {
			mn = v
		}
		if v > mx {
			mx = v
		}
	}
	return map[string]any{
		"n": len(vals), "mean": roundN(sum/float64(len(vals)), 2),
		"p50": roundN(*pct(vals, 50), 2), "p95": roundN(*pct(vals, 95), 2),
		"p99": roundN(*pct(vals, 99), 2), "min": roundN(mn, 2), "max": roundN(mx, 2),
	}
}

func median(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	m := len(s) / 2
	if len(s)%2 == 1 {
		return s[m]
	}
	return (s[m-1] + s[m]) / 2
}

func stddev(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(len(vals))
	sq := 0.0
	for _, v := range vals {
		d := v - mean
		sq += d * d
	}
	return math.Sqrt(sq / float64(len(vals)))
}

func mget(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	return nil
}

func aget(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	switch v := m[key].(type) {
	case []any:
		return v
	case []map[string]any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = v[i]
		}
		return out
	}
	return nil
}

func sget(m map[string]any, key string) string {
	if m == nil || m[key] == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return fmt.Sprint(m[key])
}

func fget(m map[string]any, key string) (float64, bool) {
	if m == nil || m[key] == nil {
		return 0, false
	}
	switch v := m[key].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case *float64:
		if v != nil {
			return *v, true
		}
		return 0, false
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	}
	return 0, false
}

func fval(m map[string]any, key string) float64 { v, _ := fget(m, key); return v }

func removeDirIfNew(path string, createdByUs bool) {
	// Only ever used on brand-new output directories that did not exist before
	// this run (e.g. a failed pack transaction). Never touches pre-existing dirs.
	if !createdByUs {
		return
	}
	_ = os.RemoveAll(path)
}
