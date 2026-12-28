package main

import "testing"

func TestStopWhileWaitingForReceiptLockIsNotAWriteFailure(t *testing.T) {
	checkReceiptLockWait(t, "cancelled")
}
