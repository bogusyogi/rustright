//go:build !windows

package main

import "os/exec"

func quiet(c *exec.Cmd) *exec.Cmd { return c }
