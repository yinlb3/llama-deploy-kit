//go:build windows

// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"os/exec"
	"strconv"
	"syscall"
)

func setProcGroup(c *exec.Cmd) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

// killProcTree terminates only the given PID and its child processes via taskkill.
func killProcTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F").Run()
}
