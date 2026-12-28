package main

import "testing"

func TestFailedDirectoryReadsCannotRestoreAChangedSetupTimestamp(t *testing.T) {
	t.Run("failed previous read is not a successful empty directory", func(t *testing.T) {
		checkSetupDirectoryReadEvidence(t, 1, false)
	})
	t.Run("failed current read is not a successful empty directory", func(t *testing.T) {
		checkSetupDirectoryReadEvidence(t, 2, false)
	})
}

func TestPartialDirectoryReadsCannotRestoreAChangedSetupTimestamp(t *testing.T) {
	t.Run("partial previous read is not a complete subset", func(t *testing.T) {
		checkSetupDirectoryReadEvidence(t, 1, true)
	})
	t.Run("partial current read is not a complete subset", func(t *testing.T) {
		checkSetupDirectoryReadEvidence(t, 2, true)
	})
}
