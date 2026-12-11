//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// quiet stops git from opening a console window when the check is started by
// a gate that has none (0x08000000 is CREATE_NO_WINDOW).
func quiet(c *exec.Cmd) *exec.Cmd {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return c
}
