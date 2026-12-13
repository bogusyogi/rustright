//go:build !windows

package testkit

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
)

func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			if i := strings.LastIndex(string(raw), ") "); i >= 0 && strings.HasPrefix(string(raw)[i+2:], "Z ") {
				return false
			}
		}
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}
