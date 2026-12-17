// simple-gate orders, caches and reports repository steps and brokers one build per workspace.
// The same executable is also Stage 1's rustc tripwire.
package main

import "os"

func main() {
	raiseFileLimit()
	if tripwireCalled(os.Args[1:]) {
		os.Exit(tripwireMain(os.Args[1:]))
	}
	os.Exit(cliMain(os.Args[1:]))
}
