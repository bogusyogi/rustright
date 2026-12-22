//go:build windows

package e2e_test

import (
	"errors"
	"testing"
)

func killGroup(int) error { return errors.New("Windows has no process groups to kill") }

// The line is held on macOS and Linux only: what takes it is decided by the same code on every system.
func holdLane(*testing.T, *envBox) (release func()) { return func() {} }
