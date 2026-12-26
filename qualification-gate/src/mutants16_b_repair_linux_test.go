package main

import "testing"

// M16B: a write that the disk refuses is reported, not passed over (run.go:108). Only Linux has /dev/full.
func TestM16BAFullDiskIsReportedByTheStepLine(t *testing.T) {
	if err := recordLine("/dev/full", "pending"); err == nil {
		t.Error("a write the disk refused was reported as written")
	}
}
