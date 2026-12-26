//go:build linux || darwin

package main

import "testing"

func TestGoReadinessKeepsARelativeMachinePATHSelectionAcrossTheWorkspaceCWD(t *testing.T) {
	goReadinessPATHFixture(t, true)
}
