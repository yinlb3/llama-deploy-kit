//go:build windows

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"syscall"
	"unsafe"
)

type memStatusEx struct {
	Length, Load                        uint32
	TotalPhys, AvailPhys                uint64
	TotalPage, AvailPage                uint64
	TotalVirt, AvailVirt, AvailExtended uint64
}

func totalRAMMiB() int {
	var m memStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0
	}
	return int(m.TotalPhys / (1024 * 1024))
}
