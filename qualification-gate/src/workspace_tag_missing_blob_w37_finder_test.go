package main

import "testing"

func TestMissingSelectedBuildScriptBlobCannotEraseTagDependency(t *testing.T) {
	checkSelectedBuildScriptBlob(t, true)
}
