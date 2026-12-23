// @author yinlb, kimi-flash, deepseek-flash

package main

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"
)

// runCapture runs a command with a timeout and kills its whole process tree on
// timeout so child tools cannot outlive the caller.
func runCapture(cmd []string, timeoutSec int) (int, string, string) {
	if len(cmd) == 0 {
		return -1, "", "empty command"
	}
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSec)*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	setProcGroup(c)
	c.Cancel = func() error { return killProcTree(c.Process.Pid) }
	c.WaitDelay = 5 * time.Second
	var outBuf, errBuf bytes.Buffer
	c.Stdout, c.Stderr = &outBuf, &errBuf
	if err := c.Start(); err != nil {
		return -1, "", err.Error()
	}
	err := c.Wait()
	if ctx.Err() != nil {
		_ = killProcTree(c.Process.Pid)
		return -1, outBuf.String(), strings.TrimSpace(errBuf.String()) + " (timeout)"
	}
	if err != nil {
		if c.ProcessState != nil {
			return c.ProcessState.ExitCode(), outBuf.String(), errBuf.String()
		}
		return -1, outBuf.String(), strings.TrimSpace(errBuf.String()) + " " + err.Error()
	}
	return c.ProcessState.ExitCode(), outBuf.String(), errBuf.String()
}
