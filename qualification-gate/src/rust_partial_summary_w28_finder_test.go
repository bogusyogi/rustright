package main

import (
	"strings"
	"testing"
)

func TestRustNestedCompletionCannotQualifySeparateAbortedProgram(t *testing.T) {
	// Inert saved output. These are sequential retained programs (Gate writes the
	// dollar lines); the first program's nested child starts and finishes in it.
	const parent = "$ /fixture/parent\nrunning 1 test\nrunning 1 test\n"
	const completed = "test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out\n"
	const second = "$ /fixture/second\nrunning 1 test\n"
	if got := quitTests(parent + completed + completed + second + completed); got != "" {
		t.Fatalf("both retained programs completed despite a nested summary: %q", got)
	}
	if got := quitTests(parent + completed + completed + second); !strings.HasPrefix(got, "/fixture/second: 1 tests were announced and no result came") {
		t.Errorf("nested completion was wrongly credited to the separate incomplete test: %q", got)
	}
}
