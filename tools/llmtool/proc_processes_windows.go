//go:build windows

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"strings"
	"syscall"
	"unsafe"
)

const th32csSnapProcess = 0x00000002

type processEntry32 struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	CntThreads      uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

var (
	modKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateToolhelp32Snapshot = modKernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = modKernel32.NewProc("Process32FirstW")
	procProcess32NextW           = modKernel32.NewProc("Process32NextW")
)

// listProcessNames returns (pid, lowercase image name) pairs via Toolhelp32
// snapshot, which works without WMI/tasklist privileges.
func listProcessNames() ([]struct {
	pid  int
	name string
}, error) {
	h, _, err := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if h == 0 || h == ^uintptr(0) { // INVALID_HANDLE_VALUE
		return nil, err
	}
	defer syscall.CloseHandle(syscall.Handle(h))

	var pe processEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	out := []struct {
		pid  int
		name string
	}{}
	r, _, _ := procProcess32FirstW.Call(h, uintptr(unsafe.Pointer(&pe)))
	for r != 0 {
		name := syscall.UTF16ToString(pe.ExeFile[:])
		out = append(out, struct {
			pid  int
			name string
		}{pid: int(pe.ProcessID), name: strings.ToLower(name)})
		r, _, _ = procProcess32NextW.Call(h, uintptr(unsafe.Pointer(&pe)))
	}
	return out, nil
}

func enumLlamaProcesses() ([]int, error) {
	all, err := listProcessNames()
	if err != nil {
		return nil, err
	}
	pids := []int{}
	for _, p := range all {
		if p.name == "llama-server.exe" || p.name == "llama-server" {
			pids = append(pids, p.pid)
		}
	}
	return pids, nil
}

func isLlamaPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	all, err := listProcessNames()
	if err != nil {
		return false
	}
	for _, p := range all {
		if p.pid == pid {
			return p.name == "llama-server.exe" || p.name == "llama-server"
		}
	}
	return false
}
