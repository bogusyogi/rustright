package main

import (
	"os"
	"strings"
	"testing"
)

func TestRequesterAttribution(t *testing.T) {
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	t.Setenv("CODEX_THREAD_ID", id)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if got := requester(); got != "codex:"+id {
		t.Fatal(got)
	}
	t.Setenv("CODEX_THREAD_ID", "untrusted\nline")
	t.Setenv("CLAUDE_CODE_SESSION_ID", id)
	if got := requester(); got != "claude:"+id {
		t.Fatal(got)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if got := requester(); got == "" || strings.Contains(got, "untrusted") {
		t.Fatal(got)
	}
	table := map[int]launcherInfo{7: {6, "PwSh.exe"}, 6: {5, "private argument"}, 5: {1, "python3.11"}}
	if got := launcherChain(7, table); got != "pwsh:7 via pid:6 via python3.11:5" {
		t.Fatal(got)
	}
	if got := launcherChain(97, nil); got != "pid:97" {
		t.Fatal(got)
	}
	if requesterOf(M{"requester": "private argument"}) != "unknown" || requesterOf(nil) != "unknown" || requesterOf(M{"requester": "\x1b[2J"}) != "unknown" {
		t.Fatal("unsafe or legacy receipt")
	}
	if _, ok := launchers()[os.Getpid()]; !ok {
		t.Fatal("native launcher probe found no processes")
	}
}
