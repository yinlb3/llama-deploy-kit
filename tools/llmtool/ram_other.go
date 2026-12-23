//go:build !windows && !linux && !darwin

// @author yinlb, kimi-flash, deepseek-flash

package main

func totalRAMMiB() int { return 0 }
