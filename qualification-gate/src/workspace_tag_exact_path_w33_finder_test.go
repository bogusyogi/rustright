package main

import "testing"

func TestWorkspaceTagKeyFollowsExactWhitespacePrefixedBuildScriptPath(t *testing.T) {
	checkWorkspaceTagKeyFollowsBuildScript(t, " crate", true)
}
