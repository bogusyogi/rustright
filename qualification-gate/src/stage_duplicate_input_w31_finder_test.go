package main

import "testing"

func TestRepeatedStagedOutputIsCopiedAndListedOnlyOnce(t *testing.T) {
	checkUniqueStagedInputs(t, []string{"b", "a", "b"})
}
