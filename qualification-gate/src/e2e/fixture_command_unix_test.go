//go:build !windows

package e2e_test

import "os/exec"

func fixtureCommand(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...)
}
