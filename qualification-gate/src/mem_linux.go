//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
)

// memoryMB is (total, available) in MB, from /proc/meminfo.
func memoryMB() (float64, float64, bool) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	found := map[string]float64{}
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || (name != "MemTotal" && name != "MemAvailable") {
			continue
		}
		if f := strings.Fields(rest); len(f) > 0 {
			if kb, err := strconv.ParseFloat(f[0], 64); err == nil {
				found[name] = kb / 1024.0
			}
		}
	}
	total, ok1 := found["MemTotal"]
	avail, ok2 := found["MemAvailable"]
	return total, avail, ok1 && ok2
}

// cpuLoad is the one-minute load average, from /proc/loadavg.
func cpuLoad() (float64, bool) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	l, err := strconv.ParseFloat(f[0], 64)
	return l, err == nil
}
