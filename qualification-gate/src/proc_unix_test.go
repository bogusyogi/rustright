//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
)

// The table macOS answers from: one ps for every process, read once. It names
// this process's parent as the system does. Run on Linux too, where ps is the
// same command.
func TestThePsTableNamesAProcesssParent(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps here")
	}
	row, ok := psTable()[os.Getpid()]
	if !ok || row[0] != strconv.Itoa(os.Getppid()) || row[1] == "" {
		t.Fatalf("the table says %v for this process; its parent is %d", row, os.Getppid())
	}
}
