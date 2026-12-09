//go:build !linux && !windows

package main

// Elsewhere (macOS) there is no subreaper: a process that leaves its step's
// process group and outlives its parent is not the gate's to end.
func becomeReaper() {}
func endEscapees()  {}
func ownershipMode() string {
	return "process group: a process that leaves it and outlives its parent is not ended"
}
