//go:build !windows

package main

import "syscall"

func priority() int {
	n, _ := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	return n
}
