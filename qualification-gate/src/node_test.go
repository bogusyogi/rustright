package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNodeRequiresEveryInvocationToComplete(t *testing.T) {
	dir := t.TempDir()
	const one = "node --test one.mjs"
	const two = one + " && node --test two.mjs"
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !nodeTestsCompleted("node check.mjs", dir) || nodeTestsCompleted(one, dir) {
		t.Fatal("the declared test runner requires an actual receipt")
	}
	put("first", "pass")
	if !nodeTestsCompleted(one, dir) || nodeTestsCompleted(two, dir) {
		t.Fatal("one receipt cannot satisfy a second Node suite")
	}
	put("second", "pass")
	if !nodeTestsCompleted(two, dir) {
		t.Fatal("two real passes were rejected")
	}
	for _, result := range []string{"fail", "", "passfail"} {
		put("first", result)
		if nodeTestsCompleted(two, dir) || nodeTestsCompleted("node wrapper.mjs", dir) {
			t.Fatalf("a later pass masked a missing or failed Node result %q", result)
		}
	}
}
