//go:build windows

package testkit

import (
	"encoding/csv"
	"os/exec"
	"strconv"
	"strings"
)

func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output()
	if err != nil {
		return true
	}
	rows, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	if err != nil {
		return true
	}
	for _, row := range rows {
		if len(row) > 1 && row[1] == strconv.Itoa(pid) {
			return true
		}
	}
	return false
}
