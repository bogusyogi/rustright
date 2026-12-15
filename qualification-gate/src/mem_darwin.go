//go:build darwin

package main

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var (
	pageSizeRe = regexp.MustCompile(`page size of (\d+) bytes`)
	pagesRe    = regexp.MustCompile(`Pages (free|inactive|speculative|purgeable):\s+(\d+)`)
)

// memoryMB is (total, available) in MB. Available is free + inactive +
// speculative + purgeable pages, as vm_stat reports them: purgeable pages are
// given back on demand, and leaving them out made a Mac with a full cache look
// short of memory (the audit of 11 December, R6).
func memoryMB() (float64, float64, bool) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, 0, false
	}
	total, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || total <= 0 {
		return 0, 0, false
	}
	out, err = exec.Command("/usr/bin/vm_stat").Output()
	if err != nil {
		return 0, 0, false
	}
	text := string(out)
	m := pageSizeRe.FindStringSubmatch(text)
	found := pagesRe.FindAllStringSubmatch(text, -1)
	if m == nil || len(found) < 3 {
		return 0, 0, false
	}
	page, _ := strconv.ParseFloat(m[1], 64)
	var pages float64
	for _, f := range found {
		n, _ := strconv.ParseFloat(f[2], 64)
		pages += n
	}
	return total / 1048576.0, pages * page / 1048576.0, true
}

// cpuLoad is the one-minute load average, from `sysctl vm.loadavg` ("{ 1.23 1.45 1.67 }").
func cpuLoad() (float64, bool) {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return 0, false
	}
	f := strings.Fields(strings.Trim(strings.TrimSpace(string(out)), "{}"))
	if len(f) == 0 {
		return 0, false
	}
	l, err := strconv.ParseFloat(f[0], 64)
	return l, err == nil
}
