package main

import "testing"

func TestStoredPlanDoesNotRenewUnusedLiveTarget(t *testing.T) {
	checkArtifactPlanLiveMark(t, false)
}
