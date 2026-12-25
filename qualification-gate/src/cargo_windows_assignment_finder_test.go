package main

import (
	"runtime"
	"slices"
	"testing"
)

func TestRetainedCargoTestEnvironmentPreservesNativeAssignment(t *testing.T) {
	cases := []struct{ command, want string }{
		{"W10_LITERAL=plain cargo test --lib", "plain"},
		{"W10_LITERAL='with spaces' cargo test --lib", "with spaces"},
	}
	if runtime.GOOS == "windows" {
		cases = []struct{ command, want string }{
			{"set W10_LITERAL=plain&& cargo test --lib", "plain"},
			{"set W10_LITERAL='with spaces'&& cargo test --lib", "'with spaces'"},
		}
	}
	for _, tc := range cases {
		c, ok := parseCargoTest(tc.command)
		if !ok || !slices.Equal(c.vars, []string{"W10_LITERAL", tc.want}) {
			t.Errorf("command %q decoded as %q accepted=%v; want literal shell value %q", tc.command, c.vars, ok, tc.want)
		}
	}
}
