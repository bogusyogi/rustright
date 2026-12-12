//go:build !windows

package main

import (
	"fmt"
	"syscall"
)

// sample is not taken off Windows yet: the local three-part run is the Dell's (the Mac runs one part in CI).
type sample struct{ freeMB float64 }

func takeSample() sample                       { return sample{} }
func (s sample) cpuBusy(before sample) float64 { return 0 }
func describe(before, now sample) string       { return "no samples on this system" }
func killTree(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
	_ = fmt.Sprint()
}
