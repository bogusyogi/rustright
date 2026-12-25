package main

import (
	"runtime"
	"slices"
	"testing"
)

func TestRetainedCargoCompileInsertsMessageFormatBeforeBareSeparator(t *testing.T) {
	const base = "cargo test --locked --lib --no-run"
	for _, suffix := range []string{"", " -- --nocapture", " --", " --  "} {
		t.Run(base+suffix, func(t *testing.T) {
			rewritten, _, keeps := noRunCommand(base + suffix)
			if !keeps {
				t.Fatalf("valid compile-only command lost retention: %q", rewritten)
			}
			args := words(rewritten)
			format, separator := slices.Index(args, messageFormat), slices.Index(args, "--")
			if format < 0 || separator >= 0 && format > separator {
				t.Errorf("Cargo JSON format must be a Cargo option, not a test argument: %v", args)
			}
		})
	}
}

func TestRetainedCargoFormatInsertionDoesNotRewriteOtherArguments(t *testing.T) {
	const base = "cargo test --locked --lib --no-run"
	assignment := "WITNESS='x -- y' "
	if runtime.GOOS == "windows" {
		assignment = "set WITNESS=x -- y&& "
	}
	for _, tc := range [][2]string{
		{assignment + base + "  ", "--  --nocapture"},
		{base + "  ", `"--" --nocapture`},
		{base + ` --config "--"  `, "-- --nocapture"},
	} {
		want := tc[0] + messageFormat + " " + tc[1]
		if got, _, keeps := noRunCommand(tc[0] + tc[1]); !keeps || got != want {
			t.Errorf("retained command = %q (keeps=%v), want %q", got, keeps, want)
		}
	}
}
