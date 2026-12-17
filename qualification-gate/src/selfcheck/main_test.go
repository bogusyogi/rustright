package main

import (
	"path/filepath"
	"testing"
)

func TestEveryEndToEndTestIsInExactlyOnePart(t *testing.T) {
	declared, err := declaredTests(filepath.Join("..", "e2e", "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if declared["TestInput"] || !declared["TestGoQAColdHost"] {
		t.Fatal("the host fixture must not be counted as a second gate test")
	}
	if len(declared) < 100 {
		t.Fatalf("only %d end-to-end tests were found", len(declared))
	}
	for n := 1; n <= 6; n++ {
		parts, err := e2eParts("..", n)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]int{}
		for _, names := range parts {
			if len(names) == 0 {
				t.Fatalf("a part of %d is empty", n)
			}
			for _, name := range names {
				seen[name]++
			}
		}
		for name := range declared {
			if seen[name] != 1 {
				t.Fatalf("%s is in %d of %d parts", name, seen[name], n)
			}
		}
		if len(seen) != len(declared) {
			t.Fatalf("%d parts hold %d tests; %d are declared", n, len(seen), len(declared))
		}
	}
}
