//go:build darwin

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"strconv"
	"strings"
)

func totalRAMMiB() int {
	rc, out, _ := runCapture([]string{"sysctl", "-n", "hw.memsize"}, 5)
	if rc != 0 {
		return 0
	}
	n, err := strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0
	}
	return int(n / (1024 * 1024))
}
