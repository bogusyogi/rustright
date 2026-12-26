package main

import "os/exec"

// Fixture tools share Gate's hidden process launch policy.
func fixtureCommand(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	quiet(c)
	return c
}
