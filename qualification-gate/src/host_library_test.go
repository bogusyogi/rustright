package main

import (
	"strings"
	"testing"
)

func TestMissingLibraryRequiresCargoBuildScriptStderr(t *testing.T) {
	const failure = "error: failed to run custom build command for `gdk-sys v0.15.1`\n"
	const stderr = "  --- stderr\n"
	const detail = "  The system library `gtk+-3.0` required by crate `gdk-sys` was not found.\n"
	const log = failure + "  --- stdout\n  probe\n" + stderr + detail
	for _, c := range []struct {
		name    string
		tail    string
		exit    int
		timeout bool
		want    string
	}{
		{"library", log, 101, false, "infrastructure"},
		{"crlf", strings.ReplaceAll(log, "\n", "\r\n"), 101, false, "infrastructure"},
		{"rustc", "error: " + detail, 101, false, "code-failure"},
		{"stdout", failure + "  --- stdout\n" + detail + stderr, 101, false, "code-failure"},
		{"quoted", "error: quoting " + log, 101, false, "code-failure"},
		{"unrelated", failure + stderr + "  syntax error\n", 101, false, "code-failure"},
		{"wrong exit", log, 1, false, "code-failure"},
		{"timeout", log, 101, true, "code-failure"},
	} {
		t.Run(c.name, func(t *testing.T) {
			step := M{"status": "fail", "tail": c.tail, "exit": c.exit, "timed_out": c.timeout}
			if got := outcomeOf(M{"status": "fail", "steps": []M{step}}); got != c.want {
				t.Errorf("outcome %q, want %q", got, c.want)
			}
		})
	}
}
