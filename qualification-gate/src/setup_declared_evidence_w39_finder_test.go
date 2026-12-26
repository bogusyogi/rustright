package main

import "testing"

func TestSetupWithDeclaredOutputsDoesNotCollectUnusedFallbackProof(t *testing.T) {
	checkSetupOutputProofKind(t, true)
}
