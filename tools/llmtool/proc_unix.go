//go:build !windows

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"os/exec"
	"syscall"
)

func setProcGroup(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.Setpgid = true
}

// killProcTree sends SIGKILL to the process group of the given PID only.
func killProcTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}
