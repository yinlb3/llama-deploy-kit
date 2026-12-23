//go:build linux

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"os"
	"strconv"
	"strings"
)

func totalRAMMiB() int {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "MemTotal:" {
			kb, err := strconv.ParseUint(fields[i+1], 10, 64)
			if err != nil {
				return 0
			}
			return int(kb / 1024)
		}
	}
	return 0
}
