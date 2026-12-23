//go:build !windows

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func enumLlamaProcesses() ([]int, error) {
	// Scan /proc on Linux without requiring pgrep.
	if dirExists("/proc") {
		entries, err := os.ReadDir("/proc")
		if err == nil {
			var pids []int
			for _, e := range entries {
				pid, err := strconv.Atoi(e.Name())
				if err != nil || pid <= 0 {
					continue
				}
				b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
				if err == nil && strings.Contains(strings.ToLower(string(b)), "llama-server") {
					pids = append(pids, pid)
				}
			}
			return pids, nil
		}
	}
	// Non-Linux Unix (e.g. macOS): try pgrep; if pgrep is missing, fall back to
	// verifying only the recorded state PID.
	rc, out, _ := runCapture([]string{"pgrep", "-x", "llama-server"}, 10)
	if rc == 0 {
		var pids []int
		for _, f := range strings.Fields(out) {
			if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
		return pids, nil
	}
	state := loadJSONMap(filepath.Join(findDeployDir(), "state.json"))
	pid := int(fval(state, "pid"))
	if pid > 0 && processAlive(pid) {
		return []int{pid}, nil
	}
	return nil, nil
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p := exec.Command("kill", "-0", strconv.Itoa(pid))
	return p.Run() == nil
}

func isLlamaPID(pid int) bool {
	if pid <= 0 {
		return false
	}
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err == nil {
		return strings.Contains(strings.ToLower(string(b)), "llama-server")
	}
	// macOS fallback: verify via ps command name for the specific PID only.
	rc, out, _ := runCapture([]string{"ps", "-p", strconv.Itoa(pid), "-o", "comm="}, 10)
	return rc == 0 && strings.Contains(strings.ToLower(out), "llama-server")
}
