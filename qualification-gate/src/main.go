//go:build gate_hosted || gate_local

// simple-gate orders, caches and reports repository steps and brokers one build per workspace. The same executable is also Stage 1's rustc tripwire.
package main

import "os"

func main() {
	raiseFileLimit()
	if tripwireCalled(os.Args[1:]) {
		os.Exit(tripwireMain(os.Args[1:]))
	}
	if len(os.Args) > 1 && (os.Args[1] == "fetch" || os.Args[1] == "lock") {
		watchStopSignals()
	}
	os.Exit(cliMain(os.Args[1:]))
}
