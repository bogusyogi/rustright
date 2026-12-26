package main

import "testing"

func TestSetupDoesNotRestoreTimestampForDifferentDirectoryMembership(t *testing.T) {
	checkSetupDirectoryTimestamp(t, true)
}
